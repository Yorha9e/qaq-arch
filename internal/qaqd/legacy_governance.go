package qaqd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type legacyFeedbackRequest struct {
	SchemaVersion        string              `json:"schema_version"`
	TraceID              string              `json:"trace_id"`
	Type                 string              `json:"type"`
	Content              string              `json:"content"`
	CorrelationID        string              `json:"correlation_id"`
	TargetRefs           []feedbackTargetRef `json:"target_refs"`
	EntityID             string              `json:"entity_id"`
	FactKey              string              `json:"fact_key"`
	FeedbackScope        string              `json:"feedback_scope"`
	ExpectedAction       string              `json:"expected_action"`
	CorrectionContent    string              `json:"correction_content"`
	CorrectionKind       string              `json:"correction_kind"`
	Reason               string              `json:"reason"`
	IdempotencyKey       string              `json:"idempotency_key"`
	ExpectedEntryVersion *int64              `json:"expected_entry_version"`
	ExpectedStateVersion *int64              `json:"expected_state_version"`
}

type legacyRegressionRequest struct {
	SchemaVersion  string              `json:"schema_version"`
	Scope          string              `json:"scope"`
	StateVersion   *int64              `json:"state_version"`
	Baseline       feedbackMetricsView `json:"baseline"`
	Candidate      feedbackMetricsView `json:"candidate"`
	CoreDiffCount  int32               `json:"core_diff_count"`
	Reason         string              `json:"reason"`
	IdempotencyKey string              `json:"idempotency_key"`
}

type legacyRollbackRequest struct {
	SchemaVersion        string `json:"schema_version"`
	Scope                string `json:"scope"`
	ToVersion            int64  `json:"to_version"`
	Reason               string `json:"reason"`
	IdempotencyKey       string `json:"idempotency_key"`
	ExpectedStateVersion *int64 `json:"expected_state_version"`
}

type legacyEntriesRequest struct {
	SchemaVersion  string         `json:"schema_version"`
	Op             string         `json:"op"`
	ID             string         `json:"id"`
	Query          string         `json:"query"`
	ProjectID      string         `json:"project_id"`
	Entry          entryWriteView `json:"entry"`
	IdempotencyKey string         `json:"idempotency_key"`
}

type legacyFeedbackResponse struct {
	SchemaVersion        string   `json:"schema_version"`
	EventID              string   `json:"event_id"`
	Seq                  int64    `json:"seq"`
	StateVersion         int64    `json:"state_version"`
	StateHash            string   `json:"state_hash,omitempty"`
	DerivedFromSeq       int64    `json:"derived_from_seq,omitempty"`
	Idempotent           bool     `json:"idempotent"`
	Applied              bool     `json:"applied"`
	AppliedToRuntime     bool     `json:"applied_to_runtime"`
	ReasonCodes          []string `json:"reason_codes"`
	CacheEpoch           int64    `json:"cache_epoch"`
	InvalidationRequired bool     `json:"invalidation_required"`
	ShadowValidated      bool     `json:"shadow_validated"`
}

type legacyRegressionResponse struct {
	SchemaVersion    string   `json:"schema_version"`
	EventID          string   `json:"event_id"`
	Seq              int64    `json:"seq"`
	Scope            string   `json:"scope"`
	Verdict          string   `json:"verdict"`
	Reasons          []string `json:"reasons"`
	StateVersion     int64    `json:"state_version"`
	StateHash        string   `json:"state_hash,omitempty"`
	ShadowValidated  bool     `json:"shadow_validated"`
	AppliedToRuntime bool     `json:"applied_to_runtime"`
	Idempotent       bool     `json:"idempotent"`
}

type legacyRollbackResponse struct {
	SchemaVersion    string `json:"schema_version"`
	EventID          string `json:"event_id"`
	Seq              int64  `json:"seq"`
	Scope            string `json:"scope"`
	StateVersion     int64  `json:"state_version"`
	StateHash        string `json:"state_hash,omitempty"`
	DerivedFromSeq   int64  `json:"derived_from_seq,omitempty"`
	RollbackTo       int64  `json:"rollback_to"`
	AppliedToRuntime bool   `json:"applied_to_runtime"`
	Idempotent       bool   `json:"idempotent"`
}

type legacyEntriesResponse struct {
	SchemaVersion string            `json:"schema_version"`
	Entry         *legacyEntryView  `json:"entry,omitempty"`
	Entries       []legacyEntryView `json:"entries,omitempty"`
	Version       int64             `json:"version,omitempty"`
}

func (s *Server) handleLegacyFeedback(w http.ResponseWriter, r *http.Request) {
	var input legacyFeedbackRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if !s.ensureLegacySync(w, r, "", input.FeedbackScope) {
		return
	}
	key, err := legacyIdempotencyKey(r, input.IdempotencyKey, input)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	payload := feedbackJobPayload{
		TraceID: input.TraceID, Type: input.Type, Content: input.Content, CorrelationID: input.CorrelationID,
		TargetRefs: input.TargetRefs, EntityID: input.EntityID, FactKey: input.FactKey,
		FeedbackScope: input.FeedbackScope, ExpectedAction: input.ExpectedAction,
		CorrectionContent: input.CorrectionContent, CorrectionKind: input.CorrectionKind, Reason: input.Reason,
		ExpectedEntryVersion: input.ExpectedEntryVersion, ExpectedStateVersion: input.ExpectedStateVersion,
	}
	requestContext, protoPayload, err := s.prepareFeedback(r.Context(), &requestContextInput{}, payload)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	request := &workerv1.SubmitJobRequest{
		Context: requestContext, JobType: workerv1.JobType_JOB_TYPE_FEEDBACK, IdempotencyKey: key,
		Payload: protoPayload, ExpectedEntryVersion: input.ExpectedEntryVersion,
		ExpectedStateVersion: input.ExpectedStateVersion, SchemaVersion: SchemaVersion,
	}
	job, idempotent, err := s.executeLegacySubmit(r.Context(), r, request)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := legacyJobStatusError(job); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	response := legacyFeedbackResponse{SchemaVersion: SchemaVersion, Idempotent: idempotent, ReasonCodes: []string{}}
	if err := decodeLegacyResult(job, &response); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	response.Idempotent = response.Idempotent || idempotent
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleLegacyRegression(w http.ResponseWriter, r *http.Request) {
	var input legacyRegressionRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if !s.ensureLegacySync(w, r, "", input.Scope) {
		return
	}
	key, err := legacyIdempotencyKey(r, input.IdempotencyKey, input)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	payload := regressionJobPayload{Scope: input.Scope, StateVersion: input.StateVersion,
		Baseline: input.Baseline, Candidate: input.Candidate, CoreDiffCount: input.CoreDiffCount, Reason: input.Reason}
	requestContext, protoPayload, err := s.prepareRegression(r.Context(), &requestContextInput{}, payload)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	job, idempotent, err := s.executeLegacySubmit(r.Context(), r, &workerv1.SubmitJobRequest{
		Context: requestContext, JobType: workerv1.JobType_JOB_TYPE_REGRESSION, IdempotencyKey: key,
		Payload: protoPayload, ExpectedStateVersion: input.StateVersion, SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := legacyJobStatusError(job); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	response := legacyRegressionResponse{SchemaVersion: SchemaVersion, Idempotent: idempotent, Reasons: []string{}}
	if err := decodeLegacyResult(job, &response); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	response.Idempotent = response.Idempotent || idempotent
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleLegacyRollback(w http.ResponseWriter, r *http.Request) {
	var input legacyRollbackRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if !s.ensureLegacySync(w, r, "", input.Scope) {
		return
	}
	key, err := legacyIdempotencyKey(r, input.IdempotencyKey, input)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	payload := rollbackJobPayload{Scope: input.Scope, ToVersion: input.ToVersion, Reason: input.Reason,
		ExpectedStateVersion: input.ExpectedStateVersion}
	requestContext, protoPayload, err := s.prepareRollback(r.Context(), &requestContextInput{}, payload)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	job, idempotent, err := s.executeLegacySubmit(r.Context(), r, &workerv1.SubmitJobRequest{
		Context: requestContext, JobType: workerv1.JobType_JOB_TYPE_ROLLBACK, IdempotencyKey: key,
		Payload: protoPayload, ExpectedStateVersion: input.ExpectedStateVersion, SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := legacyJobStatusError(job); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	response := legacyRollbackResponse{SchemaVersion: SchemaVersion, Idempotent: idempotent}
	if err := decodeLegacyResult(job, &response); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	response.Idempotent = response.Idempotent || idempotent
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleLegacyEntries(w http.ResponseWriter, r *http.Request) {
	var input legacyEntriesRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	projectID := input.ProjectID
	if projectID == "" {
		projectID = input.Entry.ProjectID
	}
	if !s.ensureLegacySync(w, r, projectID, input.Entry.Scope) {
		return
	}
	if input.Op == "get" {
		response, err := s.legacyEntriesGet(r.Context(), r, input)
		if err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), err)
			return
		}
		writeJSON(w, http.StatusOK, response)
		return
	}
	if input.Op == "search" {
		response, err := s.legacyEntriesSearch(r.Context(), r, input)
		if err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), err)
			return
		}
		writeJSON(w, http.StatusOK, response)
		return
	}
	if input.Op != "upsert" && input.Op != "edit" {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "unsupported entries op"))
		return
	}
	key, err := legacyIdempotencyKey(r, input.IdempotencyKey, input)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	inputContext := &requestContextInput{ProjectID: input.ProjectID}
	var requestContext *commonv1.RequestContext
	var protoPayload *workerv1.JobPayload
	var jobType workerv1.JobType
	if input.Op == "upsert" {
		requestContext, protoPayload, err = s.prepareEntryUpsert(r.Context(), inputContext, entryUpsertJobPayload{Entry: input.Entry})
		jobType = workerv1.JobType_JOB_TYPE_ENTRY_UPSERT
	} else {
		requestContext, protoPayload, err = s.prepareEntryEdit(r.Context(), inputContext, entryEditJobPayload{EntryID: input.ID, Entry: input.Entry})
		jobType = workerv1.JobType_JOB_TYPE_ENTRY_EDIT
	}
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	job, _, err := s.executeLegacySubmit(r.Context(), r, &workerv1.SubmitJobRequest{
		Context: requestContext, JobType: jobType, IdempotencyKey: key, Payload: protoPayload, SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := legacyJobStatusError(job); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	var result struct {
		EntryIDs []string `json:"entry_ids"`
	}
	if err := decodeLegacyResult(job, &result); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if len(result.EntryIDs) != 1 {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned an invalid entry result"))
		return
	}
	entry := legacyEntryView{ID: result.EntryIDs[0], Path: input.Entry.Path, Section: input.Entry.Section,
		BlockIdx: int(input.Entry.BlockIdx), Text: input.Entry.Text, Scope: input.Entry.Scope, ProjectID: input.Entry.ProjectID,
		Status: input.Entry.Status, SourceType: input.Entry.SourceType, Version: input.Entry.Version,
		SourceRef: input.Entry.SourceRef}
	if input.Entry.SupersedesID != "" {
		entry.SupersedesID = &input.Entry.SupersedesID
	}
	if entry.SourceRef == "" {
		entry.SourceRef = entry.Path + "#" + entry.Section + "~" + strconv.Itoa(int(entry.BlockIdx))
	}
	writeJSON(w, http.StatusOK, legacyEntriesResponse{SchemaVersion: SchemaVersion, Entry: &entry, Version: entry.Version})
}

func (s *Server) legacyEntriesGet(ctx context.Context, r *http.Request, input legacyEntriesRequest) (legacyEntriesResponse, error) {
	if !identifierPattern.MatchString(input.ID) {
		return legacyEntriesResponse{}, apierr.New(apierr.CodeBadRequest, "id is required for entries get")
	}
	if s.facts == nil {
		return legacyEntriesResponse{}, apierr.New(apierr.CodeFactStoreUnavailable, "fact store is not configured")
	}
	requestContext, _, err := s.buildContext(ctx, &requestContextInput{ProjectID: input.ProjectID}, "", "")
	if err != nil {
		return legacyEntriesResponse{}, err
	}
	var entry legacyEntryView
	var supersedesID string
	err = s.facts.RO().QueryRowxContext(ctx, `SELECT id, path, section, block_idx, text, scope,
		project_id, status, source_type, version, supersedes_id, source_ref FROM entries WHERE tenant_id=? AND id=?`,
		requestContext.TenantId, input.ID).
		Scan(&entry.ID, &entry.Path, &entry.Section, &entry.BlockIdx, &entry.Text, &entry.Scope,
			&entry.ProjectID, &entry.Status, &entry.SourceType, &entry.Version, &supersedesID, &entry.SourceRef)
	if supersedesID != "" {
		entry.SupersedesID = &supersedesID
	}
	if store.IsNoRows(err) {
		return legacyEntriesResponse{}, apierr.New(apierr.CodeNotFound, "entry not found")
	}
	if err != nil {
		return legacyEntriesResponse{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	claims, _ := transport.ClaimsFromContext(ctx)
	if !claims.CanSee(entry.Scope, entry.ProjectID) {
		return legacyEntriesResponse{}, apierr.New(apierr.CodeNotFound, "entry not found")
	}
	return legacyEntriesResponse{SchemaVersion: SchemaVersion, Entry: &entry, Version: entry.Version}, nil
}

func (s *Server) legacyEntriesSearch(ctx context.Context, r *http.Request, input legacyEntriesRequest) (legacyEntriesResponse, error) {
	if strings.TrimSpace(input.Query) == "" {
		return legacyEntriesResponse{}, apierr.New(apierr.CodeBadRequest, "query is required for entries search")
	}
	claims, _ := transport.ClaimsFromContext(ctx)
	k := 20
	result, err := s.search(ctx, searchRequest{
		SchemaVersion: SchemaVersion,
		Context:       &requestContextInput{TenantID: claims.TenantID, ProjectID: input.ProjectID},
		QueryText:     input.Query,
		K:             &k,
	})
	if err != nil {
		return legacyEntriesResponse{}, err
	}
	entries := make([]legacyEntryView, 0, len(result.Proto.Representatives))
	for _, representative := range result.Proto.Representatives {
		entry := entryFromRepresentative(representative)
		entries = append(entries, legacyEntryView{
			ID: entry.ID, Path: entry.Path, Section: entry.Section, BlockIdx: entry.BlockIdx,
			Text: entry.Text, Scope: entry.Scope, ProjectID: entry.ProjectID, Status: entry.Status,
			SourceType: entry.SourceType, Version: entry.Version, SupersedesID: entry.SupersedesID,
			SourceRef: entry.SourceRef,
		})
	}
	return legacyEntriesResponse{SchemaVersion: SchemaVersion, Entries: entries}, nil
}

func (s *Server) executeLegacySubmit(ctx context.Context, r *http.Request, request *workerv1.SubmitJobRequest) (*workerv1.JobStatus, bool, error) {
	if s.worker == nil {
		return nil, false, apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured")
	}
	request.Wait = true
	if deadline, ok := r.Context().Deadline(); ok {
		request.Deadline = timestamppb.New(deadline)
	}
	response, err := s.worker.SubmitJob(r.Context(), request)
	if err != nil {
		return nil, false, s.legacySubmitError(r.Context(), request.Context, request.JobType, request.IdempotencyKey, response, err)
	}
	if response == nil || response.JobId == "" || response.Job == nil {
		return nil, false, apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty job response")
	}
	if err := validateJobIdentity(r.Context(), response.Job, request.Context); err != nil {
		return nil, false, err
	}
	return response.Job, response.IdempotentReplay, nil
}

func legacyJobStatusError(job *workerv1.JobStatus) error {
	if job == nil {
		return apierr.New(apierr.CodeWorkerUnavailable, "worker returned no job")
	}
	switch job.Status {
	case workerv1.JobState_JOB_STATE_SUCCEEDED:
		return nil
	case workerv1.JobState_JOB_STATE_FAILED, workerv1.JobState_JOB_STATE_PARTIAL:
		jobErr := jobError(job)
		var known *apierr.Error
		if errors.As(jobErr, &known) && (known.Code == apierr.CodeRequestTimeout || known.Code == apierr.CodeEmbeddingTimeout || known.Code == apierr.CodeLegacySyncTimeout) {
			return legacyTimeout(job.JobId)
		}
		return jobErr
	case workerv1.JobState_JOB_STATE_CANCELLED:
		return apierr.New(apierr.CodeConflict, "job was cancelled")
	default:
		return apierr.New(apierr.CodeWorkerUnavailable, "worker returned a non-terminal job")
	}
}

func decodeLegacyResult(job *workerv1.JobStatus, target any) error {
	raw, err := anyJSON(job.GetResult())
	if err != nil {
		return apierr.New(apierr.CodeWorkerUnavailable, "worker returned an invalid job result")
	}
	if string(raw) == "null" {
		return apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty job result")
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return apierr.New(apierr.CodeWorkerUnavailable, "worker returned an invalid job result")
	}
	return nil
}

func legacyIdempotencyKey(r *http.Request, explicit string, canonical any) (string, error) {
	header := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	explicit = strings.TrimSpace(explicit)
	if header != "" && explicit != "" && header != explicit {
		return "", apierr.New(apierr.CodeBadRequest, "Idempotency-Key header does not match body idempotency_key")
	}
	key := header
	if key == "" {
		key = explicit
	}
	if key == "" {
		encoded, _ := json.Marshal(canonical)
		key = "legacy_" + sha256Hex(string(encoded))[:24]
	}
	if !identifierPattern.MatchString(key) {
		return "", apierr.New(apierr.CodeBadRequest, "invalid idempotency_key")
	}
	return key, nil
}
