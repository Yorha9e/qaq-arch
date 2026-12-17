package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/ingest"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/upload"
)

type uploadMetadata struct {
	Title      string `json:"title"`
	SourceURI  string `json:"source_uri"`
	SourceType string `json:"source_type"`
}

type uploadJobResult struct {
	EntryIDs       []string `json:"entry_ids"`
	ChunkCount     int      `json:"chunk_count"`
	EventSeq       int64    `json:"event_seq"`
	UploadID       string   `json:"upload_id"`
	ManifestSHA256 string   `json:"manifest_sha256"`
	ReasonCodes    []string `json:"reason_codes,omitempty"`
}

func (s *Service) executeUploadCommit(ctx context.Context, job *jobs.Job) error {
	if s.uploadStore == nil {
		return apierr.New(apierr.CodeWorkerUnavailable, "upload store is not configured").WithRequestID(job.RequestID)
	}
	session, err := s.uploadStore.GetSessionByJobID(ctx, job.ID)
	if err != nil {
		return mapStoreError(err, job.RequestID)
	}
	if job.Status == jobs.JobStateValidating {
		if err := s.validateUploadCommit(ctx, job, session); err != nil {
			return err
		}
		if err := s.transition(ctx, job, jobs.JobStateIngesting, string(jobs.JobStateIngesting), nil, job.ResultRef, job.FactSeq, job.IndexVersion); err != nil {
			return err
		}
	}
	if job.Status == jobs.JobStateIngesting {
		if s.ingest == nil {
			return apierr.New(apierr.CodeWorkerUnavailable, "ingest service is not configured").WithRequestID(job.RequestID)
		}
		result := uploadJobResult{
			EntryIDs: []string{}, UploadID: session.ID, ManifestSHA256: session.ManifestSHA256,
			EventSeq: session.FactSeq,
		}
		if len(job.Result) > 0 {
			if err := json.Unmarshal(job.Result, &result); err != nil {
				return apierr.New(apierr.CodeFactStoreUnavailable, "stored upload result is invalid").WithRequestID(job.RequestID)
			}
		}
		result.UploadID = session.ID
		result.ManifestSHA256 = session.ManifestSHA256
		result.ReasonCodes = nil
		if result.EntryIDs == nil {
			result.EntryIDs = []string{}
		}
		metadata := uploadMetadata{}
		if len(session.Metadata) > 0 {
			if err := json.Unmarshal(session.Metadata, &metadata); err != nil {
				return apierr.New(apierr.CodeBadRequest, "upload metadata is invalid").WithRequestID(job.RequestID)
			}
		}
		for _, file := range session.Files {
			if file.IngestedAt != nil {
				continue
			}
			artifactPath, err := s.uploadArtifactPath(file.ArtifactURI)
			if err != nil {
				return s.uploadFileProcessingError(ctx, job, session, file, result, apierr.New(apierr.CodeFactStoreUnavailable, "resolve upload artifact").WithRequestID(job.RequestID))
			}
			content, err := os.ReadFile(artifactPath)
			if err != nil {
				return s.uploadFileProcessingError(ctx, job, session, file, result, apierr.New(apierr.CodeFactStoreUnavailable, "read upload artifact").WithRequestID(job.RequestID))
			}
			payload, err := json.Marshal(map[string]any{
				"schema_version": "ingest-v1",
				"path":           file.Path,
				"format":         "md",
				"content":        string(content),
				"scope":          uploadScope(session),
				"project_id":     session.ProjectID,
				"source_type":    uploadSourceType(metadata),
			})
			if err != nil {
				return apierr.New(apierr.CodeInternal, "encode upload ingest payload").WithRequestID(job.RequestID)
			}
			ingestJob := *job
			ingestJob.JobType = jobs.JobTypeIngest
			ingestJob.Payload = payload
			ingestJob.ProjectID = session.ProjectID
			ingestResult, err := s.ingest.HandleIngest(ctx, ingestJob)
			if err != nil {
				return s.uploadFileProcessingError(ctx, job, session, file, result, asAPIError(err, job.RequestID))
			}
			if err := s.uploadStore.MarkFileIngested(ctx, session.ID, file.FileID, ingestResult.FactSeq); err != nil {
				return mapStoreError(err, job.RequestID)
			}
			if ingestResult.FactSeq > session.FactSeq {
				session.FactSeq = ingestResult.FactSeq
			}
			result.EntryIDs = append(result.EntryIDs, ingestResult.EntryIDs...)
			result.ChunkCount += ingestResult.ChunkCount
			result.EventSeq = session.FactSeq
		}
		job.FactSeq = session.FactSeq
		job.IndexVersion = fmt.Sprintf("idx-%d", session.FactSeq)
		encoded, err := json.Marshal(result)
		if err != nil {
			return apierr.New(apierr.CodeInternal, "encode upload result").WithRequestID(job.RequestID)
		}
		if err := s.jobStore.SetJobResult(ctx, job.ID, encoded); err != nil {
			return mapStoreError(err, job.RequestID)
		}
		job.Result = encoded
		if err := s.prepareUploadSnapshot(ctx, job); err != nil {
			return err
		}
		if err := s.transition(ctx, job, jobs.JobStateIndexing, string(jobs.JobStateIndexing), nil, job.ResultRef, job.FactSeq, job.IndexVersion); err != nil {
			return err
		}
	}
	if job.Status != jobs.JobStateIndexing {
		return apierr.New(apierr.CodeConflict, fmt.Sprintf("upload job cannot execute from state %q", job.Status)).WithRequestID(job.RequestID)
	}
	if job.IndexVersion == "" {
		job.IndexVersion = fmt.Sprintf("idx-%d", job.FactSeq)
	}
	return s.finishUploadSnapshot(ctx, job, jobs.JobStateSucceeded)
}

func (s *Service) validateUploadCommit(ctx context.Context, job *jobs.Job, session store.UploadSession) error {
	// Expiry gates create/upload/commit only. Once committed, processing and
	// admin retry must not fail merely because the upload window elapsed.
	manifests := make([]upload.FileManifest, 0, len(session.Files))
	for _, file := range session.Files {
		if !file.SHA256Verified || strings.TrimSpace(file.ArtifactURI) == "" {
			return apierr.New(apierr.CodeConflict, "upload contains unverified files").WithRequestID(job.RequestID)
		}
		if !upload.SafeRelativePath(file.Path) || (file.Format != "md" && file.Format != "text") {
			return apierr.New(apierr.CodeBadRequest, "upload file manifest is invalid").WithRequestID(job.RequestID)
		}
		artifactPath, err := s.uploadArtifactPath(file.ArtifactURI)
		if err != nil {
			return apierr.New(apierr.CodeFactStoreUnavailable, "upload artifact path is outside the upload root").WithRequestID(job.RequestID)
		}
		content, err := os.ReadFile(artifactPath)
		if err != nil {
			return apierr.New(apierr.CodeFactStoreUnavailable, "read upload artifact").WithRequestID(job.RequestID)
		}
		if int64(len(content)) != file.SizeBytes {
			return apierr.New(apierr.CodeBadRequest, "upload artifact size changed after verification").WithRequestID(job.RequestID)
		}
		sum := sha256.Sum256(content)
		if hex.EncodeToString(sum[:]) != file.SHA256 {
			return apierr.New(apierr.CodeBadRequest, "upload artifact sha256 changed after verification").WithRequestID(job.RequestID)
		}
		metadata := uploadMetadata{}
		if len(session.Metadata) > 0 {
			if err := json.Unmarshal(session.Metadata, &metadata); err != nil {
				return apierr.New(apierr.CodeBadRequest, "upload metadata is invalid").WithRequestID(job.RequestID)
			}
		}
		if _, err := ingest.NormalizeMarkdown(file.Path, string(content), uploadScope(session), session.ProjectID, session.TenantID, uploadSourceType(metadata)); err != nil {
			return apierr.New(apierr.CodeBadRequest, fmt.Sprintf("normalize upload file %s: %v", file.Path, err)).WithRequestID(job.RequestID)
		}
		manifests = append(manifests, upload.FileManifest{
			FileID: file.FileID, Path: file.Path, Format: file.Format,
			SizeBytes: file.SizeBytes, SHA256: file.SHA256,
		})
	}
	if hash := upload.ManifestSHA256(manifests); hash != session.ManifestSHA256 {
		return apierr.New(apierr.CodeBadRequest, "upload manifest hash changed after create").WithRequestID(job.RequestID)
	}
	return nil
}

func (s *Service) uploadFileProcessingError(ctx context.Context, job *jobs.Job, session store.UploadSession, file store.UploadFile, result uploadJobResult, processingErr *apierr.Error) error {
	if markErr := s.uploadStore.MarkFileFailed(ctx, session.ID, file.FileID, string(processingErr.Code), processingErr.Message); markErr != nil {
		return errors.Join(processingErr, markErr)
	}
	if session.FactSeq <= 0 {
		return processingErr
	}
	result.EventSeq = session.FactSeq
	result.ReasonCodes = []string{"file_failed", string(processingErr.Code)}
	encoded, err := json.Marshal(result)
	if err != nil {
		return errors.Join(processingErr, err)
	}
	if err := s.jobStore.SetJobResult(ctx, job.ID, encoded); err != nil {
		return errors.Join(processingErr, err)
	}
	job.Result = encoded
	job.FactSeq = session.FactSeq
	job.IndexVersion = fmt.Sprintf("idx-%d", session.FactSeq)
	if err := s.prepareUploadSnapshot(ctx, job); err != nil {
		return errors.Join(processingErr, err)
	}
	if err := s.transition(ctx, job, jobs.JobStateIndexing, string(jobs.JobStateIndexing), nil, job.ResultRef, job.FactSeq, job.IndexVersion); err != nil {
		return errors.Join(processingErr, err)
	}
	if err := s.finishUploadSnapshot(ctx, job, jobs.JobStatePartial); err != nil {
		return errors.Join(processingErr, err)
	}
	return nil
}

func (s *Service) prepareUploadSnapshot(ctx context.Context, job *jobs.Job) error {
	// Select the current tenant water level inside the builder's read
	// transaction before recording the indexing state.
	manifest, err := s.prepareCurrentSnapshot(ctx, job)
	if err != nil {
		return apierr.New(apierr.CodeIndexUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	if manifest.FactSeq <= 0 {
		return apierr.New(apierr.CodeFactStoreUnavailable, "upload has no committed fact sequence").WithRequestID(job.RequestID)
	}
	job.FactSeq = manifest.FactSeq
	job.IndexVersion = manifest.IndexVersion
	job.ResultRef = manifest.ArtifactURI
	return nil
}

func (s *Service) finishUploadSnapshot(ctx context.Context, job *jobs.Job, terminal jobs.JobState) error {
	if err := s.activateStoredSnapshot(ctx, job); err != nil {
		return err
	}
	stage := string(terminal)
	var jobErr *apierr.Error
	if terminal == jobs.JobStatePartial {
		jobErr = apierr.New(apierr.CodeConflict, "upload completed partially").WithRequestID(job.RequestID)
	}
	return s.transition(ctx, job, terminal, stage, jobErr, job.ResultRef, job.FactSeq, job.IndexVersion)
}

func uploadScope(session store.UploadSession) string {
	if session.ProjectID != "" {
		return "project:" + session.ProjectID
	}
	if session.OrgID != "" {
		return "org:" + session.OrgID
	}
	return "global"
}

func uploadSourceType(metadata uploadMetadata) string {
	return metadata.SourceType
}
