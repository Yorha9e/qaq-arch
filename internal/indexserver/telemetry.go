package indexserver

import (
	"context"
	"errors"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/observability"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type indexTrace struct {
	telemetry *observability.Telemetry
	span      trace.Span
	fields    map[string]any
}

func (s *Service) startIndexTrace(ctx context.Context, kind string, requestContext *commonv1.RequestContext) (context.Context, *indexTrace) {
	if s == nil || s.telemetry == nil {
		return ctx, nil
	}
	fields := indexRequestTraceFields(ctx, requestContext)
	ctx, span := s.telemetry.Start(ctx, kind, fields)
	return ctx, &indexTrace{telemetry: s.telemetry, span: span, fields: fields}
}

func (t *indexTrace) finish(err error, responseFields map[string]any) {
	if t == nil || t.telemetry == nil || t.span == nil {
		return
	}
	defer func() {
		if recover() != nil {
			t.telemetry.Logger().Error("index_trace_failed", "error", "telemetry panic")
		}
	}()
	for key, value := range responseFields {
		t.fields[key] = value
	}
	if err != nil {
		errorCode := indexTraceErrorCode(err)
		t.fields["error_code"] = errorCode
		t.span.SetStatus(codes.Error, errorCode)
	}
	t.span.SetAttributes(observability.TraceAttributes(t.fields)...)
	t.span.End()
}

func indexRequestTraceFields(ctx context.Context, requestContext *commonv1.RequestContext) map[string]any {
	fields := map[string]any{
		"request_id":                transport.RequestIDFromContext(ctx),
		"trace_id":                  transport.TraceIDFromContext(ctx),
		"tenant_id":                 "",
		"project_id":                "",
		"actor_or_service_identity": "",
		"policy_id":                 "",
		"policy_version":            "",
		"config_hash":               "",
		"knowledge_profile_id":      "",
		"knowledge_profile_version": "",
		"knowledge_config_hash":     "",
	}
	if requestContext != nil {
		if value := requestContext.GetRequestId(); value != "" {
			fields["request_id"] = value
		}
		if value := requestContext.GetTraceId(); value != "" {
			fields["trace_id"] = value
		}
		fields["tenant_id"] = requestContext.GetTenantId()
		fields["project_id"] = requestContext.GetProjectId()
		fields["actor_or_service_identity"] = requestContext.GetActorOrServiceIdentity()
		fields["policy_id"] = requestContext.GetPolicyId()
		fields["policy_version"] = requestContext.GetPolicyVersion()
		fields["config_hash"] = requestContext.GetConfigHash()
		fields["knowledge_profile_id"] = requestContext.GetKnowledgeProfileId()
		fields["knowledge_profile_version"] = requestContext.GetKnowledgeProfileVersion()
		fields["knowledge_config_hash"] = requestContext.GetKnowledgeConfigHash()
	}
	if fields["actor_or_service_identity"] == "" {
		if identity, ok := transport.ServiceIdentityFromContext(ctx); ok {
			fields["actor_or_service_identity"] = identity
		}
	}
	return fields
}

func searchTraceFields(response *indexv1.SearchResponse) map[string]any {
	if response == nil {
		return nil
	}
	return map[string]any{
		"index_version":     response.GetIndexVersion(),
		"snapshot_fact_seq": response.GetSnapshotFactSeq(),
		"pool_size":         response.GetPoolSize(),
		"folded":            response.GetFolded(),
	}
}

func fetchEvidenceTraceFields(response *indexv1.FetchEvidenceResponse) map[string]any {
	if response == nil {
		return nil
	}
	return map[string]any{"index_version": response.GetIndexVersion()}
}

func fetchDocumentTraceFields(response *indexv1.FetchDocumentResponse) map[string]any {
	if response == nil {
		return nil
	}
	return map[string]any{"index_version": response.GetIndexVersion()}
}

func getSnapshotTraceFields(response *indexv1.GetSnapshotResponse) map[string]any {
	if response == nil {
		return nil
	}
	fields := snapshotTraceFields(response.GetActive())
	for key, value := range snapshotTraceFields(response.GetStatus()) {
		fields[key] = value
	}
	return fields
}

func activateSnapshotTraceFields(response *indexv1.ActivateSnapshotResponse) map[string]any {
	if response == nil {
		return nil
	}
	return snapshotTraceFields(response.GetStatus())
}

func snapshotTraceFields(status *indexv1.SnapshotStatus) map[string]any {
	fields := make(map[string]any)
	if status == nil || status.GetManifest() == nil {
		return fields
	}
	fields["index_version"] = status.GetManifest().GetIndexVersion()
	fields["snapshot_fact_seq"] = status.GetManifest().GetFactSeq()
	return fields
}

func indexTraceErrorCode(err error) string {
	var known *apierr.Error
	if errors.As(err, &known) && known != nil && known.Code != "" {
		return string(known.Code)
	}
	return string(apierr.CodeInternal)
}

type recallCacheStats interface {
	CacheStats() (hits, misses uint64)
}

func (s *Service) observeRecallCache() {
	if s == nil || s.telemetry == nil {
		return
	}
	defer func() {
		if recover() != nil {
			s.telemetry.Logger().Error("index_cache_metrics_failed", "error", "telemetry panic")
		}
	}()
	backend, ok := s.backend.(recallCacheStats)
	if !ok {
		return
	}
	hits, misses := backend.CacheStats()
	s.telemetry.SetRecallEngineCache(hits, misses)
}
