package qaqd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/migrationflag"
	"github.com/Yorha9e/qaq-arch/internal/observability"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	migrationReloadOperation   = "migration_reload"
	migrationConfigLoadFailed  = "migration_config_load_failed"
	migrationConfigInvalid     = "migration_config_invalid"
	maxTraceErrorResponseBytes = 64 << 10
)

type traceContextKey struct{}

type requestTrace struct {
	telemetry *observability.Telemetry
	ctx       context.Context
	span      trace.Span
	start     time.Time
	method    string
	operation string
	fields    map[string]any
}

// traceHandler wraps one business handler with best-effort tracing and HTTP
// metrics. The response writer only observes status and error envelopes; it never
// buffers or changes successful response bodies.
func (s *Server) traceHandler(operation string, next http.HandlerFunc) http.HandlerFunc {
	if s == nil || s.telemetry == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		fields := map[string]any{
			"request_id": transport.RequestIDFromContext(r.Context()),
			"trace_id":   transport.TraceIDFromContext(r.Context()),
			"operation":  operation,
			"error_code": "",
		}
		if claims, ok := transport.ClaimsFromContext(r.Context()); ok {
			fields["tenant_id"] = claims.TenantID
			fields["actor_or_service_identity"] = claims.Subject
		}
		ctx, span := s.telemetry.Start(r.Context(), operation, fields)
		if traceParent := transport.TraceParentFromContext(ctx); traceParent != "" {
			w.Header().Set("traceparent", traceParent)
		}
		event := &requestTrace{
			telemetry: s.telemetry,
			ctx:       ctx,
			span:      span,
			start:     time.Now(),
			method:    r.Method,
			operation: operation,
			fields:    fields,
		}

		writer := &traceResponseWriter{ResponseWriter: w, status: http.StatusOK}
		ctx = context.WithValue(ctx, traceContextKey{}, event)
		event.ctx = ctx
		defer func() {
			if recovered := recover(); recovered != nil {
				event.finishPanic()
				panic(recovered)
			}
			event.finish(writer)
		}()
		next(writer, r.WithContext(ctx))
	}
}

func (t *requestTrace) finish(writer *traceResponseWriter) {
	if t == nil {
		return
	}
	status := writer.status
	if status == 0 {
		status = http.StatusOK
	}
	t.fields["http_status"] = status
	if status >= http.StatusBadRequest {
		errorCode := traceErrorCode(writer.errorBody.Bytes())
		if errorCode == "" {
			errorCode = fallbackTraceErrorCode(status)
		}
		t.fields["error_code"] = errorCode
	}
	t.complete(status)
}

func (t *requestTrace) finishPanic() {
	if t == nil {
		return
	}
	t.fields["http_status"] = http.StatusInternalServerError
	t.fields["error_code"] = string(apierr.CodeInternal)
	t.complete(http.StatusInternalServerError)
}

func (t *requestTrace) complete(status int) {
	if t == nil || t.telemetry == nil {
		return
	}
	defer func() {
		if recover() != nil {
			t.telemetry.Logger().Error("qaqd_trace_failed", "error", "telemetry panic")
		}
	}()
	// Coarse clocks can otherwise produce zero durations for sub-tick requests.
	duration := time.Since(t.start)
	if duration <= 0 {
		duration = time.Nanosecond
	}
	if t.span != nil {
		t.span.SetAttributes(observability.TraceAttributes(t.fields)...)
		if errorCode, _ := t.fields["error_code"].(string); errorCode != "" {
			t.span.SetStatus(codes.Error, errorCode)
		}
		t.span.End()
	}
	t.telemetry.ObserveHTTP(t.operation, t.method, traceHTTPStatusClass(status), duration)
}

func traceHTTPStatusClass(status int) string {
	switch {
	case status >= 100 && status < 200:
		return "1xx"
	case status >= 200 && status < 300:
		return "2xx"
	case status >= 300 && status < 400:
		return "3xx"
	case status >= 400 && status < 500:
		return "4xx"
	default:
		return "5xx"
	}
}

type traceResponseWriter struct {
	http.ResponseWriter
	status       int
	wroteHeader  bool
	captureError bool
	errorBody    bytes.Buffer
}

func (w *traceResponseWriter) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if !w.wroteHeader {
		w.status = status
		w.wroteHeader = true
		w.captureError = status >= http.StatusBadRequest
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *traceResponseWriter) Write(body []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	if w.captureError && w.errorBody.Len() < maxTraceErrorResponseBytes {
		remaining := maxTraceErrorResponseBytes - w.errorBody.Len()
		if remaining > len(body) {
			remaining = len(body)
		}
		_, _ = w.errorBody.Write(body[:remaining])
	}
	return w.ResponseWriter.Write(body)
}

// Unwrap lets http.ResponseController reach optional interfaces implemented by
// the original writer without this observer changing their semantics.
func (w *traceResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func traceErrorCode(body []byte) string {
	var envelope struct {
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Error == nil {
		return ""
	}
	return envelope.Error.Code
}

func fallbackTraceErrorCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return string(apierr.CodeBadRequest)
	case http.StatusUnauthorized:
		return string(apierr.CodeUnauthorized)
	case http.StatusForbidden:
		return string(apierr.CodeForbidden)
	case http.StatusNotFound:
		return string(apierr.CodeNotFound)
	case http.StatusConflict:
		return string(apierr.CodeConflict)
	case http.StatusTooManyRequests:
		return string(apierr.CodeRateLimited)
	case http.StatusGatewayTimeout:
		return string(apierr.CodeRequestTimeout)
	default:
		return string(apierr.CodeInternal)
	}
}

func traceFromContext(ctx context.Context) *requestTrace {
	if ctx == nil {
		return nil
	}
	event, _ := ctx.Value(traceContextKey{}).(*requestTrace)
	return event
}

func setTraceField(ctx context.Context, key string, value any) {
	if event := traceFromContext(ctx); event != nil {
		event.fields[key] = value
	}
}

func setTraceRequestContext(ctx context.Context, requestContext *commonv1.RequestContext) {
	if requestContext == nil {
		return
	}
	setTraceField(ctx, "request_id", requestContext.RequestId)
	setTraceField(ctx, "trace_id", requestContext.TraceId)
	setTraceField(ctx, "tenant_id", requestContext.TenantId)
	setTraceField(ctx, "project_id", requestContext.ProjectId)
	setTraceField(ctx, "actor_or_service_identity", requestContext.ActorOrServiceIdentity)
	setTraceResponseContext(ctx, requestContext)
}

// setTraceResponseContext enriches the current request with authoritative
// response context without replacing the current HTTP request/trace IDs or actor.
func setTraceResponseContext(ctx context.Context, requestContext *commonv1.RequestContext) {
	if requestContext == nil {
		return
	}
	setTraceField(ctx, "tenant_id", requestContext.TenantId)
	setTraceField(ctx, "project_id", requestContext.ProjectId)
	setTraceField(ctx, "policy_id", requestContext.PolicyId)
	setTraceField(ctx, "policy_version", requestContext.PolicyVersion)
	setTraceField(ctx, "config_hash", requestContext.ConfigHash)
	setTraceField(ctx, "knowledge_profile_id", requestContext.KnowledgeProfileId)
	setTraceField(ctx, "knowledge_profile_version", requestContext.KnowledgeProfileVersion)
	setTraceField(ctx, "knowledge_config_hash", requestContext.KnowledgeConfigHash)
}

func setTraceJob(ctx context.Context, job *workerv1.JobStatus) {
	if job == nil {
		return
	}
	setTraceResponseContext(ctx, job.Context)
	setTraceField(ctx, "job_id", job.JobId)
	setTraceField(ctx, "job_type", enumName(job.JobType, "JOB_TYPE_"))
	setTraceField(ctx, "job_status", enumName(job.Status, "JOB_STATE_"))
	setTraceField(ctx, "attempts", job.Attempts)
	if job.IndexVersion != nil {
		setTraceField(ctx, "index_version", *job.IndexVersion)
	}
	if job.FactSeq != nil {
		setTraceField(ctx, "fact_seq", *job.FactSeq)
	}
}

func setTraceUpload(ctx context.Context, session *workerv1.UploadSession) {
	if session == nil {
		return
	}
	setTraceResponseContext(ctx, session.Context)
	setTraceField(ctx, "upload_id", session.UploadId)
	setTraceField(ctx, "job_id", session.JobId)
	setTraceField(ctx, "job_type", "upload_commit")
	setTraceField(ctx, "job_status", enumName(session.Status, "JOB_STATE_"))
	if session.IndexVersion != nil {
		setTraceField(ctx, "index_version", *session.IndexVersion)
	}
	if session.FactSeq != nil {
		setTraceField(ctx, "fact_seq", *session.FactSeq)
	}
}

func setTraceSearch(ctx context.Context, response *indexv1.SearchResponse, k int, embeddingModel string, embeddingDimension int, citationIDs []string) {
	if response == nil {
		return
	}
	setTraceField(ctx, "k", k)
	setTraceField(ctx, "embedding_model", embeddingModel)
	setTraceField(ctx, "embedding_dimension", embeddingDimension)
	setTraceField(ctx, "index_version", response.IndexVersion)
	setTraceField(ctx, "snapshot_fact_seq", response.SnapshotFactSeq)
	setTraceField(ctx, "pool_size", response.PoolSize)
	setTraceField(ctx, "folded", response.Folded)
	evidenceIDs := make([]string, 0, len(response.Representatives))
	for _, representative := range response.Representatives {
		if representative != nil {
			evidenceIDs = append(evidenceIDs, representative.EvidenceId)
		}
	}
	setTraceField(ctx, "evidence_ids", evidenceIDs)
	setTraceField(ctx, "citation_ids", citationIDs)
}

func setTraceFetchEvidence(ctx context.Context, response *indexv1.FetchEvidenceResponse) {
	if response == nil {
		return
	}
	setTraceField(ctx, "index_version", response.IndexVersion)
	if response.Evidence != nil {
		setTraceField(ctx, "evidence_ids", []string{response.Evidence.EvidenceId})
	}
	if response.Citation != nil {
		setTraceField(ctx, "citation_ids", []string{response.Citation.CitationId})
	}
}

func setTraceFetchDocument(ctx context.Context, response *indexv1.FetchDocumentResponse) {
	if response == nil {
		return
	}
	setTraceField(ctx, "index_version", response.IndexVersion)
	setTraceField(ctx, "fetched_chars", utf8.RuneCountInString(response.Text))
	setTraceField(ctx, "text_truncated", response.TextTruncated)
	citationIDs := make([]string, 0, len(response.Citations))
	for _, citation := range response.Citations {
		if citation != nil {
			citationIDs = append(citationIDs, citation.CitationId)
		}
	}
	setTraceField(ctx, "citation_ids", citationIDs)
}

func setTraceResolve(ctx context.Context, response *indexv1.FetchEvidenceResponse, state string) {
	if response == nil {
		return
	}
	setTraceFetchEvidence(ctx, response)
	setTraceField(ctx, "resolve_state", state)
}

func setTraceUploadFile(ctx context.Context, uploadID, fileID string, bytesIn int, receipt *workerv1.UploadFileReceipt) {
	setTraceField(ctx, "upload_id", uploadID)
	setTraceField(ctx, "file_id", fileID)
	setTraceField(ctx, "bytes_in", bytesIn)
	if receipt != nil {
		setTraceField(ctx, "bytes_out", receipt.SizeBytes)
	}
}

func setTraceUploadCommit(ctx context.Context, uploadID, jobID string, status workerv1.JobState) {
	setTraceField(ctx, "upload_id", uploadID)
	setTraceField(ctx, "job_id", jobID)
	setTraceField(ctx, "job_type", "upload_commit")
	setTraceField(ctx, "job_status", enumName(status, "JOB_STATE_"))
}

// ReloadMigrationWithTrace reloads migration configuration and emits one audit
// trace for both success and failure. A failed load or validation leaves the
// previous atomic configuration untouched.
func (s *Server) ReloadMigrationWithTrace(ctx context.Context, operation, configPath string, load func() (migrationflag.Config, error)) error {
	if s == nil {
		return fmt.Errorf("qaqd: server is nil")
	}
	if strings.TrimSpace(operation) == "" {
		operation = migrationReloadOperation
	}
	oldMode := s.migrationConfig().DefaultMode
	if load == nil {
		err := fmt.Errorf("qaqd: migration config loader is nil")
		s.traceMigrationReload(ctx, operation, oldMode, oldMode, configPath, migrationConfigLoadFailed)
		return err
	}

	updated, err := load()
	if err != nil {
		s.traceMigrationReload(ctx, operation, oldMode, oldMode, configPath, migrationConfigLoadFailed)
		return err
	}
	if updated.DefaultMode == "" {
		updated.DefaultMode = migrationflag.ModeLegacy
	}
	if err := s.applyMigrationConfig(updated); err != nil {
		s.traceMigrationReload(ctx, operation, oldMode, updated.DefaultMode, configPath, migrationConfigInvalid)
		return err
	}
	s.traceMigrationReload(ctx, operation, oldMode, updated.DefaultMode, configPath, "")
	return nil
}

func (s *Server) traceMigrationReload(ctx context.Context, operation string, oldMode, newMode migrationflag.Mode, configPath, errorCode string) {
	if s == nil || s.telemetry == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	fields := map[string]any{
		"operation":   operation,
		"old_mode":    string(oldMode),
		"new_mode":    string(newMode),
		"config_path": configPath,
		"error_code":  errorCode,
	}
	defer func() {
		if recover() != nil {
			s.telemetry.Logger().Error("qaqd_trace_failed", "error", "telemetry panic")
		}
	}()
	s.telemetry.Trace(ctx, operation, fields)
}
