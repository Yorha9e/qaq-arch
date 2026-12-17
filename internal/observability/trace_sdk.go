package observability

import (
	"context"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const instrumentationName = "github.com/Yorha9e/qaq-arch/internal/observability"

type traceIDContextKey struct{}

// WithTraceID returns a context that asks the SDK ID generator to reuse traceID
// when it is a valid 32-character hexadecimal OpenTelemetry trace ID.
func WithTraceID(ctx context.Context, traceID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, traceIDContextKey{}, strings.TrimSpace(traceID))
}

type traceIDGenerator struct{}

func (traceIDGenerator) NewIDs(ctx context.Context) (trace.TraceID, trace.SpanID) {
	if traceID, ok := configuredTraceIDFromContext(ctx); ok {
		return traceID, newSpanID("")
	}
	return newTraceID(""), newSpanID("")
}

func (traceIDGenerator) NewSpanID(ctx context.Context, traceID trace.TraceID) trace.SpanID {
	return newSpanID("")
}

func configuredTraceIDFromContext(ctx context.Context) (trace.TraceID, bool) {
	if ctx == nil {
		return trace.TraceID{}, false
	}
	value, _ := ctx.Value(traceIDContextKey{}).(string)
	if len(value) != 32 {
		return trace.TraceID{}, false
	}
	var id trace.TraceID
	if _, err := hex.Decode(id[:], []byte(value)); err != nil || !id.IsValid() {
		return trace.TraceID{}, false
	}
	return id, true
}

func newSDKTracerProvider(config Config, telemetry *Telemetry) (*sdktrace.TracerProvider, error) {
	timeout := time.Duration(config.OTelTimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	exporter, err := otlptracehttp.New(
		context.Background(),
		otlptracehttp.WithEndpointURL(config.OTelEndpoint),
		otlptracehttp.WithTimeout(timeout),
		otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}),
	)
	if err != nil {
		return nil, err
	}
	return sdktrace.NewTracerProvider(
		sdktrace.WithResource(resource.NewSchemaless(
			attribute.String("service.name", config.ServiceName),
			attribute.String("service.version", config.ServiceVersion),
			attribute.String("deployment.environment", config.Environment),
		)),
		sdktrace.WithIDGenerator(traceIDGenerator{}),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithBatcher(&countingTraceExporter{exporter: exporter, telemetry: telemetry}),
	), nil
}

type countingTraceExporter struct {
	exporter  sdktrace.SpanExporter
	telemetry *Telemetry
}

func (e *countingTraceExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	err := e.exporter.ExportSpans(ctx, spans)
	if err != nil {
		e.telemetry.exportErrors.Add(1)
		e.telemetry.Logger().Error("trace_export_failed", "error", err.Error())
	}
	return err
}

func (e *countingTraceExporter) Shutdown(ctx context.Context) error {
	return e.exporter.Shutdown(ctx)
}

type compositeTracerProvider struct {
	trace.TracerProvider
	jsonl *jsonlTracerProvider
	sdk   trace.TracerProvider
}

func (p *compositeTracerProvider) Tracer(name string, options ...trace.TracerOption) trace.Tracer {
	return &compositeTracer{
		jsonl:    &jsonlTracer{telemetry: p.jsonl.telemetry, provider: p.jsonl, name: name},
		sdk:      p.sdk.Tracer(name, options...),
		provider: p,
	}
}

type compositeTracer struct {
	trace.Tracer
	jsonl    *jsonlTracer
	sdk      trace.Tracer
	provider trace.TracerProvider
}

func (t *compositeTracer) Start(ctx context.Context, spanName string, options ...trace.SpanStartOption) (context.Context, trace.Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	config := trace.NewSpanStartConfig(options...)
	sdkCtx, sdkSpan := t.sdk.Start(ctx, spanName, sdkSpanStartOptions(options...)...)
	parent := trace.SpanContextFromContext(ctx)
	if config.NewRoot() {
		parent = trace.SpanContext{}
	}
	jsonlSpan := t.jsonl.startWithSpanContext(spanName, sdkSpan.SpanContext(), parent, options...)
	span := &compositeSpan{jsonl: jsonlSpan, sdk: sdkSpan, provider: t.provider}
	return trace.ContextWithSpan(sdkCtx, span), span
}

func sdkSpanStartOptions(options ...trace.SpanStartOption) []trace.SpanStartOption {
	config := trace.NewSpanStartConfig(options...)
	filtered := make([]trace.SpanStartOption, 0, 5)
	if !config.Timestamp().IsZero() {
		filtered = append(filtered, trace.WithTimestamp(config.Timestamp()))
	}
	if config.NewRoot() {
		filtered = append(filtered, trace.WithNewRoot())
	}
	if config.SpanKind() != trace.SpanKindUnspecified {
		filtered = append(filtered, trace.WithSpanKind(config.SpanKind()))
	}
	if links := filteredTraceLinks(config.Links()); len(links) > 0 {
		filtered = append(filtered, trace.WithLinks(links...))
	}
	if attributes := filteredTraceAttributes(config.Attributes()); len(attributes) > 0 {
		filtered = append(filtered, trace.WithAttributes(attributes...))
	}
	return filtered
}

func filteredTraceAttributes(attributes []attribute.KeyValue) []attribute.KeyValue {
	filtered := make([]attribute.KeyValue, 0, len(attributes))
	for _, kv := range attributes {
		if sensitiveField(string(kv.Key)) || !allowedTraceField(string(kv.Key)) {
			continue
		}
		filtered = append(filtered, kv)
	}
	sort.Slice(filtered, func(i, j int) bool { return filtered[i].Key < filtered[j].Key })
	return filtered
}

func filteredTraceLinks(links []trace.Link) []trace.Link {
	filtered := make([]trace.Link, 0, len(links))
	for _, link := range links {
		link.Attributes = filteredTraceAttributes(link.Attributes)
		filtered = append(filtered, link)
	}
	return filtered
}

func filteredEventOptions(options []trace.EventOption) []trace.EventOption {
	config := trace.NewEventConfig(options...)
	filtered := make([]trace.EventOption, 0, 2)
	if !config.Timestamp().IsZero() {
		filtered = append(filtered, trace.WithTimestamp(config.Timestamp()))
	}
	if attributes := filteredTraceAttributes(config.Attributes()); len(attributes) > 0 {
		filtered = append(filtered, trace.WithAttributes(attributes...))
	}
	return filtered
}

type compositeSpan struct {
	trace.Span
	jsonl    *jsonlSpan
	sdk      trace.Span
	provider trace.TracerProvider
}

func (s *compositeSpan) End(options ...trace.SpanEndOption) {
	if s == nil {
		return
	}
	defer s.sdk.End(options...)
	s.jsonl.End(options...)
}

func (s *compositeSpan) AddEvent(name string, options ...trace.EventOption) {
	if s == nil {
		return
	}
	filtered := filteredEventOptions(options)
	s.jsonl.AddEvent(name, filtered...)
	s.sdk.AddEvent(name, filtered...)
}

func (s *compositeSpan) AddLink(link trace.Link) {
	if s == nil {
		return
	}
	filtered := filteredTraceLinks([]trace.Link{link})
	s.jsonl.AddLink(filtered[0])
	s.sdk.AddLink(filtered[0])
}

func (s *compositeSpan) IsRecording() bool {
	return s != nil && (s.jsonl.IsRecording() || s.sdk.IsRecording())
}

func (s *compositeSpan) RecordError(err error, options ...trace.EventOption) {
	if s == nil || err == nil {
		return
	}
	config := trace.NewEventConfig(options...)
	eventOptions := []trace.EventOption{trace.WithAttributes(attribute.String("exception.type", "error"))}
	if !config.Timestamp().IsZero() {
		eventOptions = append(eventOptions, trace.WithTimestamp(config.Timestamp()))
	}
	s.AddEvent("exception", eventOptions...)
	s.SetStatus(codes.Error, "error")
}

func (s *compositeSpan) SpanContext() trace.SpanContext {
	if s == nil {
		return trace.SpanContext{}
	}
	return s.jsonl.SpanContext()
}

func (s *compositeSpan) SetName(name string) {
	if s == nil {
		return
	}
	s.jsonl.SetName(name)
	s.sdk.SetName(name)
}

func (s *compositeSpan) SetAttributes(attributes ...attribute.KeyValue) {
	if s == nil {
		return
	}
	s.jsonl.SetAttributes(attributes...)
	s.sdk.SetAttributes(filteredTraceAttributes(attributes)...)
}

func (s *compositeSpan) SetStatus(code codes.Code, description string) {
	if s == nil {
		return
	}
	s.jsonl.SetStatus(code, description)
	s.sdk.SetStatus(code, description)
}

func (s *compositeSpan) TracerProvider() trace.TracerProvider {
	if s == nil {
		return trace.NewNoopTracerProvider()
	}
	return s.provider
}
