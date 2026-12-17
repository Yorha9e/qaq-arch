// Package worker implements the qaq-worker command service and job runner.
package worker

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"strings"
	"time"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/ingest"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"github.com/Yorha9e/qaq-arch/internal/upload"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	serviceSchemaVersion  = "1"
	workerServiceIdentity = "qaq-worker"
	defaultWaitTimeout    = 30 * time.Second
	defaultPollInterval   = 50 * time.Millisecond
)

// Service implements workerv1.WorkerCommandServer and owns job execution.
type Service struct {
	workerv1.UnimplementedWorkerCommandServer

	db             *store.DB
	jobStore       store.JobStore
	ingest         *ingest.Service
	indexClient    indexv1.IndexServiceClient
	uploadStore    *store.UploadStore
	uploadRoot     string
	uploadTTL      time.Duration
	snapshotRoot   string
	embeddingModel string
	dimension      int
	pollInterval   time.Duration
	waitTimeout    time.Duration
	leaseDuration  time.Duration
	maxAttempts    int
	retryBase      time.Duration
	retryMax       time.Duration
	logger         *slog.Logger
	telemetryState
}

var _ workerv1.WorkerCommandServer = (*Service)(nil)

// NewService constructs a worker service. A nil indexClient is allowed for
// feedback-only tests; ingest publication fails closed when it is absent.
func NewService(
	db *store.DB,
	jobStore store.JobStore,
	ingestService *ingest.Service,
	indexClient indexv1.IndexServiceClient,
	snapshotRoot string,
	embeddingModel string,
	dimension int,
) (*Service, error) {
	if db == nil {
		return nil, errors.New("worker: database is required")
	}
	if jobStore == nil {
		jobStore = store.NewJobStore(db)
	}
	if strings.TrimSpace(snapshotRoot) == "" {
		return nil, errors.New("worker: snapshot root is required")
	}
	if strings.TrimSpace(embeddingModel) == "" {
		return nil, errors.New("worker: embedding model is required")
	}
	if dimension <= 0 || dimension > math.MaxInt32 {
		return nil, errors.New("worker: embedding dimension must be a positive int32")
	}
	absRoot, err := filepath.Abs(snapshotRoot)
	if err != nil {
		return nil, fmt.Errorf("worker: resolve snapshot root: %w", err)
	}
	pollInterval := defaultPollInterval
	if pollInterval <= 0 {
		pollInterval = time.Millisecond
	}
	return &Service{
		db:             db,
		jobStore:       jobStore,
		ingest:         ingestService,
		indexClient:    indexClient,
		uploadStore:    store.NewUploadStore(db),
		snapshotRoot:   absRoot,
		embeddingModel: embeddingModel,
		dimension:      dimension,
		pollInterval:   pollInterval,
		waitTimeout:    defaultWaitTimeout,
		leaseDuration:  store.ClaimLeaseDuration,
		maxAttempts:    5,
		retryBase:      100 * time.Millisecond,
		retryMax:       5 * time.Second,
		logger:         slog.Default(),
	}, nil
}

// ConfigureRuntime applies worker lease and retry policy.
func (s *Service) ConfigureRuntime(maxAttempts int, lease, retryBase, retryMax time.Duration) error {
	if s == nil {
		return errors.New("worker: service is required")
	}
	if maxAttempts <= 0 || lease <= 0 || retryBase <= 0 || retryMax <= 0 {
		return errors.New("worker: max attempts, lease, and retry delays must be positive")
	}
	if retryMax < retryBase {
		return errors.New("worker: retry max must be at least retry base")
	}
	s.maxAttempts = maxAttempts
	s.leaseDuration = lease
	s.retryBase = retryBase
	s.retryMax = retryMax
	return nil
}

// SubmitJob persists a command through the store's atomic idempotency boundary.
func (s *Service) SubmitJob(ctx context.Context, req *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "SubmitJob request is required")
	}
	if req.GetDeadline() != nil {
		if err := req.GetDeadline().CheckValid(); err != nil {
			return nil, apierr.New(apierr.CodeBadRequest, "deadline is invalid")
		}
	}
	requestCtx, err := s.normalizeRequestContext(ctx, req.GetContext(), req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	jobType, ok := jobTypeFromProto(req.GetJobType())
	if !ok {
		return nil, apierr.New(apierr.CodeBadRequest, "job_type is required")
	}
	if jobType == jobs.JobTypeUploadCommit {
		return nil, apierr.New(apierr.CodeBadRequest, "upload_commit must use CreateUploadSession and CommitUpload")
	}
	if jobType == jobs.JobTypeSnapshotRollback {
		if err := s.requireJobAdmin(ctx, requestCtx.GetRequestId()); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(req.GetIdempotencyKey()) == "" {
		return nil, apierr.New(apierr.CodeBadRequest, "idempotency_key is required")
	}
	payload, err := encodeJobPayload(req.GetPayload(), jobType)
	if err != nil {
		return nil, err
	}

	job := jobs.Job{
		TenantID:                requestCtx.GetTenantId(),
		Actor:                   requestCtx.GetActorOrServiceIdentity(),
		JobType:                 jobType,
		IdempotencyKey:          req.GetIdempotencyKey(),
		RequestID:               requestCtx.GetRequestId(),
		TraceID:                 requestCtx.GetTraceId(),
		PolicyID:                requestCtx.GetPolicyId(),
		PolicyVersion:           requestCtx.GetPolicyVersion(),
		ConfigHash:              requestCtx.GetConfigHash(),
		KnowledgeProfileID:      requestCtx.GetKnowledgeProfileId(),
		KnowledgeProfileVersion: requestCtx.GetKnowledgeProfileVersion(),
		KnowledgeConfigHash:     requestCtx.GetKnowledgeConfigHash(),
		ProjectID:               requestCtx.GetProjectId(),
		OrgID:                   requestCtx.GetOrgId(),
		Payload:                 payload,
		ExpectedStateVersion:    req.ExpectedStateVersion,
		ExpectedEntryVersion:    req.ExpectedEntryVersion,
		ExpectedSeq:             req.ExpectedSeq,
	}
	stored, replayed, err := s.jobStore.SubmitJob(ctx, job)
	if err != nil {
		return nil, mapStoreError(err, job.RequestID)
	}
	if !jobs.IsTerminal(stored.Status) {
		job.ID = stored.ID
		s.rememberJobIdentity(job)
	}
	if req.GetWait() {
		stored, err = s.waitForTerminal(ctx, req, stored)
		if err != nil {
			return nil, err
		}
	}
	return submitJobResponse(stored, replayed), nil
}

// GetJob returns a job after enforcing its tenant and actor scope.
func (s *Service) GetJob(ctx context.Context, req *workerv1.GetJobRequest) (*workerv1.GetJobResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "GetJob request is required")
	}
	requestCtx, err := s.normalizeRequestContext(ctx, req.GetContext(), req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.GetJobId()) == "" {
		return nil, apierr.New(apierr.CodeBadRequest, "job_id is required")
	}
	job, err := s.jobStore.GetJob(ctx, req.GetJobId())
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	if err := s.authorizeJob(ctx, requestCtx, job); err != nil {
		return nil, err
	}
	return &workerv1.GetJobResponse{Job: jobToProto(job), SchemaVersion: serviceSchemaVersion}, nil
}

// AdminGetJob returns a job for an administrative service within the same tenant.
func (s *Service) AdminGetJob(ctx context.Context, req *workerv1.GetJobRequest) (*workerv1.GetJobResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "AdminGetJob request is required")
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
	return &workerv1.GetJobResponse{Job: jobToProto(job), SchemaVersion: serviceSchemaVersion}, nil
}

// CancelJob explicitly cancels a non-terminal job.
func (s *Service) CancelJob(ctx context.Context, req *workerv1.CancelJobRequest) (*workerv1.CancelJobResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "CancelJob request is required")
	}
	requestCtx, err := s.normalizeRequestContext(ctx, req.GetContext(), req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.GetJobId()) == "" {
		return nil, apierr.New(apierr.CodeBadRequest, "job_id is required")
	}
	job, err := s.jobStore.GetJob(ctx, req.GetJobId())
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	if err := s.authorizeJob(ctx, requestCtx, job); err != nil {
		return nil, err
	}
	if err := s.jobStore.CancelJob(ctx, job.ID); err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	s.clearJobStage(job.ID)
	job, err = s.jobStore.GetJob(ctx, job.ID)
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	return &workerv1.CancelJobResponse{Job: jobToProto(job), SchemaVersion: serviceSchemaVersion}, nil
}

// FindJobByIdempotencyKey looks up the frozen tenant/actor/type/key scope.
func (s *Service) FindJobByIdempotencyKey(ctx context.Context, req *workerv1.FindJobByIdempotencyKeyRequest) (*workerv1.FindJobByIdempotencyKeyResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "FindJobByIdempotencyKey request is required")
	}
	requestCtx, err := s.normalizeRequestContext(ctx, req.GetContext(), req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	jobType, ok := jobTypeFromProto(req.GetJobType())
	if !ok {
		return nil, apierr.New(apierr.CodeBadRequest, "job_type is required")
	}
	if strings.TrimSpace(req.GetIdempotencyKey()) == "" {
		return nil, apierr.New(apierr.CodeBadRequest, "idempotency_key is required")
	}
	job, err := s.jobStore.FindJobByIdempotencyKey(ctx, requestCtx.GetTenantId(), requestCtx.GetActorOrServiceIdentity(), jobType, req.GetIdempotencyKey())
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	return &workerv1.FindJobByIdempotencyKeyResponse{Job: jobToProto(job), SchemaVersion: serviceSchemaVersion}, nil
}

func (s *Service) waitForTerminal(ctx context.Context, req *workerv1.SubmitJobRequest, job jobs.Job) (jobs.Job, error) {
	deadline := time.Time{}
	if req.GetDeadline() != nil {
		deadline = req.GetDeadline().AsTime()
	}
	if contextDeadline, ok := ctx.Deadline(); ok && (deadline.IsZero() || contextDeadline.Before(deadline)) {
		deadline = contextDeadline
	}
	if deadline.IsZero() {
		timeout := s.waitTimeout
		if timeout <= 0 {
			timeout = defaultWaitTimeout
		}
		deadline = time.Now().Add(timeout)
	}
	waitCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	interval := s.pollInterval
	if interval <= 0 {
		interval = time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		if jobs.IsTerminal(job.Status) {
			return job, nil
		}
		select {
		case <-waitCtx.Done():
			return job, legacySyncTimeout(job)
		case <-ticker.C:
		}
		current, err := s.jobStore.GetJob(waitCtx, job.ID)
		if err != nil {
			if waitCtx.Err() != nil {
				return job, legacySyncTimeout(job)
			}
			return job, mapStoreError(err, job.RequestID)
		}
		job = current
	}
}

func (s *Service) normalizeRequestContext(ctx context.Context, requestCtx *commonv1.RequestContext, schemaVersion string) (*commonv1.RequestContext, error) {
	if schemaVersion != "" && schemaVersion != serviceSchemaVersion {
		return nil, apierr.New(apierr.CodeUnsupportedFormat, "unsupported request schema_version")
	}
	if requestCtx == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "context is required")
	}
	if requestCtx.GetSchemaVersion() != "" && requestCtx.GetSchemaVersion() != serviceSchemaVersion {
		return nil, apierr.New(apierr.CodeUnsupportedFormat, "unsupported context schema_version")
	}
	if strings.TrimSpace(requestCtx.GetTenantId()) == "" {
		return nil, apierr.New(apierr.CodeBadRequest, "context.tenant_id is required")
	}
	if strings.TrimSpace(requestCtx.GetTenantId()) == store.OpsTenantID {
		return nil, apierr.New(apierr.CodeBadRequest, "context.tenant_id qaq-ops is reserved for operational audit")
	}
	if !upload.SafePathComponent(requestCtx.GetTenantId()) {
		return nil, apierr.New(apierr.CodeBadRequest, "context.tenant_id is not a safe path component")
	}
	if strings.TrimSpace(requestCtx.GetActorOrServiceIdentity()) == "" {
		return nil, apierr.New(apierr.CodeBadRequest, "context.actor_or_service_identity is required")
	}
	normalized := proto.Clone(requestCtx).(*commonv1.RequestContext)
	if normalized.GetRequestId() == "" {
		normalized.RequestId = transport.RequestIDFromContext(ctx)
	}
	if normalized.GetTraceId() == "" {
		normalized.TraceId = transport.TraceIDFromContext(ctx)
	}
	if normalized.GetSchemaVersion() == "" {
		normalized.SchemaVersion = serviceSchemaVersion
	}
	return normalized, nil
}

func (s *Service) authorizeJob(ctx context.Context, requestCtx *commonv1.RequestContext, job jobs.Job) error {
	if err := authorizeJobTenant(requestCtx, job); err != nil {
		return err
	}
	if job.Actor == requestCtx.GetActorOrServiceIdentity() {
		return nil
	}
	if isAdminIdentity(transport.ServiceIdentityFromContext(ctx)) {
		return nil
	}
	return apierr.New(apierr.CodeNotFound, "job not found").WithRequestID(requestCtx.GetRequestId())
}

func authorizeJobTenant(requestCtx *commonv1.RequestContext, job jobs.Job) error {
	if job.TenantID != requestCtx.GetTenantId() {
		return apierr.New(apierr.CodeNotFound, "job not found").WithRequestID(requestCtx.GetRequestId())
	}
	return nil
}

func encodeJobPayload(payload *workerv1.JobPayload, jobType jobs.JobType) ([]byte, error) {
	if payload == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "payload is required")
	}
	if err := validateJobPayload(payload, jobType); err != nil {
		return nil, err
	}
	raw, err := (protojson.MarshalOptions{UseProtoNames: true}).Marshal(payload)
	if err != nil {
		return nil, apierr.New(apierr.CodeBadRequest, fmt.Sprintf("encode payload: %v", err))
	}
	// protojson permits insignificant whitespace. Canonicalize through
	// encoding/json so equivalent requests produce the same store hash.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, apierr.New(apierr.CodeInternal, fmt.Sprintf("canonicalize payload: %v", err))
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, apierr.New(apierr.CodeInternal, fmt.Sprintf("canonicalize payload: %v", err))
	}
	return canonical, nil
}

func validateJobPayload(payload *workerv1.JobPayload, jobType jobs.JobType) error {
	expectedSchema := string(jobType) + "-v1"
	switch payload.GetSchemaVersion() {
	case "", serviceSchemaVersion, expectedSchema:
	default:
		return apierr.New(apierr.CodeUnsupportedFormat, "unsupported payload schema_version")
	}
	matches := false
	switch jobType {
	case jobs.JobTypeIngest:
		matches = payload.GetIngest() != nil
	case jobs.JobTypeFeedback:
		matches = payload.GetFeedback() != nil
	case jobs.JobTypeRegression:
		matches = payload.GetRegression() != nil
	case jobs.JobTypeRollback:
		matches = payload.GetRollback() != nil
	case jobs.JobTypeEntryUpsert:
		matches = payload.GetEntryUpsert() != nil
	case jobs.JobTypeEntryEdit:
		matches = payload.GetEntryEdit() != nil
	case jobs.JobTypeUploadCommit:
		matches = payload.GetUploadCommit() != nil
	case jobs.JobTypeSnapshotRollback:
		matches = payload.GetSnapshotRollback() != nil
	default:
		return apierr.New(apierr.CodeBadRequest, "unsupported job_type")
	}
	if !matches {
		return apierr.New(apierr.CodeBadRequest, "payload typed_payload does not match job_type")
	}
	return nil
}

func submitJobResponse(job jobs.Job, replayed bool) *workerv1.SubmitJobResponse {
	return &workerv1.SubmitJobResponse{
		JobId:            job.ID,
		Job:              jobToProto(job),
		IdempotentReplay: replayed,
		SchemaVersion:    serviceSchemaVersion,
	}
}

func jobToProto(job jobs.Job) *workerv1.JobStatus {
	status := &workerv1.JobStatus{
		JobId:          job.ID,
		Context:        jobRequestContext(job),
		JobType:        jobTypeToProto(job.JobType),
		Status:         jobStateToProto(job.Status),
		Stage:          job.Stage,
		Attempts:       int32(job.Attempts),
		CreatedAt:      timestamppb.New(job.CreatedAt),
		UpdatedAt:      timestamppb.New(job.UpdatedAt),
		DeadLettered:   job.DeadLettered,
		IdempotencyKey: job.IdempotencyKey,
		SchemaVersion:  serviceSchemaVersion,
	}
	if job.FinishedAt != nil {
		status.FinishedAt = timestamppb.New(*job.FinishedAt)
	}
	if job.LastErrorCode != "" || job.LastErrorMessage != "" {
		envelope := apierr.New(apierr.Code(job.LastErrorCode), job.LastErrorMessage).WithRequestID(job.RequestID)
		details, _ := structpb.NewStruct(envelope.Details)
		status.LastError = &commonv1.ErrorEnvelope{
			Code:      string(envelope.Code),
			Message:   envelope.Message,
			Retryable: envelope.Retryable,
			RequestId: envelope.RequestID,
			Details:   details,
		}
	}
	if len(job.Result) > 0 {
		var value map[string]any
		if err := json.Unmarshal(job.Result, &value); err == nil {
			if result, err := structpb.NewStruct(value); err == nil {
				wrapped, err := anypb.New(result)
				if err == nil {
					status.Outcome = &workerv1.JobStatus_Result{Result: wrapped}
				}
			}
		}
	}
	if status.Outcome == nil && job.ResultRef != "" {
		status.Outcome = &workerv1.JobStatus_ResultRef{ResultRef: job.ResultRef}
	}
	if job.FactSeq > 0 {
		status.FactSeq = proto.Int64(job.FactSeq)
	}
	if job.IndexVersion != "" {
		status.IndexVersion = proto.String(job.IndexVersion)
	}
	if job.StateVersion > 0 {
		status.StateVersion = proto.Int64(job.StateVersion)
	}
	return status
}

func jobRequestContext(job jobs.Job) *commonv1.RequestContext {
	return &commonv1.RequestContext{
		TenantId:               job.TenantID,
		ActorOrServiceIdentity: job.Actor,
		RequestId:              job.RequestID,
		TraceId:                job.TraceID,
		PolicyId:               job.PolicyID,
		PolicyVersion:          job.PolicyVersion,
		ConfigHash:             job.ConfigHash,
		ProjectId:              job.ProjectID,
		OrgId:                  job.OrgID,
		SchemaVersion:          serviceSchemaVersion,
	}
}

func jobTypeFromProto(value workerv1.JobType) (jobs.JobType, bool) {
	switch value {
	case workerv1.JobType_JOB_TYPE_INGEST:
		return jobs.JobTypeIngest, true
	case workerv1.JobType_JOB_TYPE_FEEDBACK:
		return jobs.JobTypeFeedback, true
	case workerv1.JobType_JOB_TYPE_REGRESSION:
		return jobs.JobTypeRegression, true
	case workerv1.JobType_JOB_TYPE_ROLLBACK:
		return jobs.JobTypeRollback, true
	case workerv1.JobType_JOB_TYPE_ENTRY_UPSERT:
		return jobs.JobTypeEntryUpsert, true
	case workerv1.JobType_JOB_TYPE_ENTRY_EDIT:
		return jobs.JobTypeEntryEdit, true
	case workerv1.JobType_JOB_TYPE_UPLOAD_COMMIT:
		return jobs.JobTypeUploadCommit, true
	case workerv1.JobType_JOB_TYPE_SNAPSHOT_ROLLBACK:
		return jobs.JobTypeSnapshotRollback, true
	default:
		return "", false
	}
}

func jobTypeToProto(value jobs.JobType) workerv1.JobType {
	switch value {
	case jobs.JobTypeIngest:
		return workerv1.JobType_JOB_TYPE_INGEST
	case jobs.JobTypeFeedback:
		return workerv1.JobType_JOB_TYPE_FEEDBACK
	case jobs.JobTypeRegression:
		return workerv1.JobType_JOB_TYPE_REGRESSION
	case jobs.JobTypeRollback:
		return workerv1.JobType_JOB_TYPE_ROLLBACK
	case jobs.JobTypeEntryUpsert:
		return workerv1.JobType_JOB_TYPE_ENTRY_UPSERT
	case jobs.JobTypeEntryEdit:
		return workerv1.JobType_JOB_TYPE_ENTRY_EDIT
	case jobs.JobTypeUploadCommit:
		return workerv1.JobType_JOB_TYPE_UPLOAD_COMMIT
	case jobs.JobTypeSnapshotRollback:
		return workerv1.JobType_JOB_TYPE_SNAPSHOT_ROLLBACK
	default:
		return workerv1.JobType_JOB_TYPE_UNSPECIFIED
	}
}

func jobStateToProto(value jobs.JobState) workerv1.JobState {
	switch value {
	case jobs.JobStateCreated:
		return workerv1.JobState_JOB_STATE_CREATED
	case jobs.JobStateUploading:
		return workerv1.JobState_JOB_STATE_UPLOADING
	case jobs.JobStateUploaded:
		return workerv1.JobState_JOB_STATE_UPLOADED
	case jobs.JobStateCommitted:
		return workerv1.JobState_JOB_STATE_COMMITTED
	case jobs.JobStateValidating:
		return workerv1.JobState_JOB_STATE_VALIDATING
	case jobs.JobStateIngesting:
		return workerv1.JobState_JOB_STATE_INGESTING
	case jobs.JobStateIndexing:
		return workerv1.JobState_JOB_STATE_INDEXING
	case jobs.JobStateSucceeded:
		return workerv1.JobState_JOB_STATE_SUCCEEDED
	case jobs.JobStateFailed:
		return workerv1.JobState_JOB_STATE_FAILED
	case jobs.JobStatePartial:
		return workerv1.JobState_JOB_STATE_PARTIAL
	case jobs.JobStateCancelled:
		return workerv1.JobState_JOB_STATE_CANCELLED
	default:
		return workerv1.JobState_JOB_STATE_UNSPECIFIED
	}
}

func mapStoreError(err error, requestID string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return apierr.New(apierr.CodeNotFound, "job not found").WithRequestID(requestID)
	}
	var known *apierr.Error
	if errors.As(err, &known) {
		return apierr.FromError(err, requestID)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return apierr.FromError(err, requestID)
	}
	return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(requestID)
}

func legacySyncTimeout(job jobs.Job) *apierr.Error {
	return apierr.New(apierr.CodeLegacySyncTimeout, "legacy synchronous wait timed out").
		WithRequestID(job.RequestID).
		WithDetail("job_id", job.ID)
}

func isAdminIdentity(identity string, ok bool) bool {
	if !ok {
		return false
	}
	return identity == "qaq-admin" || identity == "qaqctl"
}

func (s *Service) requireJobAdmin(ctx context.Context, requestID string) error {
	identity, ok := transport.ServiceIdentityFromContext(ctx)
	if !ok {
		return apierr.New(apierr.CodeUnauthorized, "admin job service identity is required").WithRequestID(requestID)
	}
	switch identity {
	case transport.ServiceQAQD, "qaq-admin", "qaqctl":
		return nil
	default:
		return apierr.New(apierr.CodeForbidden, "admin job service identity is not allowed").WithRequestID(requestID)
	}
}

func (s *Service) requireAdmin(ctx context.Context, requestID string) error {
	identity, ok := transport.ServiceIdentityFromContext(ctx)
	if !ok {
		return apierr.New(apierr.CodeUnauthorized, "admin service identity is required").WithRequestID(requestID)
	}
	if !isAdminIdentity(identity, true) {
		return apierr.New(apierr.CodeForbidden, "admin service identity is required").WithRequestID(requestID)
	}
	return nil
}
