package qaqd

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
	"github.com/Yorha9e/qaq-arch/internal/policy"
	"github.com/Yorha9e/qaq-arch/internal/transport"
)

const (
	configReloadRequested = "config.reload_requested"
	configReloadApplied   = "config.reload_applied"
	configReloadFailed    = "config.reload_failed"
)

type configDocumentView struct {
	SchemaVersion string `json:"schema_version"`
	ConfigHash    string `json:"config_hash"`
	PolicyID      string `json:"policy_id"`
	PolicyVersion string `json:"policy_version"`
	ContentType   string `json:"content_type"`
	Content       string `json:"content"`
}

type configValidateRequest struct {
	SchemaVersion string `json:"schema_version"`
	ContentType   string `json:"content_type"`
	Content       string `json:"content"`
}

type configValidationResult struct {
	Valid      bool                `json:"valid"`
	Errors     []config.FieldError `json:"errors"`
	ConfigHash *string             `json:"config_hash"`
}

type configReloadRequest struct {
	SchemaVersion      string `json:"schema_version"`
	ExpectedConfigHash string `json:"expected_config_hash"`
	ContentType        string `json:"content_type"`
	Content            string `json:"content"`
}

type configReloadResult struct {
	SchemaVersion string    `json:"schema_version"`
	PolicyID      string    `json:"policy_id"`
	PolicyVersion string    `json:"policy_version"`
	ConfigHash    string    `json:"config_hash"`
	ReloadedAt    time.Time `json:"reloaded_at"`
}

type configStateSnapshot struct {
	deployment *config.Config
	content    []byte
	hash       string
	reloadedAt time.Time
}

type preparedConfig struct {
	deployment       *config.Config
	content          []byte
	hash             string
	policy           PolicyLoader
	profile          kprofile.Provider
	defaultProfileID string
}

type configCandidateError struct {
	errors []config.FieldError
}

func (e *configCandidateError) Error() string {
	return fmt.Sprintf("config candidate is invalid: %+v", e.errors)
}

func (s *Server) policyLoader() PolicyLoader {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	return s.policy
}

func (s *Server) profileProvider() kprofile.Provider {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	return s.profile
}

func (s *Server) profileDirectory() string {
	if s == nil {
		return ""
	}
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	return s.profileDir
}

func (s *Server) deploymentConfig() *config.Config {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	return s.activeConfig
}

func (s *Server) configState() configStateSnapshot {
	if s == nil {
		return configStateSnapshot{}
	}
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	return configStateSnapshot{
		deployment: s.activeConfig,
		content:    append([]byte(nil), s.configContent...),
		hash:       s.configHash,
		reloadedAt: s.reloadedAt,
	}
}

func (s *Server) prepareConfigCandidate(ctx context.Context, content []byte) (*preparedConfig, error) {
	if s == nil {
		return nil, apierr.New(apierr.CodeInternal, "qaqd server is nil")
	}
	if err := config.ValidateAdminContent(content); err != nil {
		return nil, &configCandidateError{errors: []config.FieldError{{Field: "$", Code: "invalid_config", Message: err.Error()}}}
	}
	candidate, err := config.Parse(content)
	if err != nil {
		return nil, &configCandidateError{errors: []config.FieldError{{Field: "$", Code: "invalid_config", Message: err.Error()}}}
	}
	active := s.deploymentConfig()
	if active == nil {
		return nil, apierr.New(apierr.CodeInternal, "active deployment configuration is not configured")
	}
	if fieldErrors := config.ValidateReload(active, candidate); len(fieldErrors) > 0 {
		return nil, &configCandidateError{errors: fieldErrors}
	}
	policyLoader, profileProvider, defaultProfileID, err := s.prepareProfileProviders(ctx, candidate)
	if err != nil {
		return nil, err
	}
	hash, err := config.Hash(candidate)
	if err != nil {
		return nil, apierr.New(apierr.CodeInternal, "config hash could not be computed")
	}
	return &preparedConfig{
		deployment:       candidate,
		content:          append([]byte(nil), content...),
		hash:             hash,
		policy:           policyLoader,
		profile:          profileProvider,
		defaultProfileID: defaultProfileID,
	}, nil
}

func (s *Server) prepareProfileProviders(ctx context.Context, deployment *config.Config) (PolicyLoader, kprofile.Provider, string, error) {
	policyLoader, err := policy.NewLoader(policy.LoaderConfig{
		Dir:             deployment.Policy.ProfileDir,
		DefaultProfile:  deployment.Policy.DefaultProfile,
		TenantProfiles:  deployment.Policy.TenantProfiles,
		ProjectProfiles: deployment.Policy.ProjectProfiles,
	})
	if err != nil {
		return nil, nil, "", &configCandidateError{errors: []config.FieldError{{Field: "policy", Code: "invalid_provider", Message: err.Error()}}}
	}
	profileProvider, err := kprofile.NewFileProvider(kprofile.FileConfig{
		Dir:             deployment.KnowledgeProfile.ProfileDir,
		DefaultProfile:  deployment.KnowledgeProfile.DefaultProfile,
		TenantProfiles:  deployment.KnowledgeProfile.TenantProfiles,
		ProjectProfiles: deployment.KnowledgeProfile.ProjectProfiles,
	})
	if err != nil {
		return nil, nil, "", &configCandidateError{errors: []config.FieldError{{Field: "knowledge_profile", Code: "invalid_provider", Message: err.Error()}}}
	}
	defaultProfileID := deployment.KnowledgeProfile.DefaultProfile
	if defaultProfileID == "" {
		defaultProfileID = defaultKnowledgeProfileID
	}
	if !profileIDPattern.MatchString(defaultProfileID) {
		return nil, nil, "", &configCandidateError{errors: []config.FieldError{{Field: "knowledge_profile.default_profile", Code: "invalid_profile", Message: "invalid default knowledge profile ID"}}}
	}
	snapshot, err := profileProvider.Load(ctx, "internal", "", defaultProfileID)
	if err != nil {
		return nil, nil, "", &configCandidateError{errors: []config.FieldError{{Field: "knowledge_profile", Code: "invalid_provider", Message: err.Error()}}}
	}
	if snapshot == nil || snapshot.ProfileID != defaultProfileID || snapshot.TenantID != "internal" || snapshot.ProjectID != "" {
		return nil, nil, "", &configCandidateError{errors: []config.FieldError{{Field: "knowledge_profile", Code: "invalid_provider", Message: "default knowledge profile snapshot identity mismatch"}}}
	}
	return policyLoader, profileProvider, defaultProfileID, nil
}

func (s *Server) reloadProfileProvidersLocked(ctx context.Context) error {
	deployment := s.deploymentConfig()
	if deployment == nil {
		return apierr.New(apierr.CodeInternal, "active deployment configuration is not configured")
	}
	policyLoader, profileProvider, defaultProfileID, err := s.prepareProfileProviders(ctx, deployment)
	if err != nil {
		return err
	}
	s.runtimeMu.Lock()
	s.policy = policyLoader
	s.profile = profileProvider
	s.profileDir = deployment.KnowledgeProfile.ProfileDir
	s.DefaultProfileID = defaultProfileID
	s.runtimeMu.Unlock()
	return nil
}

func (s *Server) installPreparedConfig(prepared *preparedConfig) {
	if s == nil || prepared == nil {
		return
	}
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	s.policy = prepared.policy
	s.profile = prepared.profile
	s.profileDir = prepared.deployment.KnowledgeProfile.ProfileDir
	s.DefaultProfileID = prepared.defaultProfileID
	s.activeConfig = prepared.deployment
	s.configContent = append([]byte(nil), prepared.content...)
	s.configHash = prepared.hash
	s.reloadedAt = time.Now().UTC()
	s.migration.Store(prepared.deployment.Migration)
}

func (s *Server) reloadConfigFromDiskLocked(ctx context.Context) error {
	if s == nil {
		return apierr.New(apierr.CodeInternal, "qaqd server is nil")
	}
	s.runtimeMu.RLock()
	path := s.configPath
	s.runtimeMu.RUnlock()
	if path == "" {
		return apierr.New(apierr.CodeInternal, "config path is not configured")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return apierr.New(apierr.CodeInternal, "config file could not be read")
	}
	prepared, err := s.prepareConfigCandidate(ctx, content)
	if err != nil {
		return err
	}
	oldHash := s.configState().hash
	s.installPreparedConfig(prepared)
	if s.telemetry != nil {
		s.telemetry.Trace(ctx, "config_reload", map[string]any{
			"operation":       "config_reload",
			"old_config_hash": oldHash,
			"new_config_hash": prepared.hash,
			"source":          "sighup",
		})
	}
	return nil
}

// ReloadConfigFromDisk reloads hot-reloadable deployment sections from disk.
// It is the SIGHUP path and intentionally records only JSONL/OTel trace.
func (s *Server) ReloadConfigFromDisk(ctx context.Context) error {
	if s == nil {
		return apierr.New(apierr.CodeInternal, "qaqd server is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.profileReload.Lock()
	defer s.profileReload.Unlock()
	return s.reloadConfigFromDiskLocked(ctx)
}

func requireConfigAllAccess(ctx context.Context) error {
	claims, ok := transport.ClaimsFromContext(ctx)
	if !ok {
		return apierr.New(apierr.CodeUnauthorized, "authenticated claims are required")
	}
	if !claims.AllAccess {
		return apierr.New(apierr.CodeForbidden, "AllAccess is required for deployment configuration administration")
	}
	return nil
}

func (s *Server) configPolicyIdentity(ctx context.Context, loader PolicyLoader) (string, string, error) {
	if loader == nil {
		return "", "", apierr.New(apierr.CodeInternal, "policy loader is not configured")
	}
	snapshot, err := loader.Resolve(ctx, "internal", "", "")
	if err != nil {
		return "", "", apierr.New(apierr.CodeInternal, "policy snapshot could not be resolved")
	}
	if snapshot == nil || snapshot.PolicyID == "" || snapshot.PolicyVersion == "" {
		return "", "", apierr.New(apierr.CodeInternal, "policy snapshot identity is incomplete")
	}
	return snapshot.PolicyID, snapshot.PolicyVersion, nil
}

func (s *Server) handleAdminGetConfig(w http.ResponseWriter, r *http.Request) {
	if err := requireConfigAllAccess(r.Context()); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	state := s.configState()
	if state.deployment == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "active deployment configuration is not configured"))
		return
	}
	policyID, policyVersion, err := s.configPolicyIdentity(r.Context(), s.policyLoader())
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	writeJSON(w, http.StatusOK, configDocumentView{
		SchemaVersion: SchemaVersion,
		ConfigHash:    state.hash,
		PolicyID:      policyID,
		PolicyVersion: policyVersion,
		ContentType:   "application/toml",
		Content:       string(config.RedactAdminContent(state.content)),
	})
}

func (s *Server) handleAdminValidateConfig(w http.ResponseWriter, r *http.Request) {
	if err := requireConfigAllAccess(r.Context()); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	var input configValidateRequest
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
	prepared, err := s.prepareConfigCandidate(r.Context(), []byte(input.Content))
	if err != nil {
		var candidateErr *configCandidateError
		if errors.As(err, &candidateErr) {
			writeJSON(w, http.StatusOK, configValidationResult{Valid: false, Errors: candidateErr.errors, ConfigHash: nil})
			return
		}
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	hash := prepared.hash
	writeJSON(w, http.StatusOK, configValidationResult{Valid: true, Errors: []config.FieldError{}, ConfigHash: &hash})
}

func (s *Server) handleAdminReloadConfig(w http.ResponseWriter, r *http.Request) {
	if err := requireConfigAllAccess(r.Context()); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	var input configReloadRequest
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
	mediaType, _, err := mime.ParseMediaType(input.ContentType)
	if err != nil || mediaType != "application/toml" {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "content_type must be application/toml"))
		return
	}
	prepared, err := s.prepareConfigCandidate(r.Context(), []byte(input.Content))
	if err != nil {
		var candidateErr *configCandidateError
		if errors.As(err, &candidateErr) {
			apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeValidationFailed, "configuration validation failed").
				WithDetail("errors", candidateErr.errors))
			return
		}
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}

	s.profileReload.Lock()
	defer s.profileReload.Unlock()

	oldState := s.configState()
	if oldState.deployment == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "active deployment configuration is not configured"))
		return
	}
	if oldState.hash != input.ExpectedConfigHash {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeConflict, "config_hash does not match expected_config_hash").
			WithDetail("expected_config_hash", input.ExpectedConfigHash).
			WithDetail("current_config_hash", oldState.hash))
		return
	}
	s.runtimeMu.RLock()
	path := s.configPath
	s.runtimeMu.RUnlock()
	if path == "" {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "config path is not configured"))
		return
	}

	requestedDetails := map[string]any{
		"old_config_hash": oldState.hash,
		"new_config_hash": prepared.hash,
	}
	oldPolicyID, oldPolicyVersion, _ := s.configPolicyIdentity(r.Context(), s.policyLoader())
	newPolicyID, newPolicyVersion, _ := s.configPolicyIdentity(r.Context(), prepared.policy)
	requestedDetails["old_policy_id"] = oldPolicyID
	requestedDetails["old_policy_version"] = oldPolicyVersion
	requestedDetails["new_policy_id"] = newPolicyID
	requestedDetails["new_policy_version"] = newPolicyVersion
	if err := s.recordOpsAudit(r.Context(), configReloadRequested, requestedDetails); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := config.WriteFileAtomic(path, prepared.content); err != nil {
		_ = s.recordOpsAudit(r.Context(), configReloadFailed, map[string]any{
			"old_config_hash": oldState.hash,
			"new_config_hash": prepared.hash,
			"error_code":      "config_persist_failed",
		})
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "configuration reload failed").
			WithDetail("error_code", "config_persist_failed"))
		return
	}

	s.installPreparedConfig(prepared)
	appliedDetails := make(map[string]any, len(requestedDetails))
	for key, value := range requestedDetails {
		appliedDetails[key] = value
	}
	if err := s.recordOpsAudit(r.Context(), configReloadApplied, appliedDetails); err != nil {
		_ = s.recordOpsAudit(r.Context(), configReloadFailed, map[string]any{
			"old_config_hash": oldState.hash,
			"new_config_hash": prepared.hash,
			"error_code":      "config_reload_audit_failed",
			"applied":         true,
		})
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeInternal, "configuration reload applied but audit recording failed").
			WithDetail("reload_applied", true).
			WithDetail("error_code", "config_reload_audit_failed"))
		return
	}
	writeJSON(w, http.StatusOK, configReloadResult{
		SchemaVersion: SchemaVersion,
		PolicyID:      newPolicyID,
		PolicyVersion: newPolicyVersion,
		ConfigHash:    prepared.hash,
		ReloadedAt:    s.configState().reloadedAt,
	})
}
