// Package observability provides OTel-compatible tracing, Prometheus metrics,
// JSONL trace records, optional OTLP/HTTP export, and process health handlers.
package observability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// Config configures telemetry sinks.
type Config struct {
	OTelEndpoint   string
	OTelTimeoutMS  int
	TraceJSONL     string
	ServiceName    string
	ServiceVersion string
	Environment    string
}

// Telemetry owns the process telemetry sinks.
type Telemetry struct {
	logger      *slog.Logger
	tracer      trace.Tracer
	provider    trace.TracerProvider
	sdkProvider *sdktrace.TracerProvider

	serviceName    string
	serviceVersion string
	environment    string
	otelEndpoint   string
	metricService  string
	metrics        *metricsRegistry

	traceMu   sync.Mutex
	traceFile *os.File

	ready        atomic.Bool
	spansOK      atomic.Uint64
	spansError   atomic.Uint64
	exportErrors atomic.Uint64

	shutdownOnce sync.Once
	shutdownErr  error
}

// New opens the JSONL sink and initializes tracing, metrics, and readiness.
func New(config Config) (*Telemetry, error) {
	if strings.TrimSpace(config.TraceJSONL) == "" {
		return nil, fmt.Errorf("observability: trace_jsonl is required")
	}
	if config.OTelEndpoint != "" {
		parsed, err := url.Parse(config.OTelEndpoint)
		if err != nil {
			return nil, fmt.Errorf("observability: invalid otel_endpoint: %w", err)
		}
		if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
			return nil, fmt.Errorf("observability: otel_endpoint must be an absolute http(s) URL without user info or fragment")
		}
	}
	if config.OTelTimeoutMS <= 0 {
		config.OTelTimeoutMS = 10000
	}
	if config.ServiceName == "" {
		config.ServiceName = "qaqd"
	}
	if config.ServiceVersion == "" {
		config.ServiceVersion = BuildVersion()
	}
	if err := os.MkdirAll(filepath.Dir(config.TraceJSONL), 0o700); err != nil {
		return nil, fmt.Errorf("observability: create trace directory: %w", err)
	}
	file, err := os.OpenFile(config.TraceJSONL, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("observability: open trace JSONL: %w", err)
	}

	telemetry := &Telemetry{
		logger:         slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})),
		serviceName:    config.ServiceName,
		serviceVersion: config.ServiceVersion,
		environment:    config.Environment,
		otelEndpoint:   config.OTelEndpoint,
		metricService:  safeMetadataLabel(config.ServiceName),
		traceFile:      file,
	}
	telemetry.metrics = newMetricsRegistry(telemetry.metricService)
	telemetry.metrics.initialize()
	telemetry.ready.Store(true)

	jsonlProvider := &jsonlTracerProvider{telemetry: telemetry}
	telemetry.provider = jsonlProvider
	if config.OTelEndpoint != "" {
		sdkProvider, err := newSDKTracerProvider(config, telemetry)
		if err != nil {
			_ = file.Close()
			return nil, err
		}
		telemetry.sdkProvider = sdkProvider
		telemetry.provider = &compositeTracerProvider{jsonl: jsonlProvider, sdk: sdkProvider}
	}
	telemetry.tracer = telemetry.provider.Tracer("github.com/Yorha9e/qaq-arch/internal/observability")
	return telemetry, nil
}

// Shutdown marks the process unready, flushes the SDK provider, and closes JSONL.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t.shutdownOnce.Do(func() {
		t.ready.Store(false)
		var errs []error
		if t.sdkProvider != nil {
			errs = append(errs, t.sdkProvider.Shutdown(ctx))
		}
		t.traceMu.Lock()
		if t.traceFile != nil {
			errs = append(errs, t.traceFile.Close())
			t.traceFile = nil
		}
		t.traceMu.Unlock()
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
		}
		t.shutdownErr = errors.Join(errs...)
	})
	return t.shutdownErr
}

// BuildVersion returns the main module version, or dev for local builds.
func BuildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "dev"
	}
	return info.Main.Version
}

// Logger returns the structured process logger.
func (t *Telemetry) Logger() *slog.Logger {
	if t == nil || t.logger == nil {
		return slog.Default()
	}
	return t.logger
}

// Tracer returns the OTel trace API tracer backed by JSONL and, when configured,
// an OTLP/HTTP exporter. The SDK span is started first so both sinks share IDs.
func (t *Telemetry) Tracer() trace.Tracer {
	if t == nil || t.tracer == nil {
		return trace.NewNoopTracerProvider().Tracer("github.com/Yorha9e/qaq-arch/internal/observability")
	}
	return t.tracer
}

// Start creates a span in the configured sinks. A valid fields["trace_id"] is
// propagated through the observability context so asynchronous jobs can reuse it.
func (t *Telemetry) Start(ctx context.Context, name string, fields map[string]any) (context.Context, trace.Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	if t == nil {
		return ctx, trace.SpanFromContext(ctx)
	}
	if traceID, ok := fields["trace_id"].(string); ok {
		ctx = WithTraceID(ctx, traceID)
	}
	return t.Tracer().Start(ctx, name, trace.WithAttributes(attributesFromMap(fields)...))
}

// MetricsHandler serves Prometheus text exposition with bounded label values.
func (t *Telemetry) MetricsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if t == nil {
			http.Error(w, "telemetry unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		t.renderMetrics(w)
	})
}

// Trace creates and ends an OTel span and writes its JSONL trace record.
// Telemetry is best-effort: a sink or provider failure must not fail business work.
func (t *Telemetry) Trace(ctx context.Context, name string, fields map[string]any) {
	if t == nil {
		return
	}
	defer func() {
		if recover() != nil {
			t.Logger().Error("trace_failed", "error", "telemetry panic")
		}
	}()
	_, span := t.Start(ctx, name, fields)
	defer span.End()
	if errorCode := traceString(fields, "error_code"); errorCode != "" {
		span.SetStatus(codes.Error, errorCode)
	}
}

// HealthHandler serves liveness. A live process remains healthy while unready.
func (t *Telemetry) HealthHandler(w http.ResponseWriter, r *http.Request) {
	if t == nil {
		writeHealth(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	writeHealth(w, http.StatusOK, "ok")
}

// ReadyHandler serves readiness and fails after shutdown.
func (t *Telemetry) ReadyHandler(w http.ResponseWriter, r *http.Request) {
	if t == nil || !t.ready.Load() {
		writeHealth(w, http.StatusServiceUnavailable, "not_ready")
		return
	}
	writeHealth(w, http.StatusOK, "ready")
}

func writeHealth(w http.ResponseWriter, status int, state string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": state})
}

// TraceAttributes converts approved trace fields to OTel attributes. Sink-specific
// filtering remains in the JSONL writer and composite SDK span.
func TraceAttributes(fields map[string]any) []attribute.KeyValue {
	return attributesFromMap(fields)
}

func attributesFromMap(fields map[string]any) []attribute.KeyValue {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sortStrings(keys)
	attributes := make([]attribute.KeyValue, 0, len(keys))
	for _, key := range keys {
		if sensitiveField(key) {
			continue
		}
		value := fields[key]
		switch typed := value.(type) {
		case string:
			attributes = append(attributes, attribute.String(key, typed))
		case bool:
			attributes = append(attributes, attribute.Bool(key, typed))
		case int:
			attributes = append(attributes, attribute.Int(key, typed))
		case int8:
			attributes = append(attributes, attribute.Int64(key, int64(typed)))
		case int16:
			attributes = append(attributes, attribute.Int64(key, int64(typed)))
		case int32:
			attributes = append(attributes, attribute.Int64(key, int64(typed)))
		case int64:
			attributes = append(attributes, attribute.Int64(key, typed))
		case uint:
			attributes = append(attributes, attribute.Int64(key, int64(typed)))
		case uint8:
			attributes = append(attributes, attribute.Int64(key, int64(typed)))
		case uint16:
			attributes = append(attributes, attribute.Int64(key, int64(typed)))
		case uint32:
			attributes = append(attributes, attribute.Int64(key, int64(typed)))
		case uint64:
			if typed <= uint64(^uint(0)>>1) {
				attributes = append(attributes, attribute.Int64(key, int64(typed)))
			}
		case float32:
			attributes = append(attributes, attribute.Float64(key, float64(typed)))
		case float64:
			attributes = append(attributes, attribute.Float64(key, typed))
		case []string:
			attributes = append(attributes, attribute.StringSlice(key, typed))
		}
	}
	return attributes
}

func sensitiveField(key string) bool {
	normalized := strings.ToLower(strings.TrimSpace(key))
	switch normalized {
	case "exception.message", "error.message", "stacktrace":
		return true
	}
	for _, fragment := range []string{
		"query", "token", "prompt", "authorization", "password", "secret", "api_key", "apikey", "credential",
	} {
		if strings.Contains(normalized, fragment) {
			return true
		}
	}
	return false
}

func sortStrings(values []string) {
	for index := 1; index < len(values); index++ {
		for cursor := index; cursor > 0 && values[cursor] < values[cursor-1]; cursor-- {
			values[cursor], values[cursor-1] = values[cursor-1], values[cursor]
		}
	}
}
