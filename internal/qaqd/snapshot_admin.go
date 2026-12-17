package qaqd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
)

type snapshotStatusView struct {
	TenantID   string                      `json:"tenant_id"`
	Active     *indexv1.SnapshotManifest   `json:"active"`
	InProgress *indexv1.SnapshotManifest   `json:"in_progress"`
	History    []*indexv1.SnapshotManifest `json:"history"`
}

type snapshotRollbackRequest struct {
	SchemaVersion              string               `json:"schema_version"`
	Context                    *requestContextInput `json:"context"`
	TargetIndexVersion         string               `json:"target_index_version"`
	ExpectedActiveIndexVersion *string              `json:"expected_active_index_version,omitempty"`
	Reason                     string               `json:"reason,omitempty"`
}

func (s *Server) handleAdminGetSnapshot(w http.ResponseWriter, r *http.Request) {
	requestedTenant := strings.TrimSpace(r.URL.Query().Get("tenant"))
	if requestedTenant != "" && !identifierPattern.MatchString(requestedTenant) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid tenant"))
		return
	}
	tenantID, err := resolveAdminKnowledgeProfileScope(r.Context(), requestedTenant, "")
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if tenantID == store.OpsTenantID {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeForbidden, "tenant_id qaq-ops is reserved for operational audit"))
		return
	}
	if s.index == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index client is not configured"))
		return
	}
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}

	requestContext := adminSnapshotRequestContext(r.Context(), tenantID, "", "")
	indexResponse, err := s.index.GetSnapshot(r.Context(), &indexv1.GetSnapshotRequest{
		Context:       requestContext,
		SchemaVersion: SchemaVersion,
	})
	if err != nil {
		mapped := mapIndexError(err)
		var apiErr *apierr.Error
		if !errors.As(mapped, &apiErr) || apiErr.Code != apierr.CodeNotFound {
			apierr.WriteHTTP(w, requestID(r.Context()), mapped)
			return
		}
	}
	view := snapshotStatusView{
		TenantID:   tenantID,
		Active:     nil,
		InProgress: nil,
		History:    make([]*indexv1.SnapshotManifest, 0),
	}
	if indexResponse != nil && indexResponse.GetStatus() != nil && indexResponse.GetStatus().GetManifest() != nil {
		active := indexResponse.GetStatus().GetManifest()
		if active.GetTenantId() != tenantID {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeIndexUnavailable, "index returned a mismatched snapshot manifest"))
			return
		}
		view.Active = active
	}

	workerResponse, err := s.worker.ListSnapshotManifests(r.Context(), &workerv1.ListSnapshotManifestsRequest{
		Context:       requestContext,
		SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapWorkerError(err))
		return
	}
	if workerResponse == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty snapshot history response"))
		return
	}
	view.History = append(view.History, workerResponse.GetManifests()...)
	for _, manifest := range view.History {
		if manifest == nil || manifest.GetTenantId() != tenantID {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned a mismatched snapshot manifest"))
			return
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleAdminRollbackSnapshot(w http.ResponseWriter, r *http.Request) {
	var input snapshotRollbackRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if input.Context == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "context is required"))
		return
	}
	if !identifierPattern.MatchString(input.TargetIndexVersion) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid target_index_version"))
		return
	}
	if input.ExpectedActiveIndexVersion != nil && !identifierPattern.MatchString(*input.ExpectedActiveIndexVersion) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid expected_active_index_version"))
		return
	}
	reason := strings.TrimSpace(input.Reason)
	if reason == "" {
		reason = "admin snapshot rollback"
	}
	if len(reason) > 1024 {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "reason must contain at most 1024 characters"))
		return
	}
	tenantID, projectID, err := s.resolveAdminSnapshotScope(r.Context(), input.Context)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	requestContext, err := s.buildAdminSnapshotContext(r.Context(), tenantID, projectID, input.Context)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}

	keyMaterial, err := json.Marshal(struct {
		TenantID                   string  `json:"tenant_id"`
		TargetIndexVersion         string  `json:"target_index_version"`
		ExpectedActiveIndexVersion *string `json:"expected_active_index_version,omitempty"`
		Reason                     string  `json:"reason"`
	}{
		TenantID:                   tenantID,
		TargetIndexVersion:         input.TargetIndexVersion,
		ExpectedActiveIndexVersion: input.ExpectedActiveIndexVersion,
		Reason:                     reason,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "snapshot rollback idempotency key could not be encoded"))
		return
	}
	digest := sha256.Sum256(keyMaterial)
	idempotencyKey := "snapshot-rollback:" + hex.EncodeToString(digest[:])
	payload := &workerv1.SnapshotRollbackPayload{
		TargetIndexVersion:         input.TargetIndexVersion,
		ExpectedActiveIndexVersion: input.ExpectedActiveIndexVersion,
		Reason:                     reason,
	}
	response, err := s.worker.SubmitJob(r.Context(), &workerv1.SubmitJobRequest{
		Context:        requestContext,
		JobType:        workerv1.JobType_JOB_TYPE_SNAPSHOT_ROLLBACK,
		IdempotencyKey: idempotencyKey,
		Payload: &workerv1.JobPayload{
			SchemaVersion: "snapshot_rollback-v1",
			TypedPayload:  &workerv1.JobPayload_SnapshotRollback{SnapshotRollback: payload},
		},
		SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapWorkerError(err))
		return
	}
	if response == nil || response.GetJob() == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty snapshot rollback job"))
		return
	}
	if response.GetJob().GetContext() != nil && response.GetJob().GetContext().GetTenantId() != tenantID {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned a mismatched snapshot rollback job"))
		return
	}
	view, err := makeJobStatusView(response.GetJob(), requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	writeJSON(w, http.StatusAccepted, view)
}

func (s *Server) resolveAdminSnapshotScope(ctx context.Context, input *requestContextInput) (string, string, error) {
	requestedTenant := ""
	projectID := ""
	if input != nil {
		requestedTenant = strings.TrimSpace(input.TenantID)
		projectID = strings.TrimSpace(input.ProjectID)
	}
	if requestedTenant != "" && !identifierPattern.MatchString(requestedTenant) {
		return "", "", apierr.New(apierr.CodeBadRequest, "invalid tenant_id")
	}
	if projectID != "" && !identifierPattern.MatchString(projectID) {
		return "", "", apierr.New(apierr.CodeBadRequest, "invalid project_id")
	}
	tenantID, err := resolveAdminKnowledgeProfileScope(ctx, requestedTenant, projectID)
	if err != nil {
		return "", "", err
	}
	if tenantID == store.OpsTenantID {
		return "", "", apierr.New(apierr.CodeForbidden, "tenant_id qaq-ops is reserved for operational audit")
	}
	return tenantID, projectID, nil
}

func (s *Server) buildAdminSnapshotContext(ctx context.Context, tenantID, projectID string, input *requestContextInput) (*commonv1.RequestContext, error) {
	claims, ok := transport.ClaimsFromContext(ctx)
	if !ok {
		return nil, apierr.New(apierr.CodeUnauthorized, "authenticated claims are required")
	}
	policyID := ""
	profileID := s.defaultProfileID()
	if input != nil {
		policyID = strings.TrimSpace(input.PolicyID)
		if strings.TrimSpace(input.KnowledgeProfileID) != "" {
			profileID = strings.TrimSpace(input.KnowledgeProfileID)
		}
	}
	if policyID != "" && !policyIDPattern.MatchString(policyID) {
		return nil, apierr.New(apierr.CodeBadRequest, "invalid policy_id")
	}
	if !profileIDPattern.MatchString(profileID) {
		return nil, apierr.New(apierr.CodeBadRequest, "invalid knowledge_profile_id")
	}
	loader := s.policyLoader()
	if loader == nil {
		return nil, apierr.New(apierr.CodeInternal, "policy loader is not configured")
	}
	policySnapshot, err := loader.Resolve(ctx, tenantID, projectID, policyID)
	if err != nil {
		return nil, err
	}
	if policySnapshot == nil || policySnapshot.TenantID != tenantID || policySnapshot.ProjectID != projectID {
		return nil, apierr.New(apierr.CodeInternal, "policy snapshot context mismatch")
	}
	profileSnapshot, err := s.loadKnowledgeProfile(ctx, tenantID, projectID, profileID)
	if err != nil {
		return nil, err
	}
	return &commonv1.RequestContext{
		TenantId:                tenantID,
		ActorOrServiceIdentity:  claims.Subject,
		RequestId:               transport.RequestIDFromContext(ctx),
		TraceId:                 transport.TraceIDFromContext(ctx),
		PolicyId:                policySnapshot.PolicyID,
		PolicyVersion:           policySnapshot.PolicyVersion,
		ConfigHash:              policySnapshot.ConfigHash,
		ProjectId:               projectID,
		KnowledgeProfileId:      profileSnapshot.ProfileID,
		KnowledgeProfileVersion: profileSnapshot.ProfileVersion,
		KnowledgeConfigHash:     profileSnapshot.ConfigHash,
		SchemaVersion:           SchemaVersion,
	}, nil
}

func adminSnapshotRequestContext(ctx context.Context, tenantID, projectID, orgID string) *commonv1.RequestContext {
	claims, _ := transport.ClaimsFromContext(ctx)
	subject := claims.Subject
	return &commonv1.RequestContext{
		TenantId:               tenantID,
		ActorOrServiceIdentity: subject,
		RequestId:              transport.RequestIDFromContext(ctx),
		TraceId:                transport.TraceIDFromContext(ctx),
		ProjectId:              projectID,
		OrgId:                  orgID,
		SchemaVersion:          SchemaVersion,
	}
}
