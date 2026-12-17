package worker

import (
	"context"
	"sync"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/observability"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"go.opentelemetry.io/otel/codes"
)

const (
	jobStageTraceKind = "job_stage"

	jobStageCreated    = "created"
	jobStageUploading  = "uploading"
	jobStageUploaded   = "uploaded"
	jobStageCommitted  = "committed"
	jobStageValidating = "validating"
	jobStageIngesting  = "ingesting"
	jobStageIndexing   = "indexing"
	jobStageSucceeded  = "succeeded"
	jobStageFailed     = "failed"
	jobStagePartial    = "partial"
	jobStageCancelled  = "cancelled"
	jobStageDeadLetter = "dead_letter"
	jobStageRunning    = "running"
)

type telemetryState struct {
	mu        sync.Mutex
	telemetry *observability.Telemetry
	jobStages map[string]jobStageTiming
}

type jobStageTiming struct {
	stage     string
	attempt   int
	startedAt time.Time
	identity  jobTraceIdentity
}

type jobTraceIdentity struct {
	requestID               string
	traceID                 string
	tenantID                string
	projectID               string
	actor                   string
	policyID                string
	policyVersion           string
	configHash              string
	knowledgeProfileID      string
	knowledgeProfileVersion string
	knowledgeConfigHash     string
}

// ConfigureTelemetry enables best-effort worker tracing and stage metrics. A
// nil telemetry disables both and releases any in-memory timing state.
func (s *Service) ConfigureTelemetry(telemetry *observability.Telemetry) {
	if s == nil {
		return
	}
	s.telemetryState.mu.Lock()
	defer s.telemetryState.mu.Unlock()
	s.telemetryState.telemetry = telemetry
	if telemetry == nil {
		s.telemetryState.jobStages = nil
	}
}

func (s *Service) rememberJobIdentity(job jobs.Job) {
	if s == nil || job.ID == "" {
		return
	}
	s.telemetryState.mu.Lock()
	defer s.telemetryState.mu.Unlock()
	if s.telemetryState.telemetry == nil {
		return
	}
	if s.telemetryState.jobStages == nil {
		s.telemetryState.jobStages = make(map[string]jobStageTiming)
	}
	timing := s.telemetryState.jobStages[job.ID]
	timing.identity = mergeJobTraceIdentity(timing.identity, jobTraceIdentityFromJob(job))
	s.telemetryState.jobStages[job.ID] = timing
}

func (s *Service) startJobStage(job jobs.Job) {
	if s == nil || job.ID == "" {
		return
	}
	s.telemetryState.mu.Lock()
	defer s.telemetryState.mu.Unlock()
	if s.telemetryState.telemetry == nil {
		return
	}
	if s.telemetryState.jobStages == nil {
		s.telemetryState.jobStages = make(map[string]jobStageTiming)
	}
	stage := fixedJobStage(job.Stage, job.Status)
	timing, exists := s.telemetryState.jobStages[job.ID]
	timing.identity = mergeJobTraceIdentity(timing.identity, jobTraceIdentityFromJob(job))
	if !exists || timing.stage != stage || timing.attempt != job.Attempts || timing.startedAt.IsZero() {
		timing.stage = stage
		timing.attempt = job.Attempts
		timing.startedAt = time.Now()
	}
	s.telemetryState.jobStages[job.ID] = timing
}

func (s *Service) finishJobStage(ctx context.Context, job jobs.Job, nextStage string) {
	if s == nil || job.ID == "" {
		return
	}
	now := time.Now()
	s.telemetryState.mu.Lock()
	timing, ok := s.telemetryState.jobStages[job.ID]
	if !ok || timing.startedAt.IsZero() {
		s.telemetryState.mu.Unlock()
		return
	}
	duration := now.Sub(timing.startedAt)
	if duration <= 0 {
		duration = time.Nanosecond
	}
	previousStage := timing.stage
	if previousStage == "" {
		previousStage = jobStageRunning
	}
	timing.identity = mergeJobTraceIdentity(timing.identity, jobTraceIdentityFromJob(job))
	if jobs.IsTerminal(job.Status) {
		delete(s.telemetryState.jobStages, job.ID)
	} else {
		timing.stage = fixedJobStage(nextStage, job.Status)
		timing.attempt = job.Attempts
		timing.startedAt = now
		s.telemetryState.jobStages[job.ID] = timing
	}
	telemetry := s.telemetryState.telemetry
	identity := timing.identity
	s.telemetryState.mu.Unlock()
	if telemetry == nil {
		return
	}

	statusClass := "ok"
	if job.Status == jobs.JobStateFailed || job.Status == jobs.JobStatePartial {
		statusClass = "error"
	}
	requestID := identity.requestID
	if requestID == "" {
		requestID = transport.RequestIDFromContext(ctx)
	}
	traceID := identity.traceID
	if traceID == "" {
		traceID = transport.TraceIDFromContext(ctx)
	}
	actor := identity.actor
	if actor == "" {
		actor, _ = transport.ServiceIdentityFromContext(ctx)
	}
	fields := map[string]any{
		"request_id":                requestID,
		"trace_id":                  traceID,
		"tenant_id":                 identity.tenantID,
		"project_id":                identity.projectID,
		"actor_or_service_identity": actor,
		"job_id":                    job.ID,
		"job_type":                  string(job.JobType),
		"job_status":                string(job.Status),
		"stage":                     previousStage,
		"duration_ms":               float64(duration) / float64(time.Millisecond),
		"fact_seq":                  job.FactSeq,
		"index_version":             job.IndexVersion,
		"policy_id":                 identity.policyID,
		"policy_version":            identity.policyVersion,
		"config_hash":               identity.configHash,
		"knowledge_profile_id":      identity.knowledgeProfileID,
		"knowledge_profile_version": identity.knowledgeProfileVersion,
		"knowledge_config_hash":     identity.knowledgeConfigHash,
	}
	if job.LastErrorCode != "" {
		fields["error_code"] = job.LastErrorCode
	}
	s.emitJobStageTrace(ctx, telemetry, fields, previousStage, statusClass, duration)
}

func (s *Service) clearJobStage(jobID string) {
	if s == nil || jobID == "" {
		return
	}
	s.telemetryState.mu.Lock()
	defer s.telemetryState.mu.Unlock()
	delete(s.telemetryState.jobStages, jobID)
}

func (s *Service) emitJobStageTrace(ctx context.Context, telemetry *observability.Telemetry, fields map[string]any, stage, statusClass string, duration time.Duration) {
	defer func() {
		if recover() != nil {
			telemetry.Logger().Error("worker_trace_failed", "error", "telemetry panic")
		}
	}()
	_, span := telemetry.Start(ctx, jobStageTraceKind, fields)
	if statusClass == "error" {
		errorCode, _ := fields["error_code"].(string)
		if errorCode == "" {
			errorCode = jobStageFailed
		}
		span.SetStatus(codes.Error, errorCode)
	}
	span.End()
	telemetry.ObserveJobStage(stage, statusClass, duration)
}

func jobTraceIdentityFromJob(job jobs.Job) jobTraceIdentity {
	return jobTraceIdentity{
		requestID:               job.RequestID,
		traceID:                 job.TraceID,
		tenantID:                job.TenantID,
		projectID:               job.ProjectID,
		actor:                   job.Actor,
		policyID:                job.PolicyID,
		policyVersion:           job.PolicyVersion,
		configHash:              job.ConfigHash,
		knowledgeProfileID:      job.KnowledgeProfileID,
		knowledgeProfileVersion: job.KnowledgeProfileVersion,
		knowledgeConfigHash:     job.KnowledgeConfigHash,
	}
}

func mergeJobTraceIdentity(primary, fallback jobTraceIdentity) jobTraceIdentity {
	return jobTraceIdentity{
		requestID:               firstNonEmpty(primary.requestID, fallback.requestID),
		traceID:                 firstNonEmpty(primary.traceID, fallback.traceID),
		tenantID:                firstNonEmpty(primary.tenantID, fallback.tenantID),
		projectID:               firstNonEmpty(primary.projectID, fallback.projectID),
		actor:                   firstNonEmpty(primary.actor, fallback.actor),
		policyID:                firstNonEmpty(primary.policyID, fallback.policyID),
		policyVersion:           firstNonEmpty(primary.policyVersion, fallback.policyVersion),
		configHash:              firstNonEmpty(primary.configHash, fallback.configHash),
		knowledgeProfileID:      firstNonEmpty(primary.knowledgeProfileID, fallback.knowledgeProfileID),
		knowledgeProfileVersion: firstNonEmpty(primary.knowledgeProfileVersion, fallback.knowledgeProfileVersion),
		knowledgeConfigHash:     firstNonEmpty(primary.knowledgeConfigHash, fallback.knowledgeConfigHash),
	}
}

func firstNonEmpty(primary, fallback string) string {
	if primary != "" {
		return primary
	}
	return fallback
}

func fixedJobStage(stage string, state jobs.JobState) string {
	switch stage {
	case jobStageCreated, jobStageUploading, jobStageUploaded, jobStageCommitted,
		jobStageValidating, jobStageIngesting, jobStageIndexing, jobStageSucceeded,
		jobStageFailed, jobStagePartial, jobStageCancelled, jobStageDeadLetter:
		return stage
	}
	switch state {
	case jobs.JobStateCreated:
		return jobStageCreated
	case jobs.JobStateUploading:
		return jobStageUploading
	case jobs.JobStateUploaded:
		return jobStageUploaded
	case jobs.JobStateCommitted:
		return jobStageCommitted
	case jobs.JobStateValidating:
		return jobStageValidating
	case jobs.JobStateIngesting:
		return jobStageIngesting
	case jobs.JobStateIndexing:
		return jobStageIndexing
	case jobs.JobStateSucceeded:
		return jobStageSucceeded
	case jobs.JobStateFailed:
		return jobStageFailed
	case jobs.JobStatePartial:
		return jobStagePartial
	case jobs.JobStateCancelled:
		return jobStageCancelled
	default:
		return jobStageRunning
	}
}
