package qaqd

import (
	"context"
	"errors"
	"fmt"

	"github.com/Yorha9e/qaq-arch/internal/kprofile"
)

var (
	errPolicyReload           = errors.New("qaqd: policy reload failed")
	errKnowledgeProfileReload = errors.New("qaqd: knowledge profile reload failed")
)

const (
	knowledgeProfileReloadOperation        = "knowledge_profile_reload"
	knowledgeProfileReloadRequested        = "knowledge_profile.reload_requested"
	knowledgeProfileReloadApplied          = "knowledge_profile.reload_applied"
	knowledgeProfileReloadFailed           = "knowledge_profile.reload_failed"
	knowledgeProfileSnapshotLoadFailed     = "knowledge_profile_snapshot_load_failed"
	knowledgeProfileReloadFailedCode       = "knowledge_profile_reload_failed"
	knowledgeProfilePolicyReloadFailedCode = "policy_reload_failed"
)

// ReloadProfiles reloads the policy and knowledge-profile providers and records
// best-effort JSONL/OTel audit traces. Profile reload is serialized so overlapping
// SIGHUP or administrative requests cannot interleave old/new snapshots.
func (s *Server) ReloadProfiles(ctx context.Context) error {
	if s == nil {
		return fmt.Errorf("qaqd: server is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.profileReload.Lock()
	defer s.profileReload.Unlock()
	return s.reloadProfilesLocked(ctx)
}

// reloadProfilesLocked reloads providers while the caller holds profileReload.
func (s *Server) reloadProfilesLocked(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	oldSnapshot, err := s.loadDefaultKnowledgeProfileSnapshot(ctx)
	if err != nil {
		s.traceKnowledgeProfileReload(ctx, knowledgeProfileReloadFailed, nil, nil, nil, knowledgeProfileSnapshotLoadFailed)
		return err
	}
	s.traceKnowledgeProfileReload(ctx, knowledgeProfileReloadRequested, oldSnapshot, nil, oldSnapshot, "")

	// Production servers carry the active deployment document. Rebuild both
	// providers from that active document before publishing either one. Profile
	// reload must not re-read the deployment file: config changes only enter
	// through /v1/admin/config/reload or the explicit SIGHUP config path.
	// Tests and embedders without a deployment document retain the legacy path.
	if s.deploymentConfig() != nil {
		if err := s.reloadProfileProvidersLocked(ctx); err != nil {
			s.traceKnowledgeProfileReload(ctx, knowledgeProfileReloadFailed, oldSnapshot, nil, oldSnapshot, knowledgeProfileReloadFailedCode)
			return err
		}
		newSnapshot, err := s.loadDefaultKnowledgeProfileSnapshot(ctx)
		if err != nil {
			s.traceKnowledgeProfileReload(ctx, knowledgeProfileReloadFailed, oldSnapshot, nil, oldSnapshot, knowledgeProfileSnapshotLoadFailed)
			return err
		}
		s.traceKnowledgeProfileReload(ctx, knowledgeProfileReloadApplied, oldSnapshot, newSnapshot, newSnapshot, "")
		return nil
	}

	policyLoader := s.policyLoader()
	if reloader, ok := policyLoader.(interface{ Reload(context.Context) error }); ok {
		if err := reloader.Reload(ctx); err != nil {
			s.traceKnowledgeProfileReload(ctx, knowledgeProfileReloadFailed, oldSnapshot, nil, oldSnapshot, knowledgeProfilePolicyReloadFailedCode)
			return fmt.Errorf("%w: %v", errPolicyReload, err)
		}
	}
	provider := s.profileProvider()
	if provider == nil {
		return fmt.Errorf("%w: provider is not configured", errKnowledgeProfileReload)
	}
	if err := provider.Reload(ctx); err != nil {
		s.traceKnowledgeProfileReload(ctx, knowledgeProfileReloadFailed, oldSnapshot, nil, oldSnapshot, knowledgeProfileReloadFailedCode)
		return fmt.Errorf("%w: %v", errKnowledgeProfileReload, err)
	}

	newSnapshot, err := s.loadDefaultKnowledgeProfileSnapshot(ctx)
	if err != nil {
		s.traceKnowledgeProfileReload(ctx, knowledgeProfileReloadFailed, oldSnapshot, nil, oldSnapshot, knowledgeProfileSnapshotLoadFailed)
		return err
	}
	s.traceKnowledgeProfileReload(ctx, knowledgeProfileReloadApplied, oldSnapshot, newSnapshot, newSnapshot, "")
	return nil
}

func (s *Server) loadDefaultKnowledgeProfileSnapshot(ctx context.Context) (*kprofile.Snapshot, error) {
	return s.loadKnowledgeProfileSnapshot(ctx, "internal", "", s.defaultProfileID())
}

func (s *Server) loadKnowledgeProfileSnapshot(ctx context.Context, tenantID, projectID, profileID string) (*kprofile.Snapshot, error) {
	provider := s.profileProvider()
	if provider == nil {
		return nil, fmt.Errorf("qaqd: knowledge profile provider is not configured")
	}
	snapshot, err := provider.Load(ctx, tenantID, projectID, profileID)
	if err != nil {
		return nil, fmt.Errorf("qaqd: load knowledge profile: %w", err)
	}
	if snapshot == nil {
		return nil, fmt.Errorf("qaqd: knowledge profile provider returned an empty snapshot")
	}
	if snapshot.TenantID != tenantID || snapshot.ProjectID != projectID || snapshot.ProfileID != profileID {
		return nil, fmt.Errorf("qaqd: knowledge profile snapshot identity mismatch")
	}
	return snapshot, nil
}

func (s *Server) traceKnowledgeProfileReload(ctx context.Context, name string, oldSnapshot, newSnapshot, retained *kprofile.Snapshot, errorCode string) {
	if s == nil || s.telemetry == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	fields := map[string]any{
		"tenant_id":                          "internal",
		"project_id":                         "",
		"operation":                          knowledgeProfileReloadOperation,
		"retained_knowledge_profile_version": knowledgeProfileVersion(retained),
		"error_code":                         errorCode,
	}
	addKnowledgeProfileTraceIdentity(fields, "old", oldSnapshot)
	addKnowledgeProfileTraceIdentity(fields, "new", newSnapshot)
	defer func() {
		if recover() != nil {
			s.telemetry.Logger().Error("qaqd_trace_failed", "error", "telemetry panic")
		}
	}()
	s.telemetry.Trace(ctx, name, fields)
}

func addKnowledgeProfileTraceIdentity(fields map[string]any, prefix string, snapshot *kprofile.Snapshot) {
	id, version, configHash := "", "", ""
	if snapshot != nil {
		id, version, configHash = snapshot.ProfileID, snapshot.ProfileVersion, snapshot.ConfigHash
	}
	fields[prefix+"_knowledge_profile_id"] = id
	fields[prefix+"_knowledge_profile_version"] = version
	fields[prefix+"_knowledge_config_hash"] = configHash
}

func knowledgeProfileVersion(snapshot *kprofile.Snapshot) string {
	if snapshot == nil {
		return ""
	}
	return snapshot.ProfileVersion
}
