package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

const (
	adminJobRetryRequested       = "admin.job_retry_requested"
	adminJobRetryApplied         = "admin.job_retry_applied"
	adminJobRetryFailed          = "admin.job_retry_failed"
	adminJobRetryAuditFailedCode = "admin_job_retry_audit_failed"
)

type retryEvent struct {
	Event      string `json:"event"`
	JobID      string `json:"job_id"`
	Reason     string `json:"reason"`
	NextStatus string `json:"next_status"`
}

// RetryJob re-queues a failed, partial, or cancelled job. If facts were already
// committed, execution resumes at indexing so ingest/feedback writes are not
// duplicated.
func (s *Service) RetryJob(ctx context.Context, req *workerv1.RetryJobRequest) (*workerv1.RetryJobResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "RetryJob request is required")
	}
	requestCtx, err := s.normalizeRequestContext(ctx, req.GetContext(), req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	if err := s.requireJobAdmin(ctx, requestCtx.GetRequestId()); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.GetJobId()) == "" {
		return nil, apierr.New(apierr.CodeBadRequest, "job_id is required").WithRequestID(requestCtx.GetRequestId())
	}
	job, err := s.jobStore.GetJob(ctx, req.GetJobId())
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	if err := authorizeJobTenant(requestCtx, job); err != nil {
		return nil, err
	}
	if !jobs.IsTerminal(job.Status) || job.Status == jobs.JobStateSucceeded {
		return nil, apierr.New(apierr.CodeConflict, "only failed, partial, or cancelled jobs can be retried").WithRequestID(requestCtx.GetRequestId())
	}

	nextStatus := jobs.JobStateValidating
	if job.FactSeq > 0 {
		nextStatus = jobs.JobStateIndexing
	}
	if job.JobType == jobs.JobTypeUploadCommit {
		// Upload retries revalidate artifacts and resume from per-file progress.
		nextStatus = jobs.JobStateValidating
	}
	auditDetails := retryAuditDetails(requestCtx, job)
	if err := s.appendOpsAudit(ctx, requestCtx.GetActorOrServiceIdentity(), requestCtx.GetRequestId(), adminJobRetryRequested, auditDetails); err != nil {
		return nil, mapOpsAuditError(err, requestCtx.GetRequestId())
	}
	if err := s.applyJobRetry(ctx, requestCtx, job, nextStatus, req.GetReason()); err != nil {
		s.recordRetryFailure(ctx, requestCtx, job, "worker_retry_failed")
		return nil, err
	}

	auditDetails["status"] = string(nextStatus)
	if err := s.appendOpsAudit(ctx, requestCtx.GetActorOrServiceIdentity(), requestCtx.GetRequestId(), adminJobRetryApplied, auditDetails); err != nil {
		s.recordRetryFailure(ctx, requestCtx, job, adminJobRetryAuditFailedCode)
		return nil, apierr.New(apierr.CodeInternal, "job retry applied but audit recording failed").
			WithRequestID(requestCtx.GetRequestId()).
			WithDetail("retry_applied", true).
			WithDetail("error_code", adminJobRetryAuditFailedCode)
	}

	job, err = s.jobStore.GetJob(ctx, job.ID)
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	return &workerv1.RetryJobResponse{Job: jobToProto(job), SchemaVersion: serviceSchemaVersion}, nil
}

func (s *Service) applyJobRetry(ctx context.Context, requestCtx *commonv1.RequestContext, job jobs.Job, nextStatus jobs.JobState, reason string) error {
	now := time.Now().UTC()
	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(requestCtx.GetRequestId())
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, `UPDATE jobs SET status=?, stage=?,
		attempts=0, last_error_code='', last_error_message='', finished_at=NULL,
		dead_lettered=0, lease_owner='', lease_until=NULL,
		revision=revision+1, updated_at=?
		WHERE id=? AND status IN (?,?,?)`,
		nextStatus, nextStatus, now.UnixNano(), job.ID,
		jobs.JobStateFailed, jobs.JobStatePartial, jobs.JobStateCancelled)
	if err != nil {
		return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(requestCtx.GetRequestId())
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(requestCtx.GetRequestId())
	}
	if affected != 1 {
		return apierr.New(apierr.CodeConflict, "job state changed before retry").WithRequestID(requestCtx.GetRequestId())
	}
	if job.JobType == jobs.JobTypeUploadCommit {
		if _, err := tx.ExecContext(ctx, `UPDATE upload_sessions SET status=?, updated_at=? WHERE job_id=?`, nextStatus, now.UnixNano(), job.ID); err != nil {
			return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(requestCtx.GetRequestId())
		}
	}
	payload, err := json.Marshal(retryEvent{
		Event:      "job.retry_requested",
		JobID:      job.ID,
		Reason:     reason,
		NextStatus: string(nextStatus),
	})
	if err != nil {
		return apierr.New(apierr.CodeInternal, fmt.Sprintf("encode retry event: %v", err)).WithRequestID(requestCtx.GetRequestId())
	}
	if _, err := store.AppendEventTx(ctx, tx, job.TenantID, job.Actor, payload); err != nil {
		return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(requestCtx.GetRequestId())
	}
	if _, err := store.AppendOutboxTx(ctx, tx, job.TenantID, job.ID, "job.retry_requested", payload); err != nil {
		return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(requestCtx.GetRequestId())
	}
	if err := tx.Commit(); err != nil {
		return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(requestCtx.GetRequestId())
	}
	return nil
}

func retryAuditDetails(requestCtx *commonv1.RequestContext, job jobs.Job) map[string]any {
	return map[string]any{
		"job_id":     job.ID,
		"tenant_id":  job.TenantID,
		"project_id": job.ProjectID,
		"org_id":     job.OrgID,
		"actor":      requestCtx.GetActorOrServiceIdentity(),
	}
}

func (s *Service) recordRetryFailure(ctx context.Context, requestCtx *commonv1.RequestContext, job jobs.Job, errorCode string) {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	details := retryAuditDetails(requestCtx, job)
	details["error_code"] = errorCode
	_ = s.appendOpsAudit(recordCtx, requestCtx.GetActorOrServiceIdentity(), requestCtx.GetRequestId(), adminJobRetryFailed, details)
}
