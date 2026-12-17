package worker

import (
	"context"
	"encoding/json"
	"fmt"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/ingest"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"google.golang.org/protobuf/encoding/protojson"
)

func (s *Service) executeEntryUpsert(ctx context.Context, job *jobs.Job) error {
	return s.executeEntryWrite(ctx, job, jobs.JobTypeEntryUpsert)
}

func (s *Service) executeEntryEdit(ctx context.Context, job *jobs.Job) error {
	return s.executeEntryWrite(ctx, job, jobs.JobTypeEntryEdit)
}

func (s *Service) executeEntryWrite(ctx context.Context, job *jobs.Job, jobType jobs.JobType) error {
	if job.Status == jobs.JobStateValidating {
		if err := s.transition(ctx, job, jobs.JobStateIngesting, string(jobs.JobStateIngesting), nil, job.ResultRef, job.FactSeq, job.IndexVersion); err != nil {
			return err
		}
	}
	if job.Status == jobs.JobStateIngesting {
		if s.ingest == nil {
			return apierr.New(apierr.CodeWorkerUnavailable, "ingest service is not configured").WithRequestID(job.RequestID)
		}
		var result ingest.EntryWriteResult
		effect, err := store.LoadJobEffect(ctx, s.db, job.ID)
		if err == nil {
			if effect.TenantID != job.TenantID || effect.JobType != string(job.JobType) {
				return apierr.New(apierr.CodeFactStoreUnavailable, "job effect identity mismatch").WithRequestID(job.RequestID)
			}
			result, err = entryResultFromEffect(effect)
			if err != nil {
				return err
			}
		} else if !store.IsNoRows(err) {
			return mapStoreError(err, job.RequestID)
		} else {
			entry, entryID, err := entryWriteFromJob(*job, jobType)
			if err != nil {
				return err
			}
			if jobType == jobs.JobTypeEntryUpsert {
				result, err = s.ingest.HandleEntryUpsert(ctx, *job, entry)
			} else {
				result, err = s.ingest.HandleEntryEdit(ctx, *job, entryID, entry, "")
			}
			if err != nil {
				return asAPIError(err, job.RequestID)
			}
		}
		resultJSON, err := json.Marshal(map[string]any{
			"entry_ids": result.EntryIDs, "chunk_count": result.ChunkCount, "event_seq": result.FactSeq,
			"idempotent": result.Idempotent, "superseded": result.Superseded,
		})
		if err != nil {
			return apierr.New(apierr.CodeInternal, "encode entry result").WithRequestID(job.RequestID)
		}
		if err := s.jobStore.SetJobResult(ctx, job.ID, resultJSON); err != nil {
			return mapStoreError(err, job.RequestID)
		}
		job.Result = resultJSON
		job.FactSeq = result.FactSeq
		job.IndexVersion = result.IndexVersion
		manifest, err := s.prepareCurrentSnapshot(ctx, job)
		if err != nil {
			return apierr.New(apierr.CodeIndexUnavailable, err.Error()).WithRequestID(job.RequestID)
		}
		job.FactSeq = manifest.FactSeq
		job.IndexVersion = manifest.IndexVersion
		job.ResultRef = manifest.ArtifactURI
		if err := s.transition(ctx, job, jobs.JobStateIndexing, string(jobs.JobStateIndexing), nil, job.ResultRef, job.FactSeq, job.IndexVersion); err != nil {
			return err
		}
	}
	if job.Status != jobs.JobStateIndexing {
		return apierr.New(apierr.CodeConflict, fmt.Sprintf("entry job cannot execute from state %q", job.Status)).WithRequestID(job.RequestID)
	}
	if err := s.activateStoredSnapshot(ctx, job); err != nil {
		return err
	}
	return s.transition(ctx, job, jobs.JobStateSucceeded, string(jobs.JobStateSucceeded), nil, job.ResultRef, job.FactSeq, job.IndexVersion)
}

func entryWriteFromJob(job jobs.Job, jobType jobs.JobType) (ingest.EntryWrite, string, error) {
	var payload workerv1.JobPayload
	if err := protojson.Unmarshal(job.Payload, &payload); err != nil {
		return ingest.EntryWrite{}, "", apierr.New(apierr.CodeBadRequest, "invalid entry payload JSON").WithRequestID(job.RequestID)
	}
	var item *workerv1.Entry
	entryID := ""
	switch jobType {
	case jobs.JobTypeEntryUpsert:
		if payload.GetEntryUpsert() == nil {
			return ingest.EntryWrite{}, "", apierr.New(apierr.CodeBadRequest, "entry_upsert payload is required").WithRequestID(job.RequestID)
		}
		item = payload.GetEntryUpsert().GetEntry()
	case jobs.JobTypeEntryEdit:
		if payload.GetEntryEdit() == nil {
			return ingest.EntryWrite{}, "", apierr.New(apierr.CodeBadRequest, "entry_edit payload is required").WithRequestID(job.RequestID)
		}
		entryID = payload.GetEntryEdit().GetEntryId()
		item = payload.GetEntryEdit().GetEntry()
	default:
		return ingest.EntryWrite{}, "", apierr.New(apierr.CodeBadRequest, "unsupported entry job type").WithRequestID(job.RequestID)
	}
	if item == nil {
		return ingest.EntryWrite{}, "", apierr.New(apierr.CodeBadRequest, "entry is required").WithRequestID(job.RequestID)
	}
	return ingest.EntryWrite{
		ID: item.GetId(), Path: item.GetPath(), Section: item.GetSection(), BlockIdx: int(item.GetBlockIdx()),
		Text: item.GetText(), Scope: item.GetScope(), ProjectID: item.GetProjectId(), Status: item.GetStatus(),
		SourceType: item.GetSourceType(), Version: item.GetVersion(),
		AliasOf: item.GetAliasOf(), ConflictWith: append([]string(nil), item.GetConflictWith()...),
		SourceRef: item.GetSourceRef(),
	}, entryID, nil
}

func entryResultFromEffect(effect store.JobEffect) (ingest.EntryWriteResult, error) {
	var result ingest.EntryWriteResult
	if err := json.Unmarshal(effect.ResultJSON, &result); err != nil {
		return ingest.EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, "stored entry effect is invalid")
	}
	result.FactSeq = effect.FactSeq
	result.IndexVersion = effect.IndexVersion
	return result, nil
}
