package qaqd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/identity"
	"github.com/Yorha9e/qaq-arch/internal/migrationflag"
	"github.com/Yorha9e/qaq-arch/internal/observability"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type traceTestFixture struct {
	server    *Server
	index     *fakeIndex
	worker    *fakeWorker
	telemetry *observability.Telemetry
	path      string
}

type qaqdTraceRecord struct {
	Kind      string         `json:"kind"`
	TraceID   string         `json:"trace_id"`
	RequestID string         `json:"request_id"`
	TenantID  string         `json:"tenant_id"`
	ProjectID string         `json:"project_id"`
	Actor     string         `json:"actor_or_service_identity"`
	Status    string         `json:"status"`
	Fields    map[string]any `json:"fields"`
}

func newTraceTestFixture(t *testing.T) *traceTestFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "qaqd-traces.jsonl")
	telemetry, err := observability.New(observability.Config{TraceJSONL: path, ServiceName: "qaqd"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	indexClient := &fakeIndex{}
	workerClient := &fakeWorker{}
	authenticator := identity.NewStaticAuthenticator([]identity.Token{{
		Token: "trace-token-secret",
		Claims: identity.Claims{
			Subject: "trace-user", TenantID: "tenant-a", Projects: []string{"p1"},
			Orgs: []string{"o1"}, GlobalWrite: true,
		},
	}})
	server, err := New(Config{
		Authenticator: authenticator,
		Policy:        &fakePolicyLoader{},
		Profile:       &fakeProfileLoader{},
		Embedder:      &fakeEmbedder{},
		Index:         indexClient,
		Worker:        workerClient,
		Telemetry:     telemetry,
	})
	if err != nil {
		t.Fatal(err)
	}

	indexClient.search = func(_ context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		return traceTestSearchResponse(request), nil
	}
	indexClient.fetchEvidence = func(_ context.Context, request *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
		return traceTestEvidenceResponse(request, "resolved"), nil
	}
	indexClient.fetchDocument = func(_ context.Context, request *indexv1.FetchDocumentRequest) (*indexv1.FetchDocumentResponse, error) {
		version := int64(1)
		return &indexv1.FetchDocumentResponse{
			Context: request.Context, DocId: "doc-trace", Path: "doc.md", Version: &version,
			Text: "document-secret-marker", TextSha256: strings.Repeat("b", 64), PageSize: 10,
			TotalChars: 22, ProjectId: "p1", Scope: "project:p1", IndexVersion: "index-trace",
			PolicyVersion: "v1", SchemaVersion: SchemaVersion,
		}, nil
	}
	workerClient.submit = func(_ context.Context, request *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error) {
		return &workerv1.SubmitJobResponse{
			JobId: "job-trace", Job: traceTestJob(request.Context, workerv1.JobType_JOB_TYPE_INGEST, workerv1.JobState_JOB_STATE_CREATED),
			SchemaVersion: SchemaVersion,
		}, nil
	}
	workerClient.get = func(_ context.Context, request *workerv1.GetJobRequest) (*workerv1.GetJobResponse, error) {
		return &workerv1.GetJobResponse{
			Job:           traceTestJob(request.Context, workerv1.JobType_JOB_TYPE_INGEST, workerv1.JobState_JOB_STATE_SUCCEEDED),
			SchemaVersion: SchemaVersion,
		}, nil
	}
	workerClient.lookup = func(_ context.Context, request *workerv1.FindJobByIdempotencyKeyRequest) (*workerv1.FindJobByIdempotencyKeyResponse, error) {
		return &workerv1.FindJobByIdempotencyKeyResponse{
			Job:           traceTestJob(request.Context, workerv1.JobType_JOB_TYPE_INGEST, workerv1.JobState_JOB_STATE_SUCCEEDED),
			SchemaVersion: SchemaVersion,
		}, nil
	}
	workerClient.cancel = func(_ context.Context, request *workerv1.CancelJobRequest) (*workerv1.CancelJobResponse, error) {
		return &workerv1.CancelJobResponse{
			Job:           traceTestJob(request.Context, workerv1.JobType_JOB_TYPE_INGEST, workerv1.JobState_JOB_STATE_CANCELLED),
			SchemaVersion: SchemaVersion,
		}, nil
	}
	workerClient.createUpload = func(_ context.Context, request *workerv1.CreateUploadSessionRequest) (*workerv1.CreateUploadSessionResponse, error) {
		return &workerv1.CreateUploadSessionResponse{Upload: traceTestUpload(request.Context, workerv1.JobState_JOB_STATE_CREATED), SchemaVersion: SchemaVersion}, nil
	}
	workerClient.uploadFile = func(_ context.Context, request *workerv1.UploadFileRequest) (*workerv1.UploadFileResponse, error) {
		return &workerv1.UploadFileResponse{
			Receipt: &workerv1.UploadFileReceipt{
				UploadId: request.UploadId, FileId: request.FileId, SizeBytes: int64(len(request.Content)),
				Sha256: strings.Repeat("c", 64), Status: workerv1.UploadFileState_UPLOAD_FILE_STATE_VERIFIED,
			},
			Upload: traceTestUpload(request.Context, workerv1.JobState_JOB_STATE_CREATED), SchemaVersion: SchemaVersion,
		}, nil
	}
	workerClient.commitUpload = func(_ context.Context, request *workerv1.CommitUploadRequest) (*workerv1.CommitUploadResponse, error) {
		return &workerv1.CommitUploadResponse{
			UploadId: request.UploadId, JobId: "job-trace", Status: workerv1.JobState_JOB_STATE_COMMITTED, SchemaVersion: SchemaVersion,
		}, nil
	}
	workerClient.getUpload = func(_ context.Context, request *workerv1.GetUploadSessionRequest) (*workerv1.GetUploadSessionResponse, error) {
		return &workerv1.GetUploadSessionResponse{Upload: traceTestUpload(request.Context, workerv1.JobState_JOB_STATE_COMMITTED), SchemaVersion: SchemaVersion}, nil
	}

	return &traceTestFixture{server: server, index: indexClient, worker: workerClient, telemetry: telemetry, path: path}
}

func traceTestSearchResponse(request *indexv1.SearchRequest) *indexv1.SearchResponse {
	return &indexv1.SearchResponse{
		Context: request.Context, IndexVersion: "index-trace", PolicyVersion: "v1", SnapshotFactSeq: 42,
		PoolSize: 1, Folded: 0, SchemaVersion: SchemaVersion,
		Representatives: []*indexv1.Representative{{
			ChunkId: "chunk-trace", EntryId: "entry-trace", EvidenceId: "evidence-trace",
			TenantId: request.Context.TenantId, Scope: "global", ProjectId: "p1",
			Text: "search-result-secret-marker", Qualified: true, Status: "active", Version: 1,
			SourceType: "formal", SourceRef: "doc.md#section~0", AnchorState: "resolved",
		}},
	}
}

func traceTestEvidenceResponse(request *indexv1.FetchEvidenceRequest, state string) *indexv1.FetchEvidenceResponse {
	return &indexv1.FetchEvidenceResponse{
		Context: request.Context, IndexVersion: "index-trace", PolicyVersion: "v1", SchemaVersion: SchemaVersion,
		Evidence: &indexv1.Representative{
			ChunkId: "chunk-trace", EntryId: "entry-trace", EvidenceId: "evidence-trace",
			TenantId: request.Context.TenantId, Scope: "global", ProjectId: "p1",
			Text: "evidence-secret-marker", TextSha256: strings.Repeat("d", 64), Qualified: true,
			Status: "active", Version: 1, SourceType: "formal", SourceRef: "doc.md#section~0", AnchorState: state,
		},
		Citation: &commonv1.CitationEnvelope{
			CitationId: "citation-trace", TenantId: request.Context.TenantId, EntryId: "entry-trace", EvidenceId: "evidence-trace",
		},
	}
}

func traceTestResponseContext(requestContext *commonv1.RequestContext) *commonv1.RequestContext {
	if requestContext == nil {
		return &commonv1.RequestContext{TenantId: "tenant-a", ProjectId: "p1", PolicyId: "default", PolicyVersion: "v1", ConfigHash: strings.Repeat("a", 64)}
	}
	responseContext := proto.Clone(requestContext).(*commonv1.RequestContext)
	responseContext.ProjectId = "p1"
	return responseContext
}

func traceTestJob(requestContext *commonv1.RequestContext, jobType workerv1.JobType, status workerv1.JobState) *workerv1.JobStatus {
	now := timestamppb.Now()
	indexVersion := "index-trace"
	factSeq := int64(42)
	return &workerv1.JobStatus{
		JobId: "job-trace", Context: traceTestResponseContext(requestContext), JobType: jobType, Status: status,
		Stage: strings.TrimPrefix(status.String(), "JOB_STATE_"), Attempts: 1, FactSeq: &factSeq,
		IndexVersion: &indexVersion, CreatedAt: now, UpdatedAt: now, SchemaVersion: SchemaVersion,
	}
}

func traceTestUpload(requestContext *commonv1.RequestContext, status workerv1.JobState) *workerv1.UploadSession {
	now := timestamppb.Now()
	indexVersion := "index-trace"
	factSeq := int64(42)
	return &workerv1.UploadSession{
		UploadId: "upload-trace", JobId: "job-trace", Context: traceTestResponseContext(requestContext), Status: status,
		PackageFormat: "markdown_metadata_v1", ManifestSha256: strings.Repeat("a", 64),
		CreatedAt: now, UpdatedAt: now, ExpiresAt: timestamppb.New(now.AsTime().Add(1_000_000_000)),
		FactSeq: &factSeq, IndexVersion: &indexVersion, SchemaVersion: SchemaVersion,
	}
}

func (f *traceTestFixture) request(method, path, body, requestID, traceID, contentType, idempotencyKey string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer trace-token-secret")
	request.Header.Set("X-Request-ID", requestID)
	request.Header.Set("X-Trace-ID", traceID)
	request.Header.Set("Content-Type", contentType)
	if idempotencyKey != "" {
		request.Header.Set("Idempotency-Key", idempotencyKey)
	}
	recorder := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(recorder, request)
	return recorder
}

func TestClientTraceIDDoesNotOverrideSpanIdentity(t *testing.T) {
	fixture := newTraceTestFixture(t)
	serverTraceID := strings.Repeat("a", 32)
	var workerTraceID string
	fixture.worker.submit = func(_ context.Context, request *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error) {
		workerTraceID = request.Context.TraceId
		return &workerv1.SubmitJobResponse{
			JobId: "job-trace", Job: traceTestJob(request.Context, workerv1.JobType_JOB_TYPE_INGEST, workerv1.JobState_JOB_STATE_CREATED),
			SchemaVersion: SchemaVersion,
		}, nil
	}
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1","policy_id":"default","trace_id":"client-trace"},"job_type":"ingest","idempotency_key":"client-trace-key","payload":{"path":"doc.md","format":"md","content":"body","scope":"project:p1","project_id":"p1","source_type":"formal"}}`
	recorder := fixture.request(http.MethodPost, "/v1/jobs", body, "req-client-trace", serverTraceID, "application/json", "")
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if workerTraceID != serverTraceID {
		t.Fatalf("worker trace_id = %q, want authoritative %q", workerTraceID, serverTraceID)
	}
	if traceParent := recorder.Header().Get("traceparent"); !strings.HasPrefix(traceParent, "00-"+serverTraceID+"-") {
		t.Fatalf("response traceparent = %q, want trace_id %q", traceParent, serverTraceID)
	}
	if err := fixture.telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	records := readQAQDTraceRecords(t, fixture.path)
	if len(records) != 1 {
		t.Fatalf("trace record count = %d, want 1", len(records))
	}
	record := records[0]
	if record.TraceID != serverTraceID {
		t.Fatalf("trace identity = %q, want %q", record.TraceID, serverTraceID)
	}
	if _, duplicated := record.Fields["trace_id"]; duplicated {
		t.Fatalf("trace_id was duplicated in fields: %+v", record.Fields)
	}
	if record.Fields["client_trace_id"] != "client-trace" {
		t.Fatalf("client_trace_id = %#v", record.Fields["client_trace_id"])
	}
}

func readQAQDTraceRecords(t *testing.T, path string) []qaqdTraceRecord {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(content))
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	records := make([]qaqdTraceRecord, 0, len(lines))
	for _, line := range lines {
		var record qaqdTraceRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("unmarshal trace line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

func traceTestMetrics(t *testing.T, telemetry *observability.Telemetry) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	telemetry.MetricsHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("metrics status = %d", recorder.Code)
	}
	return recorder.Body.String()
}

func TestRequiredEndpointsWriteCorrelatedJSONLTraces(t *testing.T) {
	fixture := newTraceTestFixture(t)
	var searchSpan trace.Span
	fixture.index.search = func(ctx context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		span := trace.SpanFromContext(ctx)
		if !span.IsRecording() || !span.SpanContext().IsValid() {
			t.Fatalf("search handler span context = %+v, want active valid span", span.SpanContext())
		}
		wantTraceParent := fmt.Sprintf("00-%s-%s-01", span.SpanContext().TraceID(), span.SpanContext().SpanID())
		if got := transport.TraceParentFromContext(ctx); got != wantTraceParent {
			t.Fatalf("outgoing traceparent = %q, want %q", got, wantTraceParent)
		}
		searchSpan = span
		return traceTestSearchResponse(request), nil
	}
	contextJSON := `"tenant_id":"tenant-a","project_id":"p1","policy_id":"default","knowledge_profile_id":"engineering_v1"`
	manifestHash := strings.Repeat("a", 64)
	tests := []struct {
		operation      string
		method         string
		path           string
		body           string
		contentType    string
		idempotencyKey string
		wantStatus     int
		wantJobType    string
		wantJobStatus  string
	}{
		{
			operation: "search", method: http.MethodPost, path: "/v1/search", contentType: "application/json", wantStatus: http.StatusOK,
			body: `{"schema_version":"1","context":{` + contextJSON + `},"query_text":"query-secret-marker","k":3}`,
		},
		{
			operation: "fetch_evidence", method: http.MethodPost, path: "/v1/fetch/evidence", contentType: "application/json", wantStatus: http.StatusOK,
			body: `{"schema_version":"1","context":{` + contextJSON + `},"evidence_id":"evidence-trace"}`,
		},
		{
			operation: "fetch_document", method: http.MethodPost, path: "/v1/fetch/document", contentType: "application/json", wantStatus: http.StatusOK,
			body: `{"schema_version":"1","context":{` + contextJSON + `},"doc_id":"doc-trace"}`,
		},
		{
			operation: "resolve", method: http.MethodPost, path: "/v1/resolve", contentType: "application/json", wantStatus: http.StatusOK,
			body: `{"schema_version":"1","context":{` + contextJSON + `},"source_ref":"doc.md#section~0","quote":"quote-secret-marker"}`,
		},
		{
			operation: "job_submit", method: http.MethodPost, path: "/v1/jobs", contentType: "application/json", wantStatus: http.StatusAccepted,
			wantJobType: "ingest", wantJobStatus: "created",
			body: `{"schema_version":"1","context":{` + contextJSON + `},"job_type":"ingest","idempotency_key":"submit-key","payload":{"path":"doc.md","format":"md","content":"prompt-secret-marker","scope":"project:p1","project_id":"p1","source_type":"formal"}}`,
		},
		{
			operation: "job_lookup", method: http.MethodGet, path: "/v1/jobs/lookup?job_type=ingest&idempotency_key=lookup-key", contentType: "application/json", wantStatus: http.StatusOK,
			wantJobType: "ingest", wantJobStatus: "succeeded",
		},
		{
			operation: "job_get", method: http.MethodGet, path: "/v1/jobs/job-trace", contentType: "application/json", wantStatus: http.StatusOK,
			wantJobType: "ingest", wantJobStatus: "succeeded",
		},
		{
			operation: "job_cancel", method: http.MethodPost, path: "/v1/jobs/job-trace/cancel", contentType: "application/json", wantStatus: http.StatusOK,
			wantJobType: "ingest", wantJobStatus: "cancelled",
			body: `{"schema_version":"1","context":{` + contextJSON + `},"reason":"trace test"}`,
		},
		{
			operation: "upload_create", method: http.MethodPost, path: "/v1/uploads", contentType: "application/json", idempotencyKey: "upload-create-key", wantStatus: http.StatusCreated,
			wantJobType: "upload_commit", wantJobStatus: "created",
			body: `{"schema_version":"1","context":{` + contextJSON + `},"package_format":"markdown_metadata_v1","files":[{"file_id":"file-trace","path":"doc.md","format":"md","size_bytes":1,"sha256":"` + manifestHash + `"}]}`,
		},
		{
			operation: "upload_file", method: http.MethodPut, path: "/v1/uploads/upload-trace/files/file-trace", contentType: "application/octet-stream", wantStatus: http.StatusOK,
			wantJobType: "upload_commit", wantJobStatus: "created", body: "upload-secret-marker",
		},
		{
			operation: "upload_commit", method: http.MethodPost, path: "/v1/uploads/upload-trace/commit", contentType: "application/json", idempotencyKey: "upload-commit-key", wantStatus: http.StatusAccepted,
			wantJobType: "upload_commit", wantJobStatus: "committed",
			body: `{"schema_version":"1","context":{` + contextJSON + `},"manifest_sha256":"` + manifestHash + `"}`,
		},
		{
			operation: "upload_get", method: http.MethodGet, path: "/v1/uploads/upload-trace", contentType: "application/json", wantStatus: http.StatusOK,
			wantJobType: "upload_commit", wantJobStatus: "committed",
		},
	}

	type expectedTrace struct {
		requestID string
		traceID   string
		status    int
	}
	type expectedJob struct {
		jobType   string
		jobStatus string
	}
	expected := make(map[string]expectedTrace, len(tests))
	expectedJobs := make(map[string]expectedJob, len(tests))
	for index, test := range tests {
		requestID := "req-" + test.operation
		traceID := fmt.Sprintf("%032x", index+1)
		expected[test.operation] = expectedTrace{requestID: requestID, traceID: traceID, status: test.wantStatus}
		if test.wantJobType != "" {
			expectedJobs[test.operation] = expectedJob{jobType: test.wantJobType, jobStatus: test.wantJobStatus}
		}
		recorder := fixture.request(test.method, test.path, test.body, requestID, traceID, test.contentType, test.idempotencyKey)
		if recorder.Code != test.wantStatus {
			t.Fatalf("%s status = %d, want %d; body = %s", test.operation, recorder.Code, test.wantStatus, recorder.Body.String())
		}
	}

	if searchSpan == nil || searchSpan.IsRecording() {
		t.Fatal("search handler span was not ended after the request")
	}
	metrics := fixture.request(http.MethodGet, "/metrics", "", "req-metrics", strings.Repeat("f", 32), "application/json", "")
	if metrics.Code != http.StatusOK {
		t.Fatalf("metrics status = %d", metrics.Code)
	}
	metricsBody := metrics.Body.String()
	for _, test := range tests {
		statusClass := fmt.Sprintf("%dxx", test.wantStatus/100)
		counter := fmt.Sprintf("qaq_http_requests_total{method=%q,operation=%q,service=\"qaqd\",status_class=%q} 1", test.method, test.operation, statusClass)
		if !strings.Contains(metricsBody, counter) {
			t.Fatalf("HTTP counter is missing: %s", counter)
		}
		durationCount := fmt.Sprintf("qaq_http_request_duration_seconds_count{method=%q,operation=%q,service=\"qaqd\"} 1", test.method, test.operation)
		if !strings.Contains(metricsBody, durationCount) {
			t.Fatalf("HTTP duration count is missing: %s", durationCount)
		}
	}
	spanCounter := fmt.Sprintf("qaq_trace_spans_total{service=\"qaqd\",status=\"ok\"} %d", len(tests))
	if !strings.Contains(metricsBody, spanCounter) {
		t.Fatalf("completed span counter is missing: %s", spanCounter)
	}
	if err := fixture.telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	records := readQAQDTraceRecords(t, fixture.path)
	if len(records) != len(tests) {
		t.Fatalf("trace record count = %d, want %d", len(records), len(tests))
	}
	seen := make(map[string]bool, len(records))
	for _, record := range records {
		want, ok := expected[record.Kind]
		if !ok {
			t.Fatalf("unexpected trace kind %q", record.Kind)
		}
		if seen[record.Kind] {
			t.Fatalf("duplicate trace kind %q", record.Kind)
		}
		seen[record.Kind] = true
		if record.TraceID != want.traceID || record.RequestID != want.requestID {
			t.Fatalf("%s correlation = trace_id %q request_id %q", record.Kind, record.TraceID, record.RequestID)
		}
		if record.TenantID != "tenant-a" || record.ProjectID != "p1" || record.Actor != "trace-user" {
			t.Fatalf("%s identity = %+v", record.Kind, record)
		}
		if record.Fields["operation"] != record.Kind || record.Fields["http_status"] != float64(want.status) || record.Fields["error_code"] != "" {
			t.Fatalf("%s audit fields = %+v", record.Kind, record.Fields)
		}
		if duration, ok := record.Fields["duration_ms"].(float64); !ok || duration <= 0 {
			t.Fatalf("%s duration_ms = %#v, want positive number", record.Kind, record.Fields["duration_ms"])
		}
		if record.Fields["policy_id"] != "default" || record.Fields["policy_version"] != "v1" || record.Fields["config_hash"] != strings.Repeat("a", 64) {
			t.Fatalf("%s policy fields = %+v", record.Kind, record.Fields)
		}
		if record.Fields["knowledge_profile_id"] != defaultKnowledgeProfileID ||
			record.Fields["knowledge_profile_version"] != "v1" ||
			record.Fields["knowledge_config_hash"] != strings.Repeat("b", 64) {
			t.Fatalf("%s knowledge profile fields = %+v", record.Kind, record.Fields)
		}
		if record.Status != "ok" {
			t.Fatalf("%s status = %q, want ok", record.Kind, record.Status)
		}
		if job, ok := expectedJobs[record.Kind]; ok {
			if record.Fields["job_id"] != "job-trace" || record.Fields["job_type"] != job.jobType || record.Fields["job_status"] != job.jobStatus {
				t.Fatalf("%s job fields = %+v", record.Kind, record.Fields)
			}
		}
		if record.Kind == "search" {
			if record.Fields["index_version"] != "index-trace" || record.Fields["snapshot_fact_seq"] != float64(42) || record.Fields["k"] != float64(3) {
				t.Fatalf("search fields = %+v", record.Fields)
			}
		}
		if record.Kind == "fetch_evidence" || record.Kind == "fetch_document" || record.Kind == "resolve" {
			if record.Fields["index_version"] != "index-trace" {
				t.Fatalf("%s index fields = %+v", record.Kind, record.Fields)
			}
		}
		if strings.HasPrefix(record.Kind, "upload_") && record.Fields["upload_id"] != "upload-trace" {
			t.Fatalf("%s upload fields = %+v", record.Kind, record.Fields)
		}
	}

	content, err := os.ReadFile(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(content)
	for _, secret := range []string{
		"trace-token-secret", "query-secret-marker", "prompt-secret-marker", "quote-secret-marker",
		"search-result-secret-marker", "evidence-secret-marker", "document-secret-marker", "upload-secret-marker",
	} {
		if strings.Contains(text, secret) {
			t.Fatalf("trace JSONL contains sensitive value %q", secret)
		}
	}
	if strings.Contains(metrics.Body.String(), "secret-marker") || strings.Contains(metrics.Body.String(), "trace-token-secret") {
		t.Fatalf("metrics contains request values: %s", metrics.Body.String())
	}
}

func TestEndpointErrorTracesCaptureStableCodeWithoutSensitiveValues(t *testing.T) {
	fixture := newTraceTestFixture(t)
	contextJSON := `"tenant_id":"tenant-a","project_id":"p1","policy_id":"default","knowledge_profile_id":"engineering_v1"`
	recorder := fixture.request(http.MethodPost, "/v1/search",
		`{"schema_version":"1","context":{`+contextJSON+`},"query_text":"error-query-secret","k":0}`,
		"req-error-validation", strings.Repeat("1", 32), "application/json", "")
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("validation status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	fixture.index.search = func(context.Context, *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		return nil, errors.New("index exploded")
	}
	recorder = fixture.request(http.MethodPost, "/v1/search",
		`{"schema_version":"1","context":{`+contextJSON+`},"query_text":"error-query-secret"}`,
		"req-error-upstream", strings.Repeat("2", 32), "application/json", "")
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("upstream status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	metricsBody := traceTestMetrics(t, fixture.telemetry)
	for _, sample := range []string{
		`qaq_http_requests_total{method="POST",operation="search",service="qaqd",status_class="4xx"} 1`,
		`qaq_http_requests_total{method="POST",operation="search",service="qaqd",status_class="5xx"} 1`,
		`qaq_http_request_duration_seconds_count{method="POST",operation="search",service="qaqd"} 2`,
		`qaq_trace_spans_total{service="qaqd",status="error"} 2`,
	} {
		if !strings.Contains(metricsBody, sample) {
			t.Fatalf("error HTTP metric is missing: %s", sample)
		}
	}
	if strings.Contains(metricsBody, "error-query-secret") {
		t.Fatal("raw query leaked into HTTP metrics")
	}
	if err := fixture.telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	records := readQAQDTraceRecords(t, fixture.path)
	if len(records) != 2 {
		t.Fatalf("trace record count = %d, want 2", len(records))
	}
	wantCodes := []string{"bad_request", "index_unavailable"}
	wantStatuses := []float64{http.StatusBadRequest, http.StatusServiceUnavailable}
	for index, record := range records {
		if record.Fields["error_code"] != wantCodes[index] || record.Fields["http_status"] != wantStatuses[index] {
			t.Fatalf("record %d error fields = %+v", index, record.Fields)
		}
		if record.Status != "error" {
			t.Fatalf("record %d status = %q, want error", index, record.Status)
		}
		if duration, ok := record.Fields["duration_ms"].(float64); !ok || duration <= 0 {
			t.Fatalf("record %d duration_ms = %#v, want positive number", index, record.Fields["duration_ms"])
		}
	}
	content, err := os.ReadFile(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(content), "error-query-secret") {
		t.Fatal("raw query leaked into an error trace")
	}
}

func TestTraceHandlerPanicFinishesSpanAndMetricsOnce(t *testing.T) {
	fixture := newTraceTestFixture(t)
	handler := fixture.server.traceHandler("search", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(time.Millisecond)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"bad_request","message":"panic-body-secret-marker"}}`))
		panic("panic-secret-marker")
	})
	request := httptest.NewRequest(http.MethodPost, "/v1/search?token=panic-request-secret-marker", nil)
	ctx := transport.WithRequestID(request.Context(), "req-panic")
	ctx = transport.WithTraceID(ctx, strings.Repeat("5", 32))
	request = request.WithContext(ctx)
	func() {
		defer func() {
			if recovered := recover(); recovered != "panic-secret-marker" {
				t.Fatalf("recovered = %#v, want original panic", recovered)
			}
		}()
		handler(httptest.NewRecorder(), request)
	}()

	metricsBody := traceTestMetrics(t, fixture.telemetry)
	for _, sample := range []string{
		`qaq_http_requests_total{method="POST",operation="search",service="qaqd",status_class="5xx"} 1`,
		`qaq_http_request_duration_seconds_count{method="POST",operation="search",service="qaqd"} 1`,
		`qaq_trace_spans_total{service="qaqd",status="error"} 1`,
	} {
		if !strings.Contains(metricsBody, sample) {
			t.Fatalf("panic HTTP metric is missing: %s", sample)
		}
	}
	for _, secret := range []string{"panic-secret-marker", "panic-body-secret-marker", "panic-request-secret-marker"} {
		if strings.Contains(metricsBody, secret) {
			t.Fatalf("panic value %q leaked into HTTP metrics", secret)
		}
	}
	if err := fixture.telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	records := readQAQDTraceRecords(t, fixture.path)
	if len(records) != 1 {
		t.Fatalf("panic trace record count = %d, want 1", len(records))
	}
	record := records[0]
	if record.Kind != "search" || record.TraceID != strings.Repeat("5", 32) || record.RequestID != "req-panic" {
		t.Fatalf("panic trace correlation = %+v", record)
	}
	if record.Status != "error" || record.Fields["http_status"] != float64(http.StatusInternalServerError) || record.Fields["error_code"] != "internal" {
		t.Fatalf("panic trace fields = %+v", record.Fields)
	}
	if duration, ok := record.Fields["duration_ms"].(float64); !ok || duration <= 0 {
		t.Fatalf("panic duration_ms = %#v, want positive number", record.Fields["duration_ms"])
	}
	content, err := os.ReadFile(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"panic-secret-marker", "panic-body-secret-marker", "panic-request-secret-marker"} {
		if strings.Contains(string(content), secret) {
			t.Fatalf("panic value %q leaked into trace JSONL", secret)
		}
	}
}

func TestTraceHTTPStatusClass(t *testing.T) {
	for _, test := range []struct {
		status int
		want   string
	}{
		{status: http.StatusEarlyHints, want: "1xx"},
		{status: http.StatusOK, want: "2xx"},
		{status: http.StatusFound, want: "3xx"},
		{status: http.StatusBadRequest, want: "4xx"},
		{status: http.StatusInternalServerError, want: "5xx"},
	} {
		t.Run(fmt.Sprintf("%d", test.status), func(t *testing.T) {
			if got := traceHTTPStatusClass(test.status); got != test.want {
				t.Fatalf("traceHTTPStatusClass(%d) = %q, want %q", test.status, got, test.want)
			}
		})
	}
}

func TestTraceHandlerWithoutTelemetryReturnsNextHandler(t *testing.T) {
	for _, server := range []*Server{nil, {}} {
		called := false
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			called = true
			if traceFromContext(r.Context()) != nil {
				t.Fatal("nil telemetry unexpectedly installed request tracing")
			}
			w.WriteHeader(http.StatusNoContent)
		})
		recorder := httptest.NewRecorder()
		server.traceHandler("search", next)(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
		if !called || recorder.Code != http.StatusNoContent {
			t.Fatalf("nil telemetry handler called = %v, status = %d", called, recorder.Code)
		}
	}
}

func TestClosedTraceSinkDoesNotAffectEndpoint(t *testing.T) {
	fixture := newTraceTestFixture(t)
	if err := fixture.telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	recorder := fixture.request(http.MethodPost, "/v1/search",
		`{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"query_text":"closed-sink-query"}`,
		"req-closed-sink", strings.Repeat("3", 32), "application/json", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status with closed trace sink = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestMigrationReloadTracesSuccessAndFailures(t *testing.T) {
	fixture := newTraceTestFixture(t)
	configPath := "/tmp/qaqd-traced.toml"
	if err := fixture.server.ReloadMigrationWithTrace(context.Background(), "migration_reload", configPath, func() (migrationflag.Config, error) {
		return migrationflag.Config{DefaultMode: migrationflag.ModeNew}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.server.ReloadMigrationWithTrace(context.Background(), "migration_reload", configPath, func() (migrationflag.Config, error) {
		return migrationflag.Config{}, errors.New("load failed")
	}); err == nil {
		t.Fatal("load failure was not returned")
	}
	if err := fixture.server.ReloadMigrationWithTrace(context.Background(), "migration_reload", configPath, func() (migrationflag.Config, error) {
		return migrationflag.Config{DefaultMode: migrationflag.Mode("bad")}, nil
	}); err == nil {
		t.Fatal("invalid migration config was accepted")
	}
	if got := fixture.server.migrationConfig().DefaultMode; got != migrationflag.ModeNew {
		t.Fatalf("failed reload changed mode to %q", got)
	}
	if err := fixture.telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	records := readQAQDTraceRecords(t, fixture.path)
	if len(records) != 3 {
		t.Fatalf("reload trace count = %d, want 3", len(records))
	}
	want := []struct {
		oldMode   string
		newMode   string
		errorCode string
	}{
		{oldMode: "legacy", newMode: "new", errorCode: ""},
		{oldMode: "new", newMode: "new", errorCode: "migration_config_load_failed"},
		{oldMode: "new", newMode: "bad", errorCode: "migration_config_invalid"},
	}
	for index, record := range records {
		if record.Kind != "migration_reload" || record.Fields["operation"] != "migration_reload" || record.Fields["config_path"] != configPath {
			t.Fatalf("record %d reload fields = %+v", index, record)
		}
		if record.Fields["old_mode"] != want[index].oldMode || record.Fields["new_mode"] != want[index].newMode || record.Fields["error_code"] != want[index].errorCode {
			t.Fatalf("record %d modes = %+v", index, record.Fields)
		}
		wantStatus := "ok"
		if want[index].errorCode != "" {
			wantStatus = "error"
		}
		if record.Status != wantStatus {
			t.Fatalf("record %d status = %q, want %q", index, record.Status, wantStatus)
		}
	}
}
