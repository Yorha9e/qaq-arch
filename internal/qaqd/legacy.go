package qaqd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/governance"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (s *Server) ensureLegacySync(w http.ResponseWriter, r *http.Request, projectID, scope string) bool {
	if projectID == "" && strings.HasPrefix(scope, "project:") {
		projectID = strings.TrimPrefix(scope, "project:")
	}
	if scope == "" && projectID != "" {
		scope = "project:" + projectID
	}
	claims, ok := transport.ClaimsFromContext(r.Context())
	if !ok {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeUnauthorized, "authenticated claims are required"))
		return false
	}
	if !s.migrationConfig().LegacySyncAllowed(claims.TenantID, projectID, scope) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeNotFound, "legacy sync is disabled for this migration scope"))
		return false
	}
	return true
}

type legacyRetrieveRequest struct {
	SchemaVersion string          `json:"schema_version"`
	Query         string          `json:"query"`
	Filter        json.RawMessage `json:"filter"`
	K             *int            `json:"k"`
}

type legacyFilter struct {
	ProjectID string `json:"project_id"`
	Scope     string `json:"scope"`
}

type legacyHitMeta struct {
	Status       string   `json:"status"`
	SourceType   string   `json:"source_type"`
	Auth         float64  `json:"auth"`
	AnchorState  string   `json:"anchor_state"`
	Scope        string   `json:"scope"`
	ProjectID    string   `json:"project_id"`
	Conflict     bool     `json:"conflict"`
	ConflictWith []string `json:"conflict_with,omitempty"`
	Alias        bool     `json:"alias"`
	CanonicalID  string   `json:"canonical_id,omitempty"`
	Version      int64    `json:"version"`
	SourceRef    string   `json:"source_ref"`
	Date         string   `json:"date,omitempty"`
	MatchedBy    []string `json:"matched_by,omitempty"`
	RRF          float64  `json:"rrf,omitempty"`
	BM25         float64  `json:"bm25,omitempty"`
	Qualified    bool     `json:"qualified"`
}

type legacyHit struct {
	ChunkID  string        `json:"chunk_id"`
	EntryIDs []string      `json:"entry_ids"`
	Text     string        `json:"text"`
	Meta     legacyHitMeta `json:"meta"`
	Sim      float64       `json:"sim"`
}

type legacyRetrieveResponse struct {
	SchemaVersion string      `json:"schema_version"`
	Hits          []legacyHit `json:"hits"`
	Folded        int32       `json:"folded"`
	PoolSize      int32       `json:"pool_size"`
	CorrelationID string      `json:"correlation_id"`
}

func (s *Server) handleLegacyRetrieve(w http.ResponseWriter, r *http.Request) {
	var input legacyRetrieveRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	filter, err := parseLegacyFilter(input.Filter)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	claims, ok := transport.ClaimsFromContext(r.Context())
	if !ok {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeUnauthorized, "authenticated claims are required"))
		return
	}
	if !s.ensureLegacySync(w, r, filter.ProjectID, filter.Scope) {
		return
	}
	includeGlobal := true
	projectIDs := []string(nil)
	orgIDs := []string(nil)
	scopes := []string(nil)
	switch filter.Scope {
	case "global":
		if filter.ProjectID != "" {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "global scope cannot be combined with project_id"))
			return
		}
	case "project:" + filter.ProjectID:
		includeGlobal = false
		projectIDs = []string{filter.ProjectID}
		scopes = []string{filter.Scope}
	default:
		if strings.HasPrefix(filter.Scope, "project:") {
			projectID := strings.TrimPrefix(filter.Scope, "project:")
			if filter.ProjectID != "" && filter.ProjectID != projectID {
				apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "scope and project_id disagree"))
				return
			}
			filter.ProjectID = projectID
			includeGlobal = false
			projectIDs = []string{projectID}
			scopes = []string{filter.Scope}
		} else if strings.HasPrefix(filter.Scope, "org:") {
			includeGlobal = false
			orgIDs = []string{strings.TrimPrefix(filter.Scope, "org:")}
			scopes = []string{filter.Scope}
		}
	}
	if filter.Scope == "" && filter.ProjectID != "" {
		projectIDs = []string{filter.ProjectID}
	}
	result, err := s.search(r.Context(), searchRequest{
		SchemaVersion: input.SchemaVersion,
		Context: &requestContextInput{
			TenantID: claims.TenantID, ProjectID: filter.ProjectID, PolicyID: "",
		},
		QueryText: input.Query,
		K:         input.K,
		Visibility: &visibilityInput{
			IncludeGlobal: &includeGlobal,
			ProjectIDs:    projectIDs,
			OrgIDs:        orgIDs,
			scopes:        scopes,
		},
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	hits := make([]legacyHit, 0, len(result.Proto.Representatives))
	for _, representative := range result.Proto.Representatives {
		hits = append(hits, legacyHit{
			ChunkID:  representative.ChunkId,
			EntryIDs: []string{representative.EntryId},
			Text:     representative.Text,
			Meta: legacyHitMeta{
				Status: representative.Status, SourceType: representative.SourceType,
				Auth:        governance.AuthFor(representative.SourceType, representative.Alias),
				AnchorState: representative.AnchorState, Scope: representative.Scope, ProjectID: representative.ProjectId,
				Conflict: representative.Conflict, ConflictWith: append([]string(nil), representative.ConflictWith...),
				Alias: representative.Alias, CanonicalID: representative.CanonicalId, Version: representative.Version,
				SourceRef: representative.SourceRef, Date: representative.Date, MatchedBy: append([]string(nil), representative.MatchedBy...),
				RRF: representative.Rrf, BM25: representative.Bm25, Qualified: representative.Qualified,
			},
			Sim: representative.Sim,
		})
	}
	writeJSON(w, http.StatusOK, legacyRetrieveResponse{
		SchemaVersion: SchemaVersion,
		Hits:          hits,
		Folded:        result.Proto.Folded,
		PoolSize:      result.Proto.PoolSize,
		CorrelationID: requestID(r.Context()),
	})
}

func parseLegacyFilter(data json.RawMessage) (legacyFilter, error) {
	var filter legacyFilter
	if len(data) == 0 || string(data) == "null" {
		return filter, apierr.New(apierr.CodeBadRequest, "filter is required")
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(data, &values); err != nil {
		return filter, apierr.New(apierr.CodeBadRequest, "filter must be an object")
	}
	for key := range values {
		if key != "project_id" && key != "scope" {
			return filter, apierr.New(apierr.CodeUnsupportedFilter, "unsupported filter field: "+key)
		}
	}
	if raw, ok := values["project_id"]; ok {
		if err := json.Unmarshal(raw, &filter.ProjectID); err != nil {
			return filter, apierr.New(apierr.CodeBadRequest, "filter.project_id must be a string")
		}
		if filter.ProjectID != "" && !identifierPattern.MatchString(filter.ProjectID) {
			return filter, apierr.New(apierr.CodeBadRequest, "invalid filter.project_id")
		}
	}
	if raw, ok := values["scope"]; ok {
		if err := json.Unmarshal(raw, &filter.Scope); err != nil {
			return filter, apierr.New(apierr.CodeBadRequest, "filter.scope must be a string")
		}
		if filter.Scope != "" && !scopePattern.MatchString(filter.Scope) {
			return filter, apierr.New(apierr.CodeBadRequest, "invalid filter.scope")
		}
	}
	return filter, nil
}

type legacyIngestRequest struct {
	SchemaVersion string `json:"schema_version"`
	Path          string `json:"path"`
	Format        string `json:"format"`
	Content       string `json:"content"`
	Scope         string `json:"scope"`
	ProjectID     string `json:"project_id"`
	SourceType    string `json:"source_type"`
}

type legacyIngestResponse struct {
	SchemaVersion string   `json:"schema_version"`
	EntryIDs      []string `json:"entry_ids"`
	ChunkCount    int      `json:"chunk_count"`
	EventSeq      int64    `json:"event_seq"`
	Idempotent    bool     `json:"idempotent"`
	Superseded    []string `json:"superseded"`
}

func (s *Server) handleLegacyIngest(w http.ResponseWriter, r *http.Request) {
	var input legacyIngestRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	claims, ok := transport.ClaimsFromContext(r.Context())
	if !ok {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeUnauthorized, "authenticated claims are required"))
		return
	}
	if !s.ensureLegacySync(w, r, input.ProjectID, input.Scope) {
		return
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		canonical, _ := json.Marshal(input)
		key = "legacy_" + sha256Hex(string(canonical))[:24]
	}
	if !identifierPattern.MatchString(key) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid Idempotency-Key"))
		return
	}
	requestContext, payload, err := s.prepareIngest(r.Context(), &requestContextInput{TenantID: claims.TenantID}, ingestJobPayload{
		Path: input.Path, Format: input.Format, Content: input.Content, Scope: input.Scope,
		ProjectID: input.ProjectID, SourceType: input.SourceType,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}
	request := &workerv1.SubmitJobRequest{
		Context: requestContext, JobType: workerv1.JobType_JOB_TYPE_INGEST,
		IdempotencyKey: key, Payload: payload, Wait: true, SchemaVersion: SchemaVersion,
	}
	if deadline, ok := r.Context().Deadline(); ok {
		request.Deadline = timestamppb.New(deadline)
	}
	response, err := s.worker.SubmitJob(r.Context(), request)
	if err != nil {
		legacyErr := s.legacySubmitError(r.Context(), requestContext, workerv1.JobType_JOB_TYPE_INGEST, key, response, err)
		apierr.WriteHTTP(w, requestID(r.Context()), legacyErr)
		return
	}
	if response == nil || response.JobId == "" {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty job response"))
		return
	}
	job := response.Job
	if job == nil {
		job = fallbackJob(response.JobId, requestContext, workerv1.JobType_JOB_TYPE_INGEST)
	}
	if err := validateJobIdentity(r.Context(), job, requestContext); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	switch job.Status {
	case workerv1.JobState_JOB_STATE_SUCCEEDED:
		view, err := legacyIngestResult(job, response.IdempotentReplay)
		if err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	case workerv1.JobState_JOB_STATE_FAILED, workerv1.JobState_JOB_STATE_PARTIAL:
		jobErr := jobError(job)
		var known *apierr.Error
		if errors.As(jobErr, &known) && (known.Code == apierr.CodeRequestTimeout || known.Code == apierr.CodeEmbeddingTimeout || known.Code == apierr.CodeLegacySyncTimeout) {
			jobErr = legacyTimeout(job.JobId)
		}
		apierr.WriteHTTP(w, requestID(r.Context()), jobErr)
	case workerv1.JobState_JOB_STATE_CANCELLED:
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeConflict, "ingest job was cancelled"))
	default:
		apierr.WriteHTTP(w, requestID(r.Context()), legacyTimeout(job.JobId))
	}
}

func (s *Server) legacySubmitError(ctx context.Context, requestContext *commonv1.RequestContext, jobType workerv1.JobType, key string, response *workerv1.SubmitJobResponse, err error) error {
	envelope := apierr.FromError(err, transport.RequestIDFromContext(ctx))
	jobID := ""
	if response != nil {
		jobID = response.JobId
		if jobID == "" && response.Job != nil {
			jobID = response.Job.JobId
		}
	}
	if jobID == "" && envelope.Details != nil {
		jobID, _ = envelope.Details["job_id"].(string)
	}
	if envelope.Code == apierr.CodeRequestTimeout || envelope.Code == apierr.CodeEmbeddingTimeout || envelope.Code == apierr.CodeLegacySyncTimeout || errors.Is(err, context.DeadlineExceeded) {
		if jobID == "" && s.worker != nil {
			lookupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			lookupCtx = transport.WithRequestID(lookupCtx, requestContext.RequestId)
			lookupCtx = transport.WithTraceID(lookupCtx, requestContext.TraceId)
			found, lookupErr := s.worker.FindJobByIdempotencyKey(lookupCtx, &workerv1.FindJobByIdempotencyKeyRequest{
				Context: requestContext, JobType: jobType, IdempotencyKey: key, SchemaVersion: SchemaVersion,
			})
			if lookupErr == nil && found != nil && found.Job != nil {
				jobID = found.Job.JobId
			}
		}
		if jobID == "" {
			return apierr.New(apierr.CodeWorkerUnavailable, "legacy sync timed out before a job id was available")
		}
		return legacyTimeout(jobID)
	}
	if envelope.Code == apierr.CodeInternal {
		return apierr.New(apierr.CodeWorkerUnavailable, "worker unavailable")
	}
	return envelope
}

func legacyTimeout(jobID string) error {
	return apierr.New(apierr.CodeLegacySyncTimeout, "legacy synchronous request timed out").
		WithDetail("job_id", jobID).
		WithDetail("adapter", "legacy_sync")
}

func jobError(job *workerv1.JobStatus) error {
	if job != nil && job.LastError != nil {
		converted := &apierr.Error{
			Code: apierr.Code(job.LastError.Code), Message: job.LastError.Message,
			Retryable: job.LastError.Retryable, RequestID: job.LastError.RequestId,
		}
		if job.LastError.Details != nil {
			converted.Details = job.LastError.Details.AsMap()
		}
		if converted.Code == apierr.CodeInternal || converted.Code == "" {
			return apierr.New(apierr.CodeWorkerUnavailable, "worker job failed")
		}
		return converted
	}
	return apierr.New(apierr.CodeWorkerUnavailable, "worker job failed")
}

func legacyIngestResult(job *workerv1.JobStatus, idempotent bool) (legacyIngestResponse, error) {
	response := legacyIngestResponse{
		SchemaVersion: SchemaVersion, EntryIDs: []string{}, Superseded: []string{}, Idempotent: idempotent,
	}
	raw, err := anyJSON(job.GetResult())
	if err != nil {
		return response, apierr.New(apierr.CodeWorkerUnavailable, "worker returned an invalid ingest result")
	}
	if string(raw) != "null" {
		var result struct {
			EntryIDs   []string `json:"entry_ids"`
			ChunkCount int      `json:"chunk_count"`
			EventSeq   int64    `json:"event_seq"`
			Seq        int64    `json:"seq"`
			FactSeq    int64    `json:"fact_seq"`
			Superseded []string `json:"superseded"`
			Idempotent bool     `json:"idempotent"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			return response, apierr.New(apierr.CodeWorkerUnavailable, "worker returned an invalid ingest result")
		}
		response.EntryIDs = append([]string(nil), result.EntryIDs...)
		response.ChunkCount = result.ChunkCount
		response.EventSeq = result.EventSeq
		if response.EventSeq == 0 {
			response.EventSeq = result.Seq
		}
		if response.EventSeq == 0 {
			response.EventSeq = result.FactSeq
		}
		response.Superseded = append([]string(nil), result.Superseded...)
		response.Idempotent = response.Idempotent || result.Idempotent
	}
	if job.FactSeq != nil && response.EventSeq == 0 {
		response.EventSeq = *job.FactSeq
	}
	if response.EntryIDs == nil {
		response.EntryIDs = []string{}
	}
	if response.Superseded == nil {
		response.Superseded = []string{}
	}
	return response, nil
}
