package observability

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

func TestOTLPCollectorReceivesSpanWithMatchingJSONLIDs(t *testing.T) {
	requests := make(chan []byte, 4)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case requests <- body:
		default:
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	path := filepath.Join(t.TempDir(), "traces.jsonl")
	telemetry, err := New(Config{
		TraceJSONL:     path,
		OTelEndpoint:   collector.URL,
		OTelTimeoutMS:  1000,
		ServiceName:    "qaqd-test",
		ServiceVersion: "v-test",
		Environment:    "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	traceID := strings.Repeat("a", 32)
	_, span := telemetry.Start(context.Background(), "otlp_span", map[string]any{
		"trace_id":    traceID,
		"request_id":  "req-otel",
		"operation":   "search",
		"k":           3,
		"query":       "query-secret",
		"token":       "token-secret",
		"not_allowed": "not-allowed-secret",
	})
	span.AddEvent("custom", trace.WithAttributes(
		attribute.String("event_not_allowed", "event-not-allowed-secret"),
		attribute.String("query", "event-query-secret"),
	))
	span.RecordError(errors.New("exception-raw-secret"))
	span.End()
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	var body []byte
	select {
	case body = <-requests:
	case <-time.After(5 * time.Second):
		t.Fatal("OTLP collector did not receive a span")
	}
	if len(body) == 0 {
		t.Fatal("OTLP collector received an empty request")
	}
	for _, want := range []string{"service.name", "qaqd-test", "service.version", "v-test", "deployment.environment", "test"} {
		if !bytes.Contains(body, []byte(want)) {
			t.Fatalf("OTLP request does not contain %q", want)
		}
	}
	for _, secret := range []string{"query-secret", "token-secret", "not-allowed-secret", "event-not-allowed-secret", "event-query-secret", "exception-raw-secret", "exception.message", "not_allowed", "event_not_allowed"} {
		if bytes.Contains(body, []byte(secret)) {
			t.Fatalf("OTLP request contains disallowed value %q", secret)
		}
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record jsonlTraceRecord
	if err := json.Unmarshal(bytes.TrimSpace(content), &record); err != nil {
		t.Fatal(err)
	}
	if record.TraceID != traceID || record.SpanID == "" || record.Status != "error" {
		t.Fatalf("unexpected JSONL record: %+v", record)
	}
	traceBytes, err := hex.DecodeString(record.TraceID)
	if err != nil {
		t.Fatal(err)
	}
	spanBytes, err := hex.DecodeString(record.SpanID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, traceBytes) || !bytes.Contains(body, spanBytes) {
		t.Fatal("OTLP and JSONL trace_id/span_id do not match")
	}
}

func TestExporterFailureDoesNotBreakTraceOrJSONL(t *testing.T) {
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer collector.Close()

	path := filepath.Join(t.TempDir(), "traces.jsonl")
	telemetry, err := New(Config{TraceJSONL: path, OTelEndpoint: collector.URL, OTelTimeoutMS: 1000, ServiceName: "qaqd"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	var logs lockedBuffer
	telemetry.logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))

	telemetry.Trace(context.Background(), "export_failure", map[string]any{"request_id": "req-failure", "operation": "search"})
	if err := telemetry.sdkProvider.ForceFlush(context.Background()); err == nil {
		t.Fatal("expected exporter failure from ForceFlush")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if telemetry.exportErrors.Load() > 0 && strings.Contains(logs.String(), "trace_export_failed") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if telemetry.exportErrors.Load() == 0 {
		t.Fatal("export failure was not counted")
	}
	if !strings.Contains(logs.String(), "trace_export_failed") {
		t.Fatal("export failure was not logged")
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), `"kind":"export_failure"`) || !strings.Contains(string(content), `"request_id":"req-failure"`) {
		t.Fatalf("JSONL trace was not preserved: %s", content)
	}
	metrics := httptest.NewRecorder()
	telemetry.MetricsHandler().ServeHTTP(metrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(metrics.Body.String(), "qaq_trace_export_errors_total") {
		t.Fatal("export error metric is missing")
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.String()
}
