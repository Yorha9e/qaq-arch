package observability

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

func TestStatusRankPreventsErrorDowngrade(t *testing.T) {
	span := &jsonlSpan{}
	span.SetStatus(codes.Error, "error")
	span.SetStatus(codes.Ok, "")
	if span.status != codes.Error {
		t.Fatal("Ok downgraded an Error status")
	}

	span = &jsonlSpan{}
	span.SetStatus(codes.Ok, "")
	span.SetStatus(codes.Error, "error")
	if span.status != codes.Error {
		t.Fatal("Error did not replace Ok status")
	}
}

func TestTraceIDGeneratorReusesContextTraceID(t *testing.T) {
	want := strings.Repeat("b", 32)
	traceID, spanID := (traceIDGenerator{}).NewIDs(WithTraceID(context.Background(), want))
	if traceID.String() != want || !spanID.IsValid() {
		t.Fatalf("generated IDs = %s/%s, want %s/valid", traceID, spanID, want)
	}

	traceID, spanID = (traceIDGenerator{}).NewIDs(WithTraceID(context.Background(), "not-a-trace-id"))
	if !traceID.IsValid() || !spanID.IsValid() {
		t.Fatal("invalid configured trace ID produced invalid generated IDs")
	}
}

func TestShutdownRespectsCanceledContextAndClosesJSONL(t *testing.T) {
	telemetry, err := New(Config{TraceJSONL: filepath.Join(t.TempDir(), "traces.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := telemetry.Shutdown(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown error = %v, want context.Canceled", err)
	}

	ready := httptest.NewRecorder()
	telemetry.ReadyHandler(ready, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if ready.Code != http.StatusServiceUnavailable {
		t.Fatalf("ready after shutdown = %d", ready.Code)
	}
	health := httptest.NewRecorder()
	telemetry.HealthHandler(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if health.Code != http.StatusOK {
		t.Fatalf("health after shutdown = %d", health.Code)
	}
	telemetry.Trace(context.Background(), "after_shutdown", map[string]any{"request_id": "req-closed"})
}

func TestNilTelemetryAndBuildVersion(t *testing.T) {
	if version := BuildVersion(); version == "" || version == "(devel)" {
		t.Fatalf("BuildVersion = %q", version)
	}
	var telemetry *Telemetry
	if telemetry.Logger() == nil || telemetry.Tracer() == nil {
		t.Fatal("nil telemetry returned a nil logger or tracer")
	}
	ctx, span := telemetry.Start(nil, "nil", nil)
	if ctx == nil || span == nil {
		t.Fatal("nil telemetry Start returned nil values")
	}
	span.End()
	telemetry.Trace(nil, "nil", nil)
	telemetry.ObserveHTTP("search", http.MethodGet, "2xx", 0)
	telemetry.ObserveGRPC("Search", "OK", 0)
	telemetry.ObserveJobStage("embed", "ok", 0)
	telemetry.SetJobsBacklog(0)
	telemetry.SetJobsClaimable(0)
	telemetry.SetWALBytes(0)
	telemetry.SetStorageBytes("sqlite", 0)
	telemetry.SetRecallEngineCache(0, 0)
	telemetry.SetEmbeddingTokens(0, 0)
	if err := telemetry.Shutdown(nil); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	telemetry.MetricsHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil metrics status = %d", recorder.Code)
	}
}

func TestJSONLStatusRankErrorWins(t *testing.T) {
	telemetry, err := New(Config{TraceJSONL: filepath.Join(t.TempDir(), "traces.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	_, span := telemetry.Tracer().Start(context.Background(), "status")
	span.SetStatus(codes.Error, "error")
	span.SetStatus(codes.Ok, "")
	span.End()
	if telemetry.spansError.Load() != 1 || telemetry.spansOK.Load() != 0 {
		t.Fatalf("span status counters = ok:%d error:%d", telemetry.spansOK.Load(), telemetry.spansError.Load())
	}
	_ = telemetry.Shutdown(context.Background())
}

var _ trace.Span = (*compositeSpan)(nil)
var _ trace.Tracer = (*compositeTracer)(nil)
var _ trace.TracerProvider = (*compositeTracerProvider)(nil)
