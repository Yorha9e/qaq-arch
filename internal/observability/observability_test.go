package observability

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

func TestTraceJSONLAndOTelContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "traces.jsonl")
	telemetry, err := New(Config{TraceJSONL: path, ServiceName: "qaqd"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	parentContext, parent := telemetry.Tracer().Start(context.Background(), "request_start")
	_, child := telemetry.Tracer().Start(parentContext, "index_search")
	if !child.SpanContext().IsValid() || child.SpanContext().TraceID() != parent.SpanContext().TraceID() {
		t.Fatal("child span did not inherit a valid OTel trace context")
	}
	child.SetAttributes(attribute.String("policy_id", "default"), attribute.Int("k", 3))
	child.SetStatus(codes.Ok, "")
	child.End()
	parent.End()

	telemetry.Trace(context.Background(), "retrieve", map[string]any{
		"request_id":                "req-1",
		"tenant_id":                 "internal",
		"query":                     "secret-query",
		"query_text":                "secret-query-text",
		"token":                     "secret-token",
		"k":                         5,
		"policy_id":                 "default",
		"actor_or_service_identity": "user-1",
	})

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(content)
	for _, secret := range []string{"secret-query", "secret-query-text", "secret-token"} {
		if strings.Contains(text, secret) {
			t.Fatalf("trace JSONL contains sensitive value %q", secret)
		}
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) != 3 {
		t.Fatalf("trace line count = %d, want 3", len(lines))
	}
	var record jsonlTraceRecord
	if err := json.Unmarshal([]byte(lines[2]), &record); err != nil {
		t.Fatal(err)
	}
	if record.Kind != "retrieve" || record.TraceID == "" || record.RequestID != "req-1" || record.Fields["k"] != float64(5) {
		t.Fatalf("unexpected trace record: %+v", record)
	}
}

func TestMetricsHealthAndReady(t *testing.T) {
	path := filepath.Join(t.TempDir(), "traces.jsonl")
	telemetry, err := New(Config{TraceJSONL: path, ServiceName: "qaq-index", ServiceVersion: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	telemetry.Trace(context.Background(), "fetch_evidence", map[string]any{"query": "never-a-label"})

	metrics := httptest.NewRecorder()
	telemetry.MetricsHandler().ServeHTTP(metrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if metrics.Code != http.StatusOK || !strings.Contains(metrics.Body.String(), "qaq_trace_spans_total") {
		t.Fatalf("unexpected metrics response: %d %s", metrics.Code, metrics.Body.String())
	}
	if strings.Contains(metrics.Body.String(), "never-a-label") || strings.Contains(metrics.Body.String(), "query=") {
		t.Fatal("raw query leaked into metrics")
	}

	health := httptest.NewRecorder()
	telemetry.HealthHandler(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if health.Code != http.StatusOK {
		t.Fatalf("health status = %d", health.Code)
	}
	ready := httptest.NewRecorder()
	telemetry.ReadyHandler(ready, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if ready.Code != http.StatusOK {
		t.Fatalf("ready status = %d", ready.Code)
	}

	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	ready = httptest.NewRecorder()
	telemetry.ReadyHandler(ready, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if ready.Code != http.StatusServiceUnavailable {
		t.Fatalf("ready after shutdown = %d", ready.Code)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("second shutdown = %v", err)
	}
}

func TestNewRejectsInvalidSink(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("empty trace path was accepted")
	}
	if _, err := New(Config{TraceJSONL: filepath.Join(t.TempDir(), "trace.jsonl"), OTelEndpoint: "file:///tmp/otel"}); err == nil {
		t.Fatal("invalid OTel endpoint was accepted")
	}
}

func TestTraceCorrelationAndAuditFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "traces.jsonl")
	telemetry, err := New(Config{TraceJSONL: path, ServiceName: "qaqd"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	traceID := strings.Repeat("1", 32)
	telemetry.Trace(context.Background(), "migration_reload", map[string]any{
		"request_id":                "req-audit",
		"trace_id":                  traceID,
		"tenant_id":                 "tenant-a",
		"project_id":                "project-a",
		"actor_or_service_identity": "user-a",
		"operation":                 "migration_reload",
		"old_mode":                  "legacy",
		"new_mode":                  "new",
		"config_path":               "/tmp/qaqd.toml",
		"http_status":               http.StatusBadRequest,
		"error_code":                "bad_request",
		"knowledge_profile_id":      "engineering_v1",
		"knowledge_profile_version": "1.0.0",
		"knowledge_config_hash":     "profile-config-a",
	})
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record jsonlTraceRecord
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(content))), &record); err != nil {
		t.Fatal(err)
	}
	if record.TraceID != traceID || record.RequestID != "req-audit" || record.TenantID != "tenant-a" || record.ProjectID != "project-a" || record.Actor != "user-a" {
		t.Fatalf("correlation fields = %+v", record)
	}
	for key, want := range map[string]any{
		"operation": "migration_reload", "old_mode": "legacy", "new_mode": "new",
		"config_path": "/tmp/qaqd.toml", "http_status": float64(http.StatusBadRequest), "error_code": "bad_request",
		"knowledge_profile_id": "engineering_v1", "knowledge_profile_version": "1.0.0",
		"knowledge_config_hash": "profile-config-a",
	} {
		if got := record.Fields[key]; got != want {
			t.Fatalf("field %s = %#v, want %#v", key, got, want)
		}
	}
	if record.Status != "error" {
		t.Fatalf("status = %q, want error", record.Status)
	}
}

func TestTraceFiltersSensitiveFieldVariantsAndSurvivesClosedSink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "traces.jsonl")
	telemetry, err := New(Config{TraceJSONL: path, ServiceName: "qaqd"})
	if err != nil {
		t.Fatal(err)
	}
	telemetry.Trace(context.Background(), "redaction", map[string]any{
		"raw_query":      "raw-query-secret",
		"query_text":     "query-text-secret",
		"page_token":     "page-token-secret",
		"prompt_text":    "prompt-text-secret",
		"authorization":  "authorization-secret",
		"api_key":        "api-key-secret",
		"safe_operation": "search",
	})
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(content)
	for _, secret := range []string{"raw-query-secret", "query-text-secret", "page-token-secret", "prompt-text-secret", "authorization-secret", "api-key-secret"} {
		if strings.Contains(text, secret) {
			t.Fatalf("trace JSONL contains sensitive value %q", secret)
		}
	}

	// A closed sink is a telemetry failure, not a business failure.
	telemetry.Trace(context.Background(), "after_shutdown", map[string]any{"request_id": "req-closed"})
}
