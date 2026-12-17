package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

// Run claims and executes jobs until ctx is canceled. Claim failures are
// retried because SQLite write contention is transient for a single writer.
func (s *Service) Run(ctx context.Context, workerID string, concurrency int) error {
	if s == nil || s.jobStore == nil {
		return errors.New("worker: job store is required")
	}
	if concurrency <= 0 {
		return errors.New("worker: concurrency must be positive")
	}
	if workerID == "" {
		hostname, _ := os.Hostname()
		workerID = fmt.Sprintf("%s-%d-%d", hostname, os.Getpid(), time.Now().UnixNano())
	}
	logger := s.logger
	if logger == nil {
		logger = slog.Default()
	}

	var waitGroup sync.WaitGroup
	for index := 0; index < concurrency; index++ {
		waitGroup.Add(1)
		go func(slot int) {
			defer waitGroup.Done()
			id := fmt.Sprintf("%s-%d", workerID, slot)
			for {
				if ctx.Err() != nil {
					return
				}
				job, claimed, err := s.jobStore.ClaimJobWithLease(ctx, id, time.Now(), s.leaseDuration)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					logger.Error("claim job failed", "worker_id", id, "error", err.Error())
					if !waitForRetry(ctx, time.Second) {
						return
					}
					continue
				}
				if !claimed {
					if !waitForRetry(ctx, s.pollInterval) {
						return
					}
					continue
				}
				if err := s.processJob(ctx, job); err != nil {
					if ctx.Err() == nil {
						logger.Error("process job failed", "job_id", job.ID, "error", err.Error())
					}
				}
			}
		}(index)
	}
	waitGroup.Wait()
	return nil
}

func waitForRetry(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		delay = time.Millisecond
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (s *Service) processJob(ctx context.Context, job jobs.Job) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.startJobStage(job)
	execCtx, cancelExecution := context.WithCancel(ctx)
	heartbeatCtx, stopHeartbeat := context.WithCancel(ctx)
	leaseLost := make(chan struct{})
	heartbeatDone := make(chan struct{})
	if job.LeaseOwner != "" {
		go func() {
			defer close(heartbeatDone)
			interval := s.leaseDuration / 3
			if interval < 100*time.Millisecond {
				interval = 100 * time.Millisecond
			}
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-heartbeatCtx.Done():
					return
				case <-ticker.C:
					renewed, err := s.jobStore.RenewJobLease(heartbeatCtx, job.ID, job.LeaseOwner, job.Attempts, time.Now(), s.leaseDuration)
					if err != nil {
						if heartbeatCtx.Err() != nil {
							return
						}
						s.logger.Error("renew job lease failed", "job_id", job.ID, "error", err.Error())
						continue
					}
					if !renewed {
						close(leaseLost)
						cancelExecution()
						return
					}
				}
			}
		}()
	} else {
		close(heartbeatDone)
	}
	executionErr := s.executeJob(execCtx, &job)
	cancelExecution()
	stopHeartbeat()
	<-heartbeatDone
	select {
	case <-leaseLost:
		return nil
	default:
	}
	if executionErr == nil {
		return nil
	}
	if errors.Is(executionErr, store.ErrLeaseLost) {
		return nil
	}
	if ctx.Err() != nil {
		// The lease remains owned by this worker until it expires. A shutdown
		// must not turn an in-flight job into a false business failure.
		return ctx.Err()
	}
	envelope := asAPIError(executionErr, job.RequestID)
	if envelope.Retryable && autoRetryAllowed(job.JobType) && job.Attempts < s.maxAttempts {
		nextAttemptAt := time.Now().Add(s.retryDelay(job.Attempts))
		if err := s.jobStore.DeferJobRetryWithLease(ctx, job.ID, job.LeaseOwner, job.Attempts, envelope, nextAttemptAt); err != nil {
			if errors.Is(err, store.ErrLeaseLost) {
				return nil
			}
			return fmt.Errorf("worker: defer job %s retry: %w", job.ID, err)
		}
		return nil
	}
	stage := "failed"
	if envelope.Retryable && job.Attempts >= s.maxAttempts {
		stage = "dead_letter"
	}
	if err := s.transition(ctx, &job, jobs.JobStateFailed, stage, envelope, job.ResultRef, job.FactSeq, job.IndexVersion); err != nil {
		if errors.Is(err, store.ErrLeaseLost) {
			return nil
		}
		return fmt.Errorf("worker: mark job %s failed: %w", job.ID, err)
	}
	return nil
}

func autoRetryAllowed(jobType jobs.JobType) bool {
	switch jobType {
	case jobs.JobTypeIngest, jobs.JobTypeFeedback, jobs.JobTypeRegression,
		jobs.JobTypeRollback, jobs.JobTypeEntryUpsert, jobs.JobTypeEntryEdit,
		jobs.JobTypeUploadCommit, jobs.JobTypeSnapshotRollback:
		return true
	default:
		return false
	}
}

func (s *Service) retryDelay(attempt int) time.Duration {
	base := s.retryBase
	if base <= 0 {
		base = 100 * time.Millisecond
	}
	limit := s.retryMax
	if limit <= 0 {
		limit = 5 * time.Second
	}
	if attempt < 1 {
		attempt = 1
	}
	delay := base
	for index := 1; index < attempt && delay < limit; index++ {
		if delay > limit/2 {
			return limit
		}
		delay *= 2
	}
	if delay > limit {
		return limit
	}
	return delay
}

func (s *Service) checkPreconditions(ctx context.Context, job *jobs.Job) error {
	if job.ExpectedSeq != nil {
		var current int64
		if err := s.db.RO().GetContext(ctx, &current, `SELECT COALESCE(MAX(seq), 0) FROM events WHERE tenant_id = ?`, job.TenantID); err != nil {
			return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
		}
		if current != *job.ExpectedSeq {
			return apierr.New(apierr.CodeVersionConflict, "expected_seq does not match current fact sequence").
				WithRequestID(job.RequestID).
				WithDetail("expected_seq", *job.ExpectedSeq).
				WithDetail("current_seq", current)
		}
	}
	if job.ExpectedStateVersion != nil {
		scope := governanceScopeForJob(job)
		if scope == "" {
			return apierr.New(apierr.CodeBadRequest, "expected_state_version requires a feedback scope").WithRequestID(job.RequestID)
		}
		var current int64
		state, err := store.LoadFeedbackState(ctx, s.db, job.TenantID, scope)
		if err == nil {
			current = state.StateVersion
		} else if !store.IsNoRows(err) {
			return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
		}
		if current != *job.ExpectedStateVersion {
			return apierr.New(apierr.CodeVersionConflict, "expected_state_version does not match current state version").
				WithRequestID(job.RequestID).
				WithDetail("expected_state_version", *job.ExpectedStateVersion).
				WithDetail("current_state_version", current)
		}
	}
	if job.ExpectedEntryVersion != nil {
		entryIDs, err := preconditionEntryIDs(job)
		if err != nil {
			return apierr.New(apierr.CodeBadRequest, err.Error()).WithRequestID(job.RequestID)
		}
		for _, entryID := range entryIDs {
			var current int64
			if err := s.db.RO().GetContext(ctx, &current, `SELECT version FROM entries WHERE tenant_id = ? AND id = ?`, job.TenantID, entryID); err != nil {
				return apierr.New(apierr.CodeVersionConflict, "expected entry version target was not found").
					WithRequestID(job.RequestID).
					WithDetail("entry_id", entryID)
			}
			if current != *job.ExpectedEntryVersion {
				return apierr.New(apierr.CodeVersionConflict, "expected_entry_version does not match current entry version").
					WithRequestID(job.RequestID).
					WithDetail("entry_id", entryID).
					WithDetail("expected_entry_version", *job.ExpectedEntryVersion).
					WithDetail("current_entry_version", current)
			}
		}
	}
	return nil
}

func preconditionEntryIDs(job *jobs.Job) ([]string, error) {
	var payload struct {
		Feedback *struct {
			TargetRefs []struct {
				EntryID string `json:"entry_id"`
			} `json:"target_refs"`
		} `json:"feedback"`
		EntryEdit *struct {
			EntryID string `json:"entry_id"`
		} `json:"entry_edit"`
		EntryUpsert *struct {
			Entry struct {
				ID string `json:"id"`
			} `json:"entry"`
		} `json:"entry_upsert"`
	}
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, fmt.Errorf("decode precondition payload: %w", err)
	}
	var ids []string
	if payload.Feedback != nil {
		for _, target := range payload.Feedback.TargetRefs {
			if target.EntryID != "" {
				ids = append(ids, target.EntryID)
			}
		}
	}
	if payload.EntryEdit != nil && payload.EntryEdit.EntryID != "" {
		ids = append(ids, payload.EntryEdit.EntryID)
	}
	if payload.EntryUpsert != nil && payload.EntryUpsert.Entry.ID != "" {
		ids = append(ids, payload.EntryUpsert.Entry.ID)
	}
	return ids, nil
}

func (s *Service) executeJob(ctx context.Context, job *jobs.Job) error {
	skipPreconditions := false
	if job.JobType == jobs.JobTypeFeedback || job.JobType == jobs.JobTypeRegression || job.JobType == jobs.JobTypeRollback ||
		job.JobType == jobs.JobTypeEntryUpsert || job.JobType == jobs.JobTypeEntryEdit {
		hasEffect, err := s.hasJobEffect(ctx, job.ID)
		if err != nil {
			return mapStoreError(err, job.RequestID)
		}
		skipPreconditions = hasEffect
	}
	if !skipPreconditions {
		if err := s.checkPreconditions(ctx, job); err != nil {
			return err
		}
	}
	if job.Status == jobs.JobStateCommitted {
		if err := s.transition(ctx, job, jobs.JobStateValidating, "validating", nil, job.ResultRef, job.FactSeq, job.IndexVersion); err != nil {
			return err
		}
	}

	switch job.JobType {
	case jobs.JobTypeIngest:
		return s.executeIngest(ctx, job)
	case jobs.JobTypeFeedback:
		return s.executeFeedback(ctx, job)
	case jobs.JobTypeRegression:
		return s.executeRegression(ctx, job)
	case jobs.JobTypeRollback:
		return s.executeRollback(ctx, job)
	case jobs.JobTypeEntryUpsert:
		return s.executeEntryUpsert(ctx, job)
	case jobs.JobTypeEntryEdit:
		return s.executeEntryEdit(ctx, job)
	case jobs.JobTypeUploadCommit:
		return s.executeUploadCommit(ctx, job)
	case jobs.JobTypeSnapshotRollback:
		return s.executeSnapshotRollback(ctx, job)
	default:
		return apierr.New(apierr.CodeBadRequest, fmt.Sprintf("job type %q is not supported", job.JobType)).WithRequestID(job.RequestID)
	}
}

func (s *Service) executeIngest(ctx context.Context, job *jobs.Job) error {
	if job.Status == jobs.JobStateValidating {
		if err := s.transition(ctx, job, jobs.JobStateIngesting, "ingesting", nil, job.ResultRef, job.FactSeq, job.IndexVersion); err != nil {
			return err
		}
	}
	if job.Status == jobs.JobStateIngesting {
		if s.ingest == nil {
			return apierr.New(apierr.CodeWorkerUnavailable, "ingest service is not configured").WithRequestID(job.RequestID)
		}
		result, err := s.ingest.HandleIngest(ctx, *job)
		if err != nil {
			return asAPIError(err, job.RequestID)
		}
		job.FactSeq = result.FactSeq
		job.IndexVersion = result.IndexVersion
		resultJSON, err := json.Marshal(map[string]any{
			"entry_ids":   result.EntryIDs,
			"chunk_count": result.ChunkCount,
			"event_seq":   result.FactSeq,
			"idempotent":  result.Idempotent,
		})
		if err != nil {
			return apierr.New(apierr.CodeInternal, "encode ingest result").WithRequestID(job.RequestID)
		}
		if err := s.jobStore.SetJobResult(ctx, job.ID, resultJSON); err != nil {
			return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
		}
		job.Result = resultJSON
		manifest, err := s.prepareCurrentSnapshot(ctx, job)
		if err != nil {
			return apierr.New(apierr.CodeIndexUnavailable, err.Error()).WithRequestID(job.RequestID)
		}
		job.FactSeq = manifest.FactSeq
		job.IndexVersion = manifest.IndexVersion
		job.ResultRef = manifest.ArtifactURI
		if err := s.transition(ctx, job, jobs.JobStateIndexing, "indexing", nil, job.ResultRef, job.FactSeq, job.IndexVersion); err != nil {
			return err
		}
	}
	if job.Status != jobs.JobStateIndexing {
		return apierr.New(apierr.CodeConflict, fmt.Sprintf("ingest job cannot execute from state %q", job.Status)).WithRequestID(job.RequestID)
	}
	if err := s.activateStoredSnapshot(ctx, job); err != nil {
		return err
	}
	return s.transition(ctx, job, jobs.JobStateSucceeded, "succeeded", nil, job.ResultRef, job.FactSeq, job.IndexVersion)
}

func (s *Service) executeSnapshotRollback(ctx context.Context, job *jobs.Job) error {
	if job.Status == jobs.JobStateValidating {
		if err := s.transition(ctx, job, jobs.JobStateIndexing, "indexing", nil, job.ResultRef, job.FactSeq, job.IndexVersion); err != nil {
			return err
		}
	}
	if job.Status != jobs.JobStateIndexing {
		return apierr.New(apierr.CodeConflict, fmt.Sprintf("snapshot rollback job cannot execute from state %q", job.Status)).WithRequestID(job.RequestID)
	}
	var payload struct {
		SnapshotRollback *struct {
			TargetIndexVersion         string  `json:"target_index_version"`
			ExpectedActiveIndexVersion *string `json:"expected_active_index_version,omitempty"`
			Reason                     string  `json:"reason,omitempty"`
		} `json:"snapshot_rollback"`
	}
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return apierr.New(apierr.CodeBadRequest, "invalid snapshot rollback payload").WithRequestID(job.RequestID)
	}
	if payload.SnapshotRollback == nil || strings.TrimSpace(payload.SnapshotRollback.TargetIndexVersion) == "" {
		return apierr.New(apierr.CodeBadRequest, "snapshot rollback target_index_version is required").WithRequestID(job.RequestID)
	}
	response, err := s.rollbackSnapshot(
		ctx,
		jobRequestContext(*job),
		payload.SnapshotRollback.TargetIndexVersion,
		payload.SnapshotRollback.ExpectedActiveIndexVersion,
		payload.SnapshotRollback.Reason,
	)
	if err != nil {
		return asAPIError(err, job.RequestID)
	}
	result := map[string]any{
		"active_index_version": response.GetActiveIndexVersion(),
		"fact_seq":             response.GetFactSeq(),
		"idempotent":           response.GetPreviousActiveIndexVersion() == response.GetActiveIndexVersion(),
	}
	if previous := response.GetPreviousActiveIndexVersion(); previous != "" {
		result["previous_active_index_version"] = previous
	}
	resultJSON, err := json.Marshal(result)
	if err != nil {
		return apierr.New(apierr.CodeInternal, "encode snapshot rollback result").WithRequestID(job.RequestID)
	}
	if err := s.jobStore.SetJobResult(ctx, job.ID, resultJSON); err != nil {
		return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	job.Result = resultJSON
	job.IndexVersion = response.GetActiveIndexVersion()
	job.FactSeq = response.GetFactSeq()
	return s.transition(ctx, job, jobs.JobStateSucceeded, "succeeded", nil, job.ResultRef, job.FactSeq, job.IndexVersion)
}

func (s *Service) transition(
	ctx context.Context,
	job *jobs.Job,
	next jobs.JobState,
	stage string,
	jobErr *apierr.Error,
	resultRef string,
	factSeq int64,
	indexVersion string,
) error {
	s.startJobStage(*job)
	if err := s.jobStore.UpdateJobStateWithLease(ctx, job.ID, job.LeaseOwner, job.Attempts, next, stage, job.Attempts, jobErr, resultRef, factSeq, job.StateVersion, indexVersion); err != nil {
		return err
	}
	job.Status = next
	job.Stage = stage
	job.Revision++
	job.ResultRef = resultRef
	job.FactSeq = factSeq
	job.IndexVersion = indexVersion
	if jobErr != nil {
		job.LastErrorCode = string(jobErr.Code)
		job.LastErrorMessage = jobErr.Message
	}
	s.finishJobStage(ctx, *job, stage)
	return nil
}

func asAPIError(err error, requestID string) *apierr.Error {
	if err == nil {
		return nil
	}
	return apierr.FromError(err, requestID)
}
