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
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type createJobRequest struct {
	SchemaVersion        string               `json:"schema_version"`
	Context              *requestContextInput `json:"context"`
	JobType              string               `json:"job_type"`
	IdempotencyKey       string               `json:"idempotency_key"`
	Payload              json.RawMessage      `json:"payload"`
	Wait                 bool                 `json:"wait"`
	Deadline             *string              `json:"deadline"`
	ExpectedStateVersion *int64               `json:"expected_state_version"`
	ExpectedEntryVersion *int64               `json:"expected_entry_version"`
	ExpectedSeq          *int64               `json:"expected_seq"`
}

type ingestJobPayload struct {
	Path       string `json:"path"`
	Format     string `json:"format"`
	Content    string `json:"content"`
	Scope      string `json:"scope"`
	ProjectID  string `json:"project_id"`
	SourceType string `json:"source_type"`
}

type feedbackTargetRef struct {
	Ref          string `json:"ref"`
	EntryID      string `json:"entry_id"`
	ContentHash  string `json:"content_hash"`
	EntryVersion int64  `json:"entry_version"`
	Scope        string `json:"scope"`
	ProjectID    string `json:"project_id"`
	Doc          string `json:"doc"`
}

type feedbackJobPayload struct {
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
	ExpectedEntryVersion *int64              `json:"expected_entry_version"`
	ExpectedStateVersion *int64              `json:"expected_state_version"`
}

type jobStatusView struct {
	SchemaVersion string           `json:"schema_version"`
	JobID         string           `json:"job_id"`
	Context       json.RawMessage  `json:"context"`
	JobType       string           `json:"job_type"`
	Status        string           `json:"status"`
	Stage         string           `json:"stage"`
	Attempts      int32            `json:"attempts"`
	LastError     *errorDetailView `json:"last_error"`
	Result        json.RawMessage  `json:"result"`
	ResultRef     *string          `json:"result_ref"`
	FactSeq       *int64           `json:"fact_seq"`
	IndexVersion  *string          `json:"index_version"`
	StateVersion  *int64           `json:"state_version"`
	CreatedAt     string           `json:"created_at"`
	UpdatedAt     string           `json:"updated_at"`
	FinishedAt    *string          `json:"finished_at"`
}

type errorDetailView struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
	RequestID string         `json:"request_id"`
	Details   map[string]any `json:"details"`
}

func (s *Server) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	var input createJobRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if input.Context == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "context is required"))
		return
	}
	switch input.JobType {
	case "ingest", "feedback", "regression", "rollback", "entry_upsert", "entry_edit":
	default:
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "unsupported job_type"))
		return
	}
	if !identifierPattern.MatchString(input.IdempotencyKey) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid idempotency_key"))
		return
	}
	if input.Wait {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "wait=true is reserved for legacy synchronous adapters"))
		return
	}
	deadline, err := parseDeadline(input.Deadline)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateJobPreconditions(input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}

	var requestContext *commonv1.RequestContext
	var payload *workerv1.JobPayload
	var jobType workerv1.JobType
	switch input.JobType {
	case "ingest":
		var ingest ingestJobPayload
		if err := decodeStrictJSON(input.Payload, &ingest); err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), err)
			return
		}
		requestContext, payload, err = s.prepareIngest(r.Context(), input.Context, ingest)
		jobType = workerv1.JobType_JOB_TYPE_INGEST
	case "feedback":
		var feedback feedbackJobPayload
		if err := decodeStrictJSON(input.Payload, &feedback); err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), err)
			return
		}
		requestContext, payload, err = s.prepareFeedback(r.Context(), input.Context, feedback)
		jobType = workerv1.JobType_JOB_TYPE_FEEDBACK
		if err == nil {
			if input.ExpectedEntryVersion == nil {
				input.ExpectedEntryVersion = feedback.ExpectedEntryVersion
			}
			if input.ExpectedStateVersion == nil {
				input.ExpectedStateVersion = feedback.ExpectedStateVersion
			}
		}
	case "regression":
		var regression regressionJobPayload
		if err := decodeStrictJSON(input.Payload, &regression); err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), err)
			return
		}
		requestContext, payload, err = s.prepareRegression(r.Context(), input.Context, regression)
		jobType = workerv1.JobType_JOB_TYPE_REGRESSION
		if err == nil && input.ExpectedStateVersion == nil {
			input.ExpectedStateVersion = regression.StateVersion
		}
	case "rollback":
		var rollback rollbackJobPayload
		if err := decodeStrictJSON(input.Payload, &rollback); err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), err)
			return
		}
		requestContext, payload, err = s.prepareRollback(r.Context(), input.Context, rollback)
		jobType = workerv1.JobType_JOB_TYPE_ROLLBACK
		if err == nil && input.ExpectedStateVersion == nil {
			input.ExpectedStateVersion = rollback.ExpectedStateVersion
		}
	case "entry_upsert":
		var entry entryUpsertJobPayload
		if err := decodeStrictJSON(input.Payload, &entry); err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), err)
			return
		}
		requestContext, payload, err = s.prepareEntryUpsert(r.Context(), input.Context, entry)
		jobType = workerv1.JobType_JOB_TYPE_ENTRY_UPSERT
	case "entry_edit":
		var entry entryEditJobPayload
		if err := decodeStrictJSON(input.Payload, &entry); err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), err)
			return
		}
		requestContext, payload, err = s.prepareEntryEdit(r.Context(), input.Context, entry)
		jobType = workerv1.JobType_JOB_TYPE_ENTRY_EDIT
	}
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateJobPreconditions(input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}
	request := &workerv1.SubmitJobRequest{
		Context:              requestContext,
		JobType:              jobType,
		IdempotencyKey:       input.IdempotencyKey,
		Payload:              payload,
		Wait:                 false,
		ExpectedStateVersion: input.ExpectedStateVersion,
		ExpectedEntryVersion: input.ExpectedEntryVersion,
		ExpectedSeq:          input.ExpectedSeq,
		SchemaVersion:        SchemaVersion,
	}
	if deadline != nil {
		request.Deadline = timestamppb.New(*deadline)
	}
	response, err := s.worker.SubmitJob(r.Context(), request)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapWorkerError(err))
		return
	}
	if response == nil || response.JobId == "" {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty job response"))
		return
	}
	job := response.Job
	if job == nil {
		job = fallbackJob(response.JobId, requestContext, jobType)
	}
	if err := validateJobIdentity(r.Context(), job, requestContext); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	setTraceJob(r.Context(), job)
	view, err := makeJobStatusView(job, requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	writeJSON(w, http.StatusAccepted, view)
}

func (s *Server) prepareIngest(ctx context.Context, input *requestContextInput, payload ingestJobPayload) (*commonv1.RequestContext, *workerv1.JobPayload, error) {
	if strings.TrimSpace(payload.Path) == "" {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "payload.path is required")
	}
	if payload.Format != "md" && payload.Format != "text" && payload.Format != "structured" {
		return nil, nil, apierr.New(apierr.CodeUnsupportedFormat, "unsupported ingest format")
	}
	if payload.SourceType != "formal" && payload.SourceType != "project_doc" && payload.SourceType != "meeting" && payload.SourceType != "chat" {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "invalid source_type")
	}
	if !scopePattern.MatchString(payload.Scope) {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "invalid scope")
	}
	defaultProject := payload.ProjectID
	if defaultProject == "" && strings.HasPrefix(payload.Scope, "project:") {
		defaultProject = strings.TrimPrefix(payload.Scope, "project:")
	}
	requestContext, _, err := s.buildContext(ctx, input, defaultProject, "")
	if err != nil {
		return nil, nil, err
	}
	if payload.ProjectID != "" && requestContext.ProjectId != "" && payload.ProjectID != requestContext.ProjectId {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "payload.project_id conflicts with context")
	}
	if strings.HasPrefix(payload.Scope, "project:") && requestContext.ProjectId != strings.TrimPrefix(payload.Scope, "project:") {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "payload.scope conflicts with context project_id")
	}
	if payload.ProjectID == "" {
		payload.ProjectID = requestContext.ProjectId
	}
	claims, _ := transport.ClaimsFromContext(ctx)
	if !claims.CanWriteScope(payload.Scope, payload.ProjectID) {
		return nil, nil, apierr.New(apierr.CodeForbidden, "ingest scope access denied")
	}
	return requestContext, &workerv1.JobPayload{
		SchemaVersion: "ingest-v1",
		TypedPayload: &workerv1.JobPayload_Ingest{Ingest: &workerv1.IngestPayload{
			Path: payload.Path, Format: payload.Format, Content: payload.Content,
			Scope: payload.Scope, ProjectId: payload.ProjectID, SourceType: payload.SourceType,
		}},
	}, nil
}

func (s *Server) prepareFeedback(ctx context.Context, input *requestContextInput, payload feedbackJobPayload) (*commonv1.RequestContext, *workerv1.JobPayload, error) {
	if !identifierPattern.MatchString(payload.TraceID) {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "payload.trace_id is required")
	}
	switch payload.Type {
	case "up", "down", "correction", "gap", "confirm":
	default:
		return nil, nil, apierr.New(apierr.CodeBadRequest, "invalid feedback type")
	}
	if strings.TrimSpace(payload.Content) == "" {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "payload.content is required")
	}
	legacyCandidate := payload.FeedbackScope == "" && (input == nil || (input.ProjectID == "" && input.OrgID == ""))
	if !legacyCandidate {
		if payload.ExpectedAction != "" && payload.ExpectedAction != "A0" && payload.ExpectedAction != "A1" && payload.ExpectedAction != "A2" && payload.ExpectedAction != "A3" && payload.ExpectedAction != "A4" {
			return nil, nil, apierr.New(apierr.CodeBadRequest, "invalid expected_action")
		}
		if payload.Type == "correction" {
			if strings.TrimSpace(payload.CorrectionContent) == "" || (payload.CorrectionKind != "supersede" && payload.CorrectionKind != "conflict") {
				return nil, nil, apierr.New(apierr.CodeBadRequest, "correction_content and correction_kind are required")
			}
		}
		if payload.Type != "gap" && len(payload.TargetRefs) == 0 {
			return nil, nil, apierr.New(apierr.CodeBadRequest, "target_refs are required for this feedback type")
		}
	}
	if payload.CorrelationID != "" && !identifierPattern.MatchString(payload.CorrelationID) {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "invalid correlation_id")
	}
	if payload.FeedbackScope != "" && !scopePattern.MatchString(payload.FeedbackScope) {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "invalid feedback_scope")
	}
	defaultProject, defaultOrg := "", ""
	if strings.HasPrefix(payload.FeedbackScope, "project:") {
		defaultProject = strings.TrimPrefix(payload.FeedbackScope, "project:")
	}
	if strings.HasPrefix(payload.FeedbackScope, "org:") {
		defaultOrg = strings.TrimPrefix(payload.FeedbackScope, "org:")
	}
	requestContext, snapshot, err := s.buildContext(ctx, input, defaultProject, defaultOrg)
	if err != nil {
		return nil, nil, err
	}
	if strings.HasPrefix(payload.FeedbackScope, "project:") && requestContext.ProjectId != strings.TrimPrefix(payload.FeedbackScope, "project:") {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "feedback_scope conflicts with context project_id")
	}
	if strings.HasPrefix(payload.FeedbackScope, "org:") && requestContext.OrgId != strings.TrimPrefix(payload.FeedbackScope, "org:") {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "feedback_scope conflicts with context org_id")
	}
	if !snapshot.FeedbackEnabled {
		return nil, nil, apierr.New(apierr.CodeForbidden, "feedback is disabled by policy")
	}
	if len(payload.TargetRefs) > snapshot.FeedbackMaxTargetRefs {
		return nil, nil, apierr.New(apierr.CodeBadRequest, "too many feedback target refs")
	}
	claims, _ := transport.ClaimsFromContext(ctx)
	if payload.FeedbackScope == "" {
		switch {
		case requestContext.ProjectId != "":
			payload.FeedbackScope = "project:" + requestContext.ProjectId
		case requestContext.OrgId != "":
			payload.FeedbackScope = "org:" + requestContext.OrgId
		}
	}
	if payload.FeedbackScope != "" {
		if !claims.CanWriteScope(payload.FeedbackScope, requestContext.ProjectId) {
			return nil, nil, apierr.New(apierr.CodeForbidden, "feedback scope access denied")
		}
	} else if !claims.CanWriteAnyScope() {
		return nil, nil, apierr.New(apierr.CodeForbidden, "feedback write access denied")
	}
	targetRefs := make([]*workerv1.FeedbackTargetRef, 0, len(payload.TargetRefs))
	for _, target := range payload.TargetRefs {
		if strings.TrimSpace(target.Ref) == "" {
			return nil, nil, apierr.New(apierr.CodeBadRequest, "feedback target ref is required")
		}
		if target.EntryID != "" && !identifierPattern.MatchString(target.EntryID) {
			return nil, nil, apierr.New(apierr.CodeBadRequest, "invalid feedback target entry_id")
		}
		if target.ContentHash != "" && !sha256Pattern.MatchString(target.ContentHash) {
			return nil, nil, apierr.New(apierr.CodeBadRequest, "invalid feedback target content_hash")
		}
		if target.EntryVersion < 0 || (target.EntryVersion == 0 && target.EntryID != "") {
			return nil, nil, apierr.New(apierr.CodeBadRequest, "invalid feedback target entry_version")
		}
		if target.Scope != "" {
			if !scopePattern.MatchString(target.Scope) || !claims.CanWriteScope(target.Scope, target.ProjectID) {
				return nil, nil, apierr.New(apierr.CodeForbidden, "feedback target scope access denied")
			}
			if strings.HasPrefix(target.Scope, "project:") && target.ProjectID != "" && target.ProjectID != strings.TrimPrefix(target.Scope, "project:") {
				return nil, nil, apierr.New(apierr.CodeBadRequest, "feedback target scope and project_id disagree")
			}
		}
		if target.ProjectID != "" && !claims.CanSee("project:"+target.ProjectID, target.ProjectID) {
			return nil, nil, apierr.New(apierr.CodeForbidden, "feedback target project access denied")
		}
		targetRefs = append(targetRefs, &workerv1.FeedbackTargetRef{
			Ref: target.Ref, EntryId: target.EntryID, ContentHash: target.ContentHash,
			EntryVersion: target.EntryVersion, Scope: target.Scope, ProjectId: target.ProjectID, Doc: target.Doc,
		})
	}
	return requestContext, &workerv1.JobPayload{
		SchemaVersion: "feedback-v1",
		TypedPayload: &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{
			TraceId: payload.TraceID, Type: payload.Type, Content: payload.Content,
			CorrelationId: payload.CorrelationID, TargetRefs: targetRefs,
			EntityId: payload.EntityID, FactKey: payload.FactKey, FeedbackScope: payload.FeedbackScope,
			ExpectedAction: payload.ExpectedAction, CorrectionContent: payload.CorrectionContent,
			CorrectionKind: payload.CorrectionKind, Reason: payload.Reason,
		}},
	}, nil
}

func validateJobPreconditions(input createJobRequest) error {
	if input.ExpectedStateVersion != nil && *input.ExpectedStateVersion < 0 {
		return apierr.New(apierr.CodeBadRequest, "expected_state_version must be non-negative")
	}
	if input.ExpectedEntryVersion != nil && *input.ExpectedEntryVersion < 1 {
		return apierr.New(apierr.CodeBadRequest, "expected_entry_version must be positive")
	}
	if input.ExpectedSeq != nil && *input.ExpectedSeq < 0 {
		return apierr.New(apierr.CodeBadRequest, "expected_seq must be non-negative")
	}
	return nil
}

func (s *Server) handleLookupJob(w http.ResponseWriter, r *http.Request) {
	jobType, err := parseJobType(r.URL.Query().Get("job_type"))
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	key := r.URL.Query().Get("idempotency_key")
	if !identifierPattern.MatchString(key) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid idempotency_key"))
		return
	}
	requestContext, _, err := s.buildContext(r.Context(), nil, "", "")
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}
	response, err := s.worker.FindJobByIdempotencyKey(r.Context(), &workerv1.FindJobByIdempotencyKeyRequest{
		Context: requestContext, JobType: jobType, IdempotencyKey: key, SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapWorkerError(err))
		return
	}
	if response == nil || response.Job == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty lookup response"))
		return
	}
	if err := validateJobIdentity(r.Context(), response.Job, requestContext); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	setTraceJob(r.Context(), response.Job)
	view, err := makeJobStatusView(response.Job, requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("job_id")
	if !identifierPattern.MatchString(jobID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid job_id"))
		return
	}
	requestContext, _, err := s.buildContext(r.Context(), nil, "", "")
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}
	response, err := s.worker.GetJob(r.Context(), &workerv1.GetJobRequest{Context: requestContext, JobId: jobID, SchemaVersion: SchemaVersion})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapWorkerError(err))
		return
	}
	if response == nil || response.Job == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty job response"))
		return
	}
	if err := validateJobIdentity(r.Context(), response.Job, requestContext); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	setTraceJob(r.Context(), response.Job)
	view, err := makeJobStatusView(response.Job, requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

type cancelJobRequest struct {
	SchemaVersion string               `json:"schema_version"`
	Context       *requestContextInput `json:"context"`
	JobID         string               `json:"job_id"`
	Reason        string               `json:"reason"`
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("job_id")
	if !identifierPattern.MatchString(jobID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid job_id"))
		return
	}
	var input cancelJobRequest
	if err := decodeOptionalJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if input.JobID != "" && input.JobID != jobID {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "body job_id does not match path"))
		return
	}
	requestContext, _, err := s.buildContext(r.Context(), input.Context, "", "")
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}
	response, err := s.worker.CancelJob(r.Context(), &workerv1.CancelJobRequest{
		Context: requestContext, JobId: jobID, Reason: input.Reason, SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapWorkerError(err))
		return
	}
	if response == nil || response.Job == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty cancel response"))
		return
	}
	if err := validateJobIdentity(r.Context(), response.Job, requestContext); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	setTraceJob(r.Context(), response.Job)
	view, err := makeJobStatusView(response.Job, requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func parseJobType(value string) (workerv1.JobType, error) {
	switch value {
	case "ingest":
		return workerv1.JobType_JOB_TYPE_INGEST, nil
	case "feedback":
		return workerv1.JobType_JOB_TYPE_FEEDBACK, nil
	case "regression":
		return workerv1.JobType_JOB_TYPE_REGRESSION, nil
	case "rollback":
		return workerv1.JobType_JOB_TYPE_ROLLBACK, nil
	case "entry_upsert":
		return workerv1.JobType_JOB_TYPE_ENTRY_UPSERT, nil
	case "entry_edit":
		return workerv1.JobType_JOB_TYPE_ENTRY_EDIT, nil
	case "upload_commit":
		return workerv1.JobType_JOB_TYPE_UPLOAD_COMMIT, nil
	default:
		return workerv1.JobType_JOB_TYPE_UNSPECIFIED, apierr.New(apierr.CodeBadRequest, "invalid job_type")
	}
}

func validateJobIdentity(ctx context.Context, job *workerv1.JobStatus, fallback *commonv1.RequestContext) error {
	if job == nil {
		return apierr.New(apierr.CodeWorkerUnavailable, "worker returned no job")
	}
	claims, _ := transport.ClaimsFromContext(ctx)
	if job.Context != nil {
		if job.Context.TenantId != claims.TenantID {
			return apierr.New(apierr.CodeForbidden, "job tenant mismatch")
		}
		if job.Context.ActorOrServiceIdentity != claims.Subject && !claims.AllAccess && !claims.HasScope("admin:read") {
			return apierr.New(apierr.CodeForbidden, "job belongs to another actor")
		}
	}
	if fallback != nil && job.Context != nil && job.Context.ProjectId != "" && fallback.ProjectId != "" && job.Context.ProjectId != fallback.ProjectId {
		return apierr.New(apierr.CodeForbidden, "job project mismatch")
	}
	return nil
}

func fallbackJob(jobID string, requestContext *commonv1.RequestContext, jobType workerv1.JobType) *workerv1.JobStatus {
	now := timestamppb.Now()
	return &workerv1.JobStatus{
		JobId: jobID, Context: requestContext, JobType: jobType,
		Status: workerv1.JobState_JOB_STATE_CREATED, Stage: "created",
		CreatedAt: now, UpdatedAt: now, SchemaVersion: SchemaVersion,
	}
}

func makeJobStatusView(job *workerv1.JobStatus, fallback *commonv1.RequestContext) (*jobStatusView, error) {
	if job == nil {
		return nil, apierr.New(apierr.CodeWorkerUnavailable, "worker returned no job")
	}
	context := job.Context
	if context == nil {
		context = fallback
	}
	contextJSON, err := marshalProto(context)
	if err != nil {
		return nil, err
	}
	result, err := anyJSON(job.GetResult())
	if err != nil {
		return nil, apierr.New(apierr.CodeWorkerUnavailable, "worker returned an invalid job result")
	}
	view := &jobStatusView{
		SchemaVersion: SchemaVersion,
		JobID:         job.JobId,
		Context:       contextJSON,
		JobType:       enumName(job.JobType, "JOB_TYPE_"),
		Status:        enumName(job.Status, "JOB_STATE_"),
		Stage:         job.Stage,
		Attempts:      job.Attempts,
		Result:        result,
		FactSeq:       job.FactSeq,
		IndexVersion:  job.IndexVersion,
		StateVersion:  job.StateVersion,
		CreatedAt:     timestampString(job.CreatedAt),
		UpdatedAt:     timestampString(job.UpdatedAt),
	}
	if job.LastError != nil {
		details := make(map[string]any)
		if job.LastError.Details != nil {
			details = job.LastError.Details.AsMap()
		}
		view.LastError = &errorDetailView{
			Code: job.LastError.Code, Message: job.LastError.Message,
			Retryable: job.LastError.Retryable, RequestID: job.LastError.RequestId, Details: details,
		}
	}
	if _, ok := job.Outcome.(*workerv1.JobStatus_ResultRef); ok {
		value := job.GetResultRef()
		view.ResultRef = &value
	}
	if job.FinishedAt != nil {
		value := timestampString(job.FinishedAt)
		view.FinishedAt = &value
	}
	return view, nil
}

func anyJSON(value *anypb.Any) (json.RawMessage, error) {
	if value == nil {
		return json.RawMessage("null"), nil
	}
	message, err := value.UnmarshalNew()
	if err != nil {
		return nil, err
	}
	switch typed := message.(type) {
	case *structpb.Struct:
		encoded, err := json.Marshal(typed.AsMap())
		return json.RawMessage(encoded), err
	case *structpb.Value:
		encoded, err := json.Marshal(typed.AsInterface())
		return json.RawMessage(encoded), err
	default:
		encoded, err := (protojson.MarshalOptions{EmitUnpopulated: true, UseProtoNames: true}).Marshal(message)
		return json.RawMessage(encoded), err
	}
}

func timestampString(value *timestamppb.Timestamp) string {
	if value == nil {
		return "0001-01-01T00:00:00Z"
	}
	return value.AsTime().UTC().Format(time.RFC3339Nano)
}

func mapWorkerError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return apierr.New(apierr.CodeRequestTimeout, "worker request timed out")
	}
	var known *apierr.Error
	if errors.As(err, &known) {
		if known.Code == apierr.CodeInternal {
			return apierr.New(apierr.CodeWorkerUnavailable, "worker unavailable")
		}
		return known
	}
	return apierr.New(apierr.CodeWorkerUnavailable, "worker unavailable")
}
