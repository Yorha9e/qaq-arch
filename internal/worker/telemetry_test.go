package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/observability"
)

type workerTraceRecord struct {
	Kind      string         `json:"kind"`
	RequestID string         `json:"request_id"`
	TraceID   string         `json:"trace_id"`
	TenantID  string         `json:"tenant_id"`
	ProjectID string         `json:"project_id"`
	Actor     string         `json:"actor_or_service_identity"`
	Status    string         `json:"status"`
	Fields    map[string]any `json:"fields"`
}

func TestWorkerJobStageTelemetry(t *testing.T) {
	service, _ := newTestService(t, nil)
	tracePath := filepath.Join(t.TempDir(), "worker-traces.jsonl")
	telemetry := newWorkerTestTelemetry(t, tracePath)
	service.ConfigureTelemetry(telemetry)

	requestContext := testRequestContext()
	requestContext.TraceId = strings.Repeat("1", 32)
	requestContext.KnowledgeProfileId = "engineering_v1"
	requestContext.KnowledgeProfileVersion = "1.0.0"
	requestContext.KnowledgeConfigHash = "profile-config-1"
	const rawPayload = "raw-query-token-must-not-be-traced"
	submitted, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
		Context:        requestContext,
		JobType:        workerv1.JobType_JOB_TYPE_FEEDBACK,
		IdempotencyKey: "worker-telemetry-success",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "feedback-v1",
			TypedPayload: &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{
				Type: "gap", Content: rawPayload,
			}},
		},
		SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := service.jobStore.ClaimJob(context.Background(), "worker-telemetry", time.Now())
	if err != nil || !ok {
		t.Fatalf("ClaimJob ok=%v error=%v", ok, err)
	}
	service.telemetryState.mu.Lock()
	timing := service.telemetryState.jobStages[claimed.ID]
	timing.stage = jobStageCommitted
	timing.attempt = claimed.Attempts
	timing.startedAt = time.Now().Add(-50 * time.Millisecond)
	service.telemetryState.jobStages[claimed.ID] = timing
	service.telemetryState.mu.Unlock()

	if err := service.processJob(context.Background(), claimed); err != nil {
		t.Fatal(err)
	}
	job, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != jobs.JobStateSucceeded {
		t.Fatalf("job status = %q, error=%s:%s", job.Status, job.LastErrorCode, job.LastErrorMessage)
	}
	service.telemetryState.mu.Lock()
	_, timingRemains := service.telemetryState.jobStages[job.ID]
	service.telemetryState.mu.Unlock()
	if timingRemains {
		t.Fatal("terminal job retained stage timing state")
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(tracePath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(content, []byte(rawPayload)) {
		t.Fatal("raw job payload appeared in worker traces")
	}
	records := readWorkerTraceRecords(t, content)
	if len(records) != 4 {
		t.Fatalf("job_stage record count = %d, want 4", len(records))
	}
	first := records[0]
	if first.Kind != "job_stage" || first.Status != "ok" {
		t.Fatalf("first trace = %+v", first)
	}
	if first.RequestID != requestContext.GetRequestId() || first.TraceID != requestContext.GetTraceId() ||
		first.TenantID != requestContext.GetTenantId() || first.ProjectID != requestContext.GetProjectId() ||
		first.Actor != requestContext.GetActorOrServiceIdentity() {
		t.Fatalf("trace correlation = %+v", first)
	}
	for key, want := range map[string]any{
		"job_id":                    job.ID,
		"job_type":                  "feedback",
		"job_status":                "validating",
		"stage":                     "committed",
		"fact_seq":                  float64(0),
		"policy_id":                 "policy-1",
		"policy_version":            "v1",
		"config_hash":               "config-1",
		"knowledge_profile_id":      "engineering_v1",
		"knowledge_profile_version": "1.0.0",
		"knowledge_config_hash":     "profile-config-1",
	} {
		if got := first.Fields[key]; got != want {
			t.Fatalf("field %s = %#v, want %#v", key, got, want)
		}
	}
	if _, present := first.Fields["index_version"]; present {
		t.Fatalf("empty index_version was emitted: %+v", first.Fields)
	}
	duration, ok := first.Fields["duration_ms"].(float64)
	if !ok || duration < 50 {
		t.Fatalf("duration_ms = %#v, want at least 50", first.Fields["duration_ms"])
	}

	metrics := workerMetrics(t, telemetry)
	if !strings.Contains(metrics, `qaq_job_stage_duration_seconds_count{service="qaq-worker",stage="committed",status_class="ok"} 1`) {
		t.Fatalf("worker stage metric missing:\n%s", metrics)
	}
	if strings.Contains(metrics, rawPayload) {
		t.Fatal("raw job payload appeared in worker metrics")
	}
}

func TestWorkerJobStageTelemetryRecordsFailureAndCleansUp(t *testing.T) {
	service, _ := newTestService(t, nil)
	tracePath := filepath.Join(t.TempDir(), "worker-traces.jsonl")
	telemetry := newWorkerTestTelemetry(t, tracePath)
	service.ConfigureTelemetry(telemetry)

	expectedSeq := int64(0)
	submitted, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_FEEDBACK,
		IdempotencyKey: "worker-telemetry-failure",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "feedback-v1",
			TypedPayload:  &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{Type: "up"}},
		},
		ExpectedSeq:   &expectedSeq,
		SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := service.jobStore.ClaimJob(context.Background(), "worker-telemetry", time.Now())
	if err != nil || !ok {
		t.Fatalf("ClaimJob ok=%v error=%v", ok, err)
	}
	if err := service.processJob(context.Background(), claimed); err != nil {
		t.Fatal(err)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(tracePath)
	if err != nil {
		t.Fatal(err)
	}
	records := readWorkerTraceRecords(t, content)
	if len(records) != 1 {
		t.Fatalf("job_stage record count = %d, want 1", len(records))
	}
	record := records[0]
	if record.Kind != "job_stage" || record.Status != "error" || record.Fields["job_status"] != "failed" ||
		record.Fields["stage"] != "committed" {
		t.Fatalf("failure trace = %+v", record)
	}
	if record.Fields["error_code"] != "version_conflict" {
		t.Fatalf("error_code = %#v, want version_conflict", record.Fields["error_code"])
	}
	service.telemetryState.mu.Lock()
	_, timingRemains := service.telemetryState.jobStages[submitted.GetJobId()]
	service.telemetryState.mu.Unlock()
	if timingRemains {
		t.Fatal("failed job retained stage timing state")
	}
	metrics := workerMetrics(t, telemetry)
	if !strings.Contains(metrics, `qaq_job_stage_duration_seconds_count{service="qaq-worker",stage="committed",status_class="error"} 1`) {
		t.Fatalf("worker failure stage metric missing:\n%s", metrics)
	}
}

func newWorkerTestTelemetry(t *testing.T, path string) *observability.Telemetry {
	t.Helper()
	telemetry, err := observability.New(observability.Config{TraceJSONL: path, ServiceName: "qaq-worker"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	return telemetry
}

func readWorkerTraceRecords(t *testing.T, content []byte) []workerTraceRecord {
	t.Helper()
	scanner := bufio.NewScanner(bytes.NewReader(content))
	var records []workerTraceRecord
	for scanner.Scan() {
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		var record workerTraceRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

func workerMetrics(t *testing.T, telemetry *observability.Telemetry) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	telemetry.MetricsHandler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	if recorder.Code != 200 {
		t.Fatalf("metrics status = %d", recorder.Code)
	}
	return recorder.Body.String()
}
