package worker

import (
	"context"
	"errors"
	"regexp"
	"strings"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/protobuf/proto"
)

const maxOpsAuditEventLength = 128

var (
	opsAuditEventPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*(?:\.[a-z0-9_-]+)+$`)
	opsAuditActorPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
)

// RecordOpsAudit appends one operational event to the dedicated qaq-ops chain.
// It does not create jobs, outbox rows, or business tenant writes.
func (s *Service) RecordOpsAudit(ctx context.Context, req *workerv1.RecordOpsAuditRequest) (*workerv1.RecordOpsAuditResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "RecordOpsAudit request is required")
	}

	requestCtx := req.GetContext()
	if requestCtx != nil && strings.TrimSpace(requestCtx.GetActorOrServiceIdentity()) == "" && strings.TrimSpace(req.GetActor()) != "" {
		requestCtx = proto.Clone(requestCtx).(*commonv1.RequestContext)
		requestCtx.ActorOrServiceIdentity = req.GetActor()
	}
	requestCtx, err := s.normalizeRequestContext(ctx, requestCtx, req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	if err := authorizeOpsAuditService(ctx, requestCtx.GetRequestId()); err != nil {
		return nil, err
	}
	if !validOpsAuditEvent(req.GetEvent()) {
		return nil, apierr.New(apierr.CodeBadRequest, "event is invalid").WithRequestID(requestCtx.GetRequestId())
	}

	actor := req.GetActor()
	if actor == "" {
		actor = requestCtx.GetActorOrServiceIdentity()
	}

	var details map[string]any
	if req.GetDetails() != nil {
		details = req.GetDetails().AsMap()
	}
	if err := s.appendOpsAudit(ctx, actor, requestCtx.GetRequestId(), req.GetEvent(), details); err != nil {
		return nil, mapOpsAuditError(err, requestCtx.GetRequestId())
	}
	return &workerv1.RecordOpsAuditResponse{SchemaVersion: serviceSchemaVersion}, nil
}

func (s *Service) appendOpsAudit(ctx context.Context, actor, requestID, event string, details map[string]any) error {
	if !opsAuditActorPattern.MatchString(actor) {
		return apierr.New(apierr.CodeBadRequest, "actor is invalid").WithRequestID(requestID)
	}
	serviceIdentity, ok := transport.ServiceIdentityFromContext(ctx)
	if !ok || strings.TrimSpace(serviceIdentity) == "" {
		return apierr.New(apierr.CodeUnauthorized, "ops audit service identity is required").WithRequestID(requestID)
	}
	auditDetails := make(map[string]any, len(details)+1)
	for key, value := range details {
		auditDetails[key] = value
	}
	auditDetails["service_identity"] = serviceIdentity

	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := store.AppendOpsEventTx(ctx, tx, event, actor, requestID, auditDetails); err != nil {
		return err
	}
	return tx.Commit()
}

func mapOpsAuditError(err error, requestID string) error {
	if err == nil {
		return nil
	}
	var known *apierr.Error
	if errors.As(err, &known) {
		return known.WithRequestID(requestID)
	}
	return apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(requestID)
}

func authorizeOpsAuditService(ctx context.Context, requestID string) error {
	identity, ok := transport.ServiceIdentityFromContext(ctx)
	if !ok {
		return apierr.New(apierr.CodeUnauthorized, "ops audit service identity is required").WithRequestID(requestID)
	}
	switch identity {
	case transport.ServiceQAQD:
		return nil
	default:
		return apierr.New(apierr.CodeForbidden, "ops audit service identity is not allowed").WithRequestID(requestID)
	}
}

func validOpsAuditEvent(event string) bool {
	if len(event) > maxOpsAuditEventLength || !opsAuditEventPattern.MatchString(event) {
		return false
	}
	if strings.HasPrefix(event, "knowledge_profile.") && len(event) > len("knowledge_profile.") {
		return true
	}
	switch event {
	case "config.reload_requested", "config.reload_applied", "config.reload_failed":
		return true
	default:
		return false
	}
}
