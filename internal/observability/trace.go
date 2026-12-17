package observability

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type jsonlTracerProvider struct {
	trace.TracerProvider
	telemetry *Telemetry
}

func (p *jsonlTracerProvider) Tracer(name string, options ...trace.TracerOption) trace.Tracer {
	return &jsonlTracer{telemetry: p.telemetry, provider: p, name: name}
}

type jsonlTracer struct {
	trace.Tracer
	telemetry *Telemetry
	provider  trace.TracerProvider
	name      string
}

func (t *jsonlTracer) Start(ctx context.Context, spanName string, options ...trace.SpanStartOption) (context.Context, trace.Span) {
	config := trace.NewSpanStartConfig(options...)
	parent := trace.SpanContextFromContext(ctx)
	if config.NewRoot() {
		parent = trace.SpanContext{}
	}

	traceID := parent.TraceID()
	if !traceID.IsValid() {
		traceID = newTraceID(spanName)
		if configured, ok := configuredTraceID(config.Attributes()); ok {
			traceID = configured
		}
	}
	spanID := newSpanID(spanName)
	spanContext := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.TraceFlags(1),
	})
	if parent.IsValid() {
		spanContext = trace.NewSpanContext(trace.SpanContextConfig{
			TraceID:    traceID,
			SpanID:     spanID,
			TraceFlags: trace.TraceFlags(1),
			TraceState: parent.TraceState(),
		})
	}

	span := t.startWithSpanContext(spanName, spanContext, parent, options...)
	return trace.ContextWithSpan(ctx, span), span
}

func (t *jsonlTracer) startWithSpanContext(spanName string, spanContext trace.SpanContext, parent trace.SpanContext, options ...trace.SpanStartOption) *jsonlSpan {
	config := trace.NewSpanStartConfig(options...)
	startTime := config.Timestamp()
	if startTime.IsZero() {
		startTime = time.Now()
	}
	span := &jsonlSpan{
		telemetry:   t.telemetry,
		provider:    t.provider,
		name:        spanName,
		scope:       t.name,
		spanContext: spanContext,
		parent:      parent,
		startTime:   startTime,
		attributes:  make(map[string]any),
	}
	for _, kv := range config.Attributes() {
		key := string(kv.Key)
		if !sensitiveField(key) {
			span.attributes[key] = kv.Value.AsInterface()
		}
	}
	return span
}

type jsonlSpan struct {
	trace.Span
	telemetry   *Telemetry
	provider    trace.TracerProvider
	name        string
	scope       string
	spanContext trace.SpanContext
	parent      trace.SpanContext
	startTime   time.Time

	mu         sync.Mutex
	attributes map[string]any
	status     codes.Code
	statusText string
	ended      bool
	endTime    time.Time
}

func (s *jsonlSpan) End(options ...trace.SpanEndOption) {
	if s == nil {
		return
	}
	config := trace.NewSpanEndConfig(options...)
	endTime := config.Timestamp()
	if endTime.IsZero() {
		endTime = time.Now()
	}
	if !endTime.After(s.startTime) {
		endTime = s.startTime.Add(time.Nanosecond)
	}

	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	s.endTime = endTime
	name := s.name
	attributes := cloneTraceMap(s.attributes)
	status := s.status
	statusText := s.statusText
	s.mu.Unlock()

	if status == codes.Error {
		s.telemetry.spansError.Add(1)
	} else {
		s.telemetry.spansOK.Add(1)
	}
	if err := s.telemetry.writeRecord(s, name, attributes, status, statusText, endTime); err != nil {
		s.telemetry.logger.Error("write_trace", "error", err.Error())
	}
}

// AddEvent is intentionally a no-op for the JSONL sink. The v1 JSONL record
// contract stores status and fields only; the OTLP sink receives events.
func (s *jsonlSpan) AddEvent(name string, options ...trace.EventOption) {}

// AddLink is intentionally a no-op for the JSONL sink. The v1 JSONL record
// contract stores status and fields only; the OTLP sink receives links.
func (s *jsonlSpan) AddLink(link trace.Link) {}

func (s *jsonlSpan) IsRecording() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.ended
}

func (s *jsonlSpan) RecordError(err error, options ...trace.EventOption) {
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

func (s *jsonlSpan) SpanContext() trace.SpanContext {
	return s.spanContext
}

func (s *jsonlSpan) SetName(name string) {
	s.mu.Lock()
	if !s.ended {
		s.name = name
	}
	s.mu.Unlock()
}

func (s *jsonlSpan) SetAttributes(attributes ...attribute.KeyValue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	for _, kv := range attributes {
		key := string(kv.Key)
		if key == "trace_id" {
			continue
		}
		if !sensitiveField(key) {
			s.attributes[key] = kv.Value.AsInterface()
		}
	}
}

func (s *jsonlSpan) SetStatus(code codes.Code, description string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || statusRank(code) < statusRank(s.status) {
		return
	}
	s.status = code
	s.statusText = description
}

func (s *jsonlSpan) TracerProvider() trace.TracerProvider {
	return s.provider
}

type jsonlTraceRecord struct {
	SchemaVersion string         `json:"schema_version"`
	TS            int64          `json:"ts"`
	Kind          string         `json:"kind"`
	TraceID       string         `json:"trace_id"`
	RequestID     string         `json:"request_id,omitempty"`
	TenantID      string         `json:"tenant_id,omitempty"`
	ProjectID     string         `json:"project_id,omitempty"`
	Actor         string         `json:"actor_or_service_identity,omitempty"`
	Service       string         `json:"service"`
	SpanID        string         `json:"span_id,omitempty"`
	ParentSpanID  string         `json:"parent_span_id,omitempty"`
	Status        string         `json:"status"`
	Fields        map[string]any `json:"fields"`
}

func (t *Telemetry) writeRecord(span *jsonlSpan, name string, attributes map[string]any, status codes.Code, _ string, endTime time.Time) error {
	record := jsonlTraceRecord{
		SchemaVersion: "1",
		TS:            endTime.UnixMilli(),
		Kind:          name,
		TraceID:       span.spanContext.TraceID().String(),
		RequestID:     traceString(attributes, "request_id"),
		TenantID:      traceString(attributes, "tenant_id"),
		ProjectID:     traceString(attributes, "project_id"),
		Actor:         traceString(attributes, "actor_or_service_identity"),
		Service:       t.serviceName,
		SpanID:        span.spanContext.SpanID().String(),
		Status:        "ok",
		Fields:        make(map[string]any),
	}
	if span.parent.IsValid() {
		record.ParentSpanID = span.parent.SpanID().String()
	}
	if status == codes.Error {
		record.Status = "error"
	}
	record.Fields["duration_ms"] = float64(endTime.Sub(span.startTime)) / float64(time.Millisecond)
	for key, value := range attributes {
		if !allowedTraceField(key) || sensitiveField(key) {
			continue
		}
		if text, ok := value.(string); ok && text == "" && key != "error_code" {
			continue
		}
		record.Fields[key] = value
	}

	t.traceMu.Lock()
	defer t.traceMu.Unlock()
	if t.traceFile == nil {
		return fmt.Errorf("trace sink is closed")
	}
	return json.NewEncoder(t.traceFile).Encode(record)
}

var allowedTraceFields = map[string]struct{}{
	"request_id": {}, "client_trace_id": {},
	"tenant_id": {}, "project_id": {}, "actor_or_service_identity": {},
	"http_status": {}, "error_code": {}, "operation": {}, "stage": {}, "duration_ms": {},
	"old_mode": {}, "new_mode": {}, "config_path": {},
	"old_config_hash": {}, "new_config_hash": {}, "source": {},
	"job_id": {}, "upload_id": {}, "file_id": {}, "job_type": {}, "job_status": {},
	"fact_seq": {}, "resolve_state": {}, "attempts": {}, "backlog": {}, "k": {},
	"pool_size": {}, "folded": {}, "embedding_model": {}, "embedding_dimension": {},
	"embedding_cache_hit": {}, "index_version": {}, "snapshot_fact_seq": {},
	"policy_id": {}, "policy_version": {}, "config_hash": {}, "knowledge_profile_id": {},
	"knowledge_profile_version": {}, "knowledge_config_hash": {}, "old_knowledge_profile_id": {},
	"old_knowledge_profile_version": {}, "old_knowledge_config_hash": {}, "new_knowledge_profile_id": {},
	"new_knowledge_profile_version": {}, "new_knowledge_config_hash": {},
	"retained_knowledge_profile_version": {}, "inline_chars": {}, "fetched_chars": {},
	"text_truncated": {}, "bytes_in": {}, "bytes_out": {}, "retry_after_seconds": {},
	"evidence_ids": {}, "citation_ids": {}, "exception.type": {},
}

func allowedTraceField(key string) bool {
	_, ok := allowedTraceFields[key]
	return ok
}

func traceString(values map[string]any, key string) string {
	value, _ := values[key].(string)
	return value
}

func cloneTraceMap(values map[string]any) map[string]any {
	clone := make(map[string]any, len(values))
	for key, value := range values {
		clone[key] = value
	}
	return clone
}

func statusRank(code codes.Code) int {
	switch code {
	case codes.Error:
		return 2
	case codes.Ok:
		return 1
	default:
		return 0
	}
}

var fallbackSpanCounter atomic.Uint64

func configuredTraceID(attributes []attribute.KeyValue) (trace.TraceID, bool) {
	for _, kv := range attributes {
		if kv.Key != attribute.Key("trace_id") {
			continue
		}
		value := kv.Value.AsString()
		if len(value) != 32 {
			return trace.TraceID{}, false
		}
		var id trace.TraceID
		if _, err := hex.Decode(id[:], []byte(value)); err != nil || !id.IsValid() {
			return trace.TraceID{}, false
		}
		return id, true
	}
	return trace.TraceID{}, false
}

func newTraceID(name string) trace.TraceID {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		digest := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d", name, time.Now().UnixNano(), fallbackSpanCounter.Add(1))))
		copy(id[:], digest[:16])
	}
	return trace.TraceID(id)
}

func newSpanID(name string) trace.SpanID {
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		digest := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d", name, time.Now().UnixNano(), fallbackSpanCounter.Add(1))))
		copy(id[:], digest[:8])
	}
	return trace.SpanID(id)
}
