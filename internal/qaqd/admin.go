package qaqd

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/toml"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/protobuf/types/known/structpb"
)

const knowledgeProfileReloadAuditFailedCode = "knowledge_profile_reload_audit_failed"

type knowledgeProfileListItem struct {
	ProfileID      string `json:"profile_id"`
	ProfileVersion string `json:"profile_version"`
	ConfigHash     string `json:"config_hash"`
}

type knowledgeProfileListResponse struct {
	SchemaVersion string                     `json:"schema_version"`
	Profiles      []knowledgeProfileListItem `json:"profiles"`
}

type knowledgeProfileValidateRequest struct {
	SchemaVersion string `json:"schema_version"`
	ContentType   string `json:"content_type"`
	Content       string `json:"content"`
}

type knowledgeProfileValidationError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

type knowledgeProfileValidateResponse struct {
	Valid      bool                              `json:"valid"`
	Errors     []knowledgeProfileValidationError `json:"errors"`
	ConfigHash *string                           `json:"config_hash"`
}

type knowledgeProfileReloadRequest struct {
	SchemaVersion      string `json:"schema_version"`
	ExpectedConfigHash string `json:"expected_config_hash"`
	TenantID           string `json:"tenant_id,omitempty"`
	ProjectID          string `json:"project_id,omitempty"`
	ProfileID          string `json:"profile_id,omitempty"`
}

type adminRetryJobRequest struct {
	SchemaVersion string               `json:"schema_version"`
	Context       *requestContextInput `json:"context"`
	JobID         string               `json:"job_id"`
	Reason        string               `json:"reason"`
}

// AdminHandler returns the authenticated administrative API. The listener must
// still be loopback-only; authentication and scope checks are independent of
// that transport restriction.
func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/admin/config", s.requireAdminScope("admin:read", s.handleAdminGetConfig))
	mux.HandleFunc("POST /v1/admin/config/validate", s.requireAdminScope("admin:write", s.handleAdminValidateConfig))
	mux.HandleFunc("POST /v1/admin/config/reload", s.requireAdminScope("admin:write", s.handleAdminReloadConfig))
	mux.HandleFunc("GET /v1/admin/snapshot", s.requireAdminScope("admin:read", s.handleAdminGetSnapshot))
	mux.HandleFunc("POST /v1/admin/snapshot/rollback", s.requireAdminScope("admin:write", s.handleAdminRollbackSnapshot))
	mux.HandleFunc("GET /v1/admin/knowledge-profile", s.requireAdminScope("admin:read", s.handleAdminListKnowledgeProfiles))
	mux.HandleFunc("POST /v1/admin/knowledge-profile/validate", s.requireAdminScope("admin:write", s.handleAdminValidateKnowledgeProfile))
	mux.HandleFunc("GET /v1/admin/knowledge-profile/status", s.requireAdminScope("admin:read", s.handleAdminKnowledgeProfileStatus))
	mux.HandleFunc("POST /v1/admin/knowledge-profile/reload", s.requireAdminScope("admin:write", s.handleAdminReloadKnowledgeProfile))
	mux.HandleFunc("GET /v1/admin/jobs/{job_id}", s.requireAdminScope("admin:read", s.handleAdminGetJob))
	mux.HandleFunc("POST /v1/admin/jobs/{job_id}/retry", s.requireAdminScope("admin:write", s.handleAdminRetryJob))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeNotFound, "route not found"))
	})
	return transport.RequestContextMiddleware(transport.RecoveryMiddleware(s.logger)(
		transport.BearerAuthMiddleware(s.authenticator)(mux),
	))
}

func (s *Server) requireAdminScope(scope string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		claims, ok := transport.ClaimsFromContext(r.Context())
		if !ok {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeUnauthorized, "authenticated claims are required"))
			return
		}
		if !claims.HasScope(scope) {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeForbidden, "administrative scope required: "+scope))
			return
		}
		next(w, r)
	}
}

func resolveAdminKnowledgeProfileScope(ctx context.Context, requestedTenant, projectID string) (string, error) {
	claims, ok := transport.ClaimsFromContext(ctx)
	if !ok {
		return "", apierr.New(apierr.CodeUnauthorized, "authenticated claims are required")
	}
	tenantID := strings.TrimSpace(requestedTenant)
	if claims.AllAccess {
		if tenantID == "" {
			tenantID = "internal"
		}
	} else {
		if strings.TrimSpace(claims.TenantID) == "" {
			return "", apierr.New(apierr.CodeForbidden, "authenticated identity has no tenant")
		}
		if tenantID == "" {
			tenantID = claims.TenantID
		}
		if tenantID != claims.TenantID {
			return "", apierr.New(apierr.CodeForbidden, "tenant access denied")
		}
	}
	if projectID != "" && !claims.CanSee("project:"+projectID, projectID) {
		return "", apierr.New(apierr.CodeForbidden, "project access denied")
	}
	return tenantID, nil
}

func (s *Server) handleAdminListKnowledgeProfiles(w http.ResponseWriter, r *http.Request) {
	profiles := make([]knowledgeProfileListItem, 0)
	provider := s.profileProvider()
	if lister, ok := provider.(kprofile.ProfileLister); ok {
		snapshots, err := lister.List(r.Context())
		if err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "knowledge profiles could not be listed"))
			return
		}
		for _, snapshot := range snapshots {
			profiles = append(profiles, knowledgeProfileListItem{
				ProfileID:      snapshot.ProfileID,
				ProfileVersion: snapshot.ProfileVersion,
				ConfigHash:     snapshot.ConfigHash,
			})
		}
	} else {
		profileDir := s.profileDirectory()
		if strings.TrimSpace(profileDir) == "" {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "knowledge profile directory is not configured"))
			return
		}
		entries, err := os.ReadDir(profileDir)
		if err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "knowledge profiles could not be listed"))
			return
		}
		for _, entry := range entries {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".toml" {
				continue
			}
			snapshot, err := kprofile.CompileFile(filepath.Join(profileDir, entry.Name()))
			if err != nil {
				apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "knowledge profile compilation failed"))
				return
			}
			profiles = append(profiles, knowledgeProfileListItem{
				ProfileID:      snapshot.ProfileID,
				ProfileVersion: snapshot.ProfileVersion,
				ConfigHash:     snapshot.ConfigHash,
			})
		}
	}
	sort.Slice(profiles, func(i, j int) bool {
		if profiles[i].ProfileID != profiles[j].ProfileID {
			return profiles[i].ProfileID < profiles[j].ProfileID
		}
		if profiles[i].ProfileVersion != profiles[j].ProfileVersion {
			return profiles[i].ProfileVersion < profiles[j].ProfileVersion
		}
		return profiles[i].ConfigHash < profiles[j].ConfigHash
	})
	writeJSON(w, http.StatusOK, knowledgeProfileListResponse{
		SchemaVersion: SchemaVersion,
		Profiles:      profiles,
	})
}

func (s *Server) handleAdminValidateKnowledgeProfile(w http.ResponseWriter, r *http.Request) {
	var input knowledgeProfileValidateRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	mediaType, _, err := mime.ParseMediaType(input.ContentType)
	if err != nil || mediaType != "application/toml" {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "content_type must be application/toml"))
		return
	}

	snapshot, err := kprofile.Compile([]byte(input.Content))
	if err != nil {
		validationError := knowledgeProfileValidationError{Code: "invalid_profile", Message: err.Error()}
		var parseError *toml.Error
		if errors.As(err, &parseError) {
			validationError.Code = "invalid_toml"
			validationError.Line = parseError.Line
			if parseError.Message != "" {
				validationError.Message = parseError.Message
			}
		}
		writeJSON(w, http.StatusOK, knowledgeProfileValidateResponse{
			Valid:  false,
			Errors: []knowledgeProfileValidationError{validationError},
		})
		return
	}
	hash, err := kprofile.ConfigHash(snapshot)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "knowledge profile hash could not be computed"))
		return
	}
	writeJSON(w, http.StatusOK, knowledgeProfileValidateResponse{
		Valid:      true,
		Errors:     []knowledgeProfileValidationError{},
		ConfigHash: &hash,
	})
}

func (s *Server) handleAdminKnowledgeProfileStatus(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(r.URL.Query().Get("tenant"))
	projectID := strings.TrimSpace(r.URL.Query().Get("project"))
	profileID := strings.TrimSpace(r.URL.Query().Get("profile"))
	if tenantID != "" && !identifierPattern.MatchString(tenantID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid tenant"))
		return
	}
	if projectID != "" && !identifierPattern.MatchString(projectID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid project"))
		return
	}
	if !profileIDPattern.MatchString(profileID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "valid profile is required"))
		return
	}
	resolvedTenant, err := resolveAdminKnowledgeProfileScope(r.Context(), tenantID, projectID)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	tenantID = resolvedTenant
	if !identifierPattern.MatchString(tenantID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid tenant"))
		return
	}
	provider := s.profileProvider()
	if provider == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "knowledge profile provider is not configured"))
		return
	}
	snapshot, err := provider.Load(r.Context(), tenantID, projectID, profileID)
	if err != nil {
		if errors.Is(err, kprofile.ErrUnknownProfile) {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "unknown knowledge profile"))
			return
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			apierr.WriteHTTP(w, requestID(r.Context()), err)
			return
		}
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "knowledge profile could not be resolved"))
		return
	}
	if snapshot == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "knowledge profile provider returned an empty snapshot"))
		return
	}
	if snapshot.TenantID != tenantID || snapshot.ProjectID != projectID || snapshot.ProfileID != profileID {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "knowledge profile snapshot identity mismatch"))
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func (s *Server) handleAdminReloadKnowledgeProfile(w http.ResponseWriter, r *http.Request) {
	var input knowledgeProfileReloadRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if !sha256Pattern.MatchString(input.ExpectedConfigHash) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "valid expected_config_hash is required"))
		return
	}
	tenantID := strings.TrimSpace(input.TenantID)
	projectID := strings.TrimSpace(input.ProjectID)
	profileID := strings.TrimSpace(input.ProfileID)
	if profileID == "" {
		profileID = s.defaultProfileID()
	}
	if (tenantID != "" && !identifierPattern.MatchString(tenantID)) || (projectID != "" && !identifierPattern.MatchString(projectID)) || !profileIDPattern.MatchString(profileID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid knowledge profile selection"))
		return
	}
	resolvedTenant, err := resolveAdminKnowledgeProfileScope(r.Context(), tenantID, projectID)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	tenantID = resolvedTenant
	if !identifierPattern.MatchString(tenantID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid knowledge profile selection"))
		return
	}

	s.profileReload.Lock()
	defer s.profileReload.Unlock()

	oldSnapshot, err := s.loadKnowledgeProfileSnapshot(r.Context(), tenantID, projectID, profileID)
	if err != nil {
		if errors.Is(err, kprofile.ErrUnknownProfile) {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "unknown knowledge profile"))
			return
		}
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "current knowledge profile could not be loaded"))
		return
	}
	if oldSnapshot.ConfigHash != input.ExpectedConfigHash {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeConflict, "knowledge profile config_hash does not match expected_config_hash").
			WithDetail("expected_config_hash", input.ExpectedConfigHash).
			WithDetail("current_config_hash", oldSnapshot.ConfigHash))
		return
	}

	oldPolicyDetails := make(map[string]any)
	s.addPolicyAuditIdentity(r.Context(), oldPolicyDetails, "old_", tenantID, projectID)
	requestedDetails := knowledgeProfileAuditDetails(oldSnapshot, nil)
	requestedDetails["expected_config_hash"] = input.ExpectedConfigHash
	for key, value := range oldPolicyDetails {
		requestedDetails[key] = value
	}
	if err := s.recordOpsAudit(r.Context(), knowledgeProfileReloadRequested, requestedDetails); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}

	if err := s.reloadProfilesLocked(r.Context()); err != nil {
		failedDetails := knowledgeProfileAuditDetails(oldSnapshot, nil)
		failedDetails["expected_config_hash"] = input.ExpectedConfigHash
		errorCode := knowledgeProfileReloadFailedCode
		if errors.Is(err, errPolicyReload) {
			errorCode = knowledgeProfilePolicyReloadFailedCode
		}
		failedDetails["error_code"] = errorCode
		for key, value := range oldPolicyDetails {
			failedDetails[key] = value
		}
		_ = s.recordOpsAudit(r.Context(), knowledgeProfileReloadFailed, failedDetails)
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "knowledge profile reload failed").
			WithDetail("error_code", errorCode))
		return
	}

	newSnapshot, err := s.loadKnowledgeProfileSnapshot(r.Context(), tenantID, projectID, profileID)
	if err != nil {
		failedDetails := knowledgeProfileAuditDetails(oldSnapshot, nil)
		failedDetails["expected_config_hash"] = input.ExpectedConfigHash
		failedDetails["error_code"] = knowledgeProfileSnapshotLoadFailed
		_ = s.recordOpsAudit(r.Context(), knowledgeProfileReloadFailed, failedDetails)
		if errors.Is(err, kprofile.ErrUnknownProfile) {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "unknown knowledge profile"))
			return
		}
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "reloaded knowledge profile could not be loaded").
			WithDetail("error_code", knowledgeProfileSnapshotLoadFailed))
		return
	}

	appliedDetails := knowledgeProfileAuditDetails(oldSnapshot, newSnapshot)
	for key, value := range oldPolicyDetails {
		appliedDetails[key] = value
	}
	s.addPolicyAuditIdentity(r.Context(), appliedDetails, "new_", tenantID, projectID)
	if err := s.recordOpsAudit(r.Context(), knowledgeProfileReloadApplied, appliedDetails); err != nil {
		failedDetails := knowledgeProfileAuditDetails(oldSnapshot, newSnapshot)
		failedDetails["error_code"] = knowledgeProfileReloadAuditFailedCode
		for key, value := range oldPolicyDetails {
			failedDetails[key] = value
		}
		s.addPolicyAuditIdentity(r.Context(), failedDetails, "new_", tenantID, projectID)
		_ = s.recordOpsAudit(r.Context(), knowledgeProfileReloadFailed, failedDetails)
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "knowledge profile reload applied but audit recording failed").
			WithDetail("reload_applied", true).
			WithDetail("error_code", knowledgeProfileReloadAuditFailedCode))
		return
	}
	writeJSON(w, http.StatusOK, newSnapshot)
}

func (s *Server) handleAdminGetJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("job_id")
	if !identifierPattern.MatchString(jobID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid job_id"))
		return
	}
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
	requestContext := adminSnapshotRequestContext(r.Context(), tenantID, "", "")
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}
	response, err := s.worker.AdminGetJob(r.Context(), &workerv1.GetJobRequest{
		Context: requestContext, JobId: jobID, SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapWorkerError(err))
		return
	}
	if response == nil || response.Job == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty job response"))
		return
	}
	if response.Job.Context != nil && response.Job.Context.TenantId != requestContext.TenantId {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeForbidden, "job tenant mismatch"))
		return
	}
	setTraceJob(r.Context(), response.Job)
	view, err := makeJobStatusView(response.Job, requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleAdminRetryJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("job_id")
	if !identifierPattern.MatchString(jobID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid job_id"))
		return
	}
	var input adminRetryJobRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if input.JobID == "" {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "job_id is required"))
		return
	}
	if !identifierPattern.MatchString(input.JobID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid job_id"))
		return
	}
	if input.JobID != jobID {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeConflict, "body job_id does not match path"))
		return
	}
	if input.Context == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "context is required"))
		return
	}
	reason := strings.TrimSpace(input.Reason)
	if reason == "" || len(reason) > 1024 {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "reason must contain between 1 and 1024 characters"))
		return
	}
	requestContext, _, _, err := s.buildContextWithProfile(r.Context(), input.Context, "", "")
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}

	response, err := s.worker.RetryJob(r.Context(), &workerv1.RetryJobRequest{
		Context:       requestContext,
		JobId:         jobID,
		Reason:        reason,
		SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapWorkerError(err))
		return
	}
	if response == nil || response.Job == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty retry response"))
		return
	}
	if response.Job.Context != nil && response.Job.Context.TenantId != requestContext.TenantId {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeForbidden, "job tenant mismatch"))
		return
	}

	view, err := makeJobStatusView(response.Job, requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	writeJSON(w, http.StatusAccepted, view)
}

func (s *Server) recordOpsAudit(ctx context.Context, event string, details map[string]any) error {
	if s == nil || s.worker == nil {
		return apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured")
	}
	claims, ok := transport.ClaimsFromContext(ctx)
	if !ok {
		return apierr.New(apierr.CodeUnauthorized, "authenticated claims are required")
	}
	if strings.TrimSpace(claims.TenantID) == "" {
		return apierr.New(apierr.CodeForbidden, "authenticated identity has no tenant")
	}
	if details == nil {
		details = map[string]any{}
	}
	auditDetails, err := structpb.NewStruct(details)
	if err != nil {
		return apierr.New(apierr.CodeInternal, "audit details could not be encoded")
	}
	requestContext := &commonv1.RequestContext{
		TenantId:               claims.TenantID,
		ActorOrServiceIdentity: claims.Subject,
		RequestId:              transport.RequestIDFromContext(ctx),
		TraceId:                transport.TraceIDFromContext(ctx),
		SchemaVersion:          SchemaVersion,
	}
	response, err := s.worker.RecordOpsAudit(ctx, &workerv1.RecordOpsAuditRequest{
		Context:       requestContext,
		Event:         event,
		Actor:         claims.Subject,
		Details:       auditDetails,
		SchemaVersion: SchemaVersion,
	})
	if err != nil {
		return mapWorkerError(err)
	}
	if response == nil {
		return apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty audit response")
	}
	return nil
}

func knowledgeProfileAuditDetails(snapshots ...*kprofile.Snapshot) map[string]any {
	details := map[string]any{
		"tenant_id":                     "",
		"project_id":                    "",
		"profile_id":                    "",
		"old_knowledge_profile_id":      "",
		"old_knowledge_profile_version": "",
		"old_knowledge_config_hash":     "",
		"new_knowledge_profile_id":      "",
		"new_knowledge_profile_version": "",
		"new_knowledge_config_hash":     "",
	}
	for _, snapshot := range snapshots {
		if snapshot != nil {
			details["tenant_id"] = snapshot.TenantID
			details["project_id"] = snapshot.ProjectID
			details["profile_id"] = snapshot.ProfileID
			break
		}
	}
	if len(snapshots) > 0 && snapshots[0] != nil {
		details["old_knowledge_profile_id"] = snapshots[0].ProfileID
		details["old_knowledge_profile_version"] = snapshots[0].ProfileVersion
		details["old_knowledge_config_hash"] = snapshots[0].ConfigHash
	}
	if len(snapshots) > 1 && snapshots[1] != nil {
		details["new_knowledge_profile_id"] = snapshots[1].ProfileID
		details["new_knowledge_profile_version"] = snapshots[1].ProfileVersion
		details["new_knowledge_config_hash"] = snapshots[1].ConfigHash
	}
	return details
}

func (s *Server) addPolicyAuditIdentity(ctx context.Context, details map[string]any, prefix, tenantID, projectID string) {
	loader := s.policyLoader()
	if loader == nil {
		return
	}
	snapshot, err := loader.Resolve(ctx, tenantID, projectID, "")
	if err != nil || snapshot == nil {
		return
	}
	details[prefix+"policy_id"] = snapshot.PolicyID
	details[prefix+"policy_version"] = snapshot.PolicyVersion
	details[prefix+"config_hash"] = snapshot.ConfigHash
}
