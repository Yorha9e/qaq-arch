package qaqd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/kprofile"
)

type profileLoadCall struct {
	tenantID  string
	projectID string
	profileID string
}

type recordingProfileProvider struct {
	kprofile.Provider
	calls []profileLoadCall
}

func (p *recordingProfileProvider) Load(ctx context.Context, tenantID, projectID, profileID string) (*kprofile.Snapshot, error) {
	p.calls = append(p.calls, profileLoadCall{tenantID: tenantID, projectID: projectID, profileID: profileID})
	return p.Provider.Load(ctx, tenantID, projectID, profileID)
}

type trackingPolicyLoader struct {
	fakePolicyLoader
	reloadCalls int
	reloadErr   error
}

func (p *trackingPolicyLoader) Reload(context.Context) error {
	p.reloadCalls++
	return p.reloadErr
}

func TestReloadProfilesTracesSuccessAndPublishesNewSnapshot(t *testing.T) {
	fixture, provider, policyLoader, dir := newProfileReloadFixture(t)
	oldSnapshot, err := provider.Provider.Load(context.Background(), "internal", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	writeKnowledgeProfileForReload(t, dir, "2.0.0", 0.7)

	if err := fixture.server.ReloadProfiles(context.Background()); err != nil {
		t.Fatalf("ReloadProfiles: %v", err)
	}
	if policyLoader.reloadCalls != 1 {
		t.Fatalf("policy reload calls = %d, want 1", policyLoader.reloadCalls)
	}
	if len(provider.calls) != 2 {
		t.Fatalf("profile load calls = %+v, want old and new default snapshots", provider.calls)
	}
	for _, call := range provider.calls {
		if call.tenantID != "internal" || call.projectID != "" || call.profileID != defaultKnowledgeProfileID {
			t.Fatalf("reload loaded non-default snapshot context: %+v", call)
		}
	}
	newSnapshot, err := provider.Provider.Load(context.Background(), "internal", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if newSnapshot.ProfileVersion != "2.0.0" || newSnapshot.ConfigHash == oldSnapshot.ConfigHash {
		t.Fatalf("new profile snapshot was not published: old=%+v new=%+v", oldSnapshot, newSnapshot)
	}

	if err := fixture.telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	records := readQAQDTraceRecords(t, fixture.path)
	if len(records) != 2 {
		t.Fatalf("reload trace count = %d, want 2", len(records))
	}
	if records[0].Kind != knowledgeProfileReloadRequested || records[1].Kind != knowledgeProfileReloadApplied {
		t.Fatalf("reload trace kinds = %q, %q", records[0].Kind, records[1].Kind)
	}
	for index, record := range records {
		if record.Fields["operation"] != knowledgeProfileReloadOperation || record.Fields["error_code"] != "" {
			t.Fatalf("record %d operation/error = %+v", index, record.Fields)
		}
		if record.TenantID != "internal" || record.ProjectID != "" {
			t.Fatalf("record %d snapshot scope = %q/%q", index, record.TenantID, record.ProjectID)
		}
		assertKnowledgeProfileTraceIdentity(t, record, "old", oldSnapshot)
		if record.Status != "ok" {
			t.Fatalf("record %d status = %q, want ok", index, record.Status)
		}
	}
	if _, published := records[0].Fields["new_knowledge_profile_id"]; published || records[0].Fields["retained_knowledge_profile_version"] != oldSnapshot.ProfileVersion {
		t.Fatalf("requested trace fields = %+v", records[0].Fields)
	}
	assertKnowledgeProfileTraceIdentity(t, records[1], "new", newSnapshot)
	if records[1].Fields["retained_knowledge_profile_version"] != newSnapshot.ProfileVersion {
		t.Fatalf("applied trace fields = %+v", records[1].Fields)
	}
}

func TestReloadProfilesFailureTracesAndRetainsOldSnapshot(t *testing.T) {
	fixture, provider, policyLoader, dir := newProfileReloadFixture(t)
	oldSnapshot, err := provider.Provider.Load(context.Background(), "internal", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "engineering_v1.toml"), []byte("schema_version = \"1\"\nunknown = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := fixture.server.ReloadProfiles(context.Background()); err == nil {
		t.Fatal("invalid profile reload succeeded")
	}
	if policyLoader.reloadCalls != 1 {
		t.Fatalf("policy reload calls = %d, want 1", policyLoader.reloadCalls)
	}
	retained, err := provider.Provider.Load(context.Background(), "internal", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if retained.ProfileVersion != oldSnapshot.ProfileVersion || retained.ConfigHash != oldSnapshot.ConfigHash {
		t.Fatalf("failed reload changed active profile: old=%+v retained=%+v", oldSnapshot, retained)
	}

	if err := fixture.telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	records := readQAQDTraceRecords(t, fixture.path)
	if len(records) != 2 {
		t.Fatalf("reload trace count = %d, want 2", len(records))
	}
	if records[0].Kind != knowledgeProfileReloadRequested || records[1].Kind != knowledgeProfileReloadFailed {
		t.Fatalf("reload trace kinds = %q, %q", records[0].Kind, records[1].Kind)
	}
	failed := records[1]
	if failed.Fields["error_code"] != knowledgeProfileReloadFailedCode || failed.Status != "error" {
		t.Fatalf("failed trace fields/status = %+v / %q", failed.Fields, failed.Status)
	}
	if failed.Fields["retained_knowledge_profile_version"] != oldSnapshot.ProfileVersion {
		t.Fatalf("failed trace retained version = %+v", failed.Fields)
	}
	assertKnowledgeProfileTraceIdentity(t, failed, "old", oldSnapshot)
	if _, published := failed.Fields["new_knowledge_profile_id"]; published {
		t.Fatalf("failed trace unexpectedly published a new profile: %+v", failed.Fields)
	}
}

func TestReloadProfilesPolicyFailureDoesNotPublishProfile(t *testing.T) {
	fixture, provider, policyLoader, dir := newProfileReloadFixture(t)
	oldSnapshot, err := provider.Provider.Load(context.Background(), "internal", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	writeKnowledgeProfileForReload(t, dir, "2.0.0", 0.7)
	policyLoader.reloadErr = errors.New("policy validation failed")

	if err := fixture.server.ReloadProfiles(context.Background()); err == nil {
		t.Fatal("policy reload failure was not returned")
	}
	if policyLoader.reloadCalls != 1 || len(provider.calls) != 1 {
		t.Fatalf("reload calls after policy failure: policy=%d profile=%d", policyLoader.reloadCalls, len(provider.calls))
	}
	retained, err := provider.Provider.Load(context.Background(), "internal", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if retained.ProfileVersion != oldSnapshot.ProfileVersion || retained.ConfigHash != oldSnapshot.ConfigHash {
		t.Fatalf("policy failure changed active profile: old=%+v retained=%+v", oldSnapshot, retained)
	}

	if err := fixture.telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	records := readQAQDTraceRecords(t, fixture.path)
	if len(records) != 2 || records[1].Kind != knowledgeProfileReloadFailed {
		t.Fatalf("reload traces = %+v", records)
	}
	if records[1].Fields["error_code"] != knowledgeProfilePolicyReloadFailedCode || records[1].Status != "error" {
		t.Fatalf("policy failure trace = %+v", records[1])
	}
}

func TestReloadProfilesSucceedsWhenTelemetrySinkIsClosed(t *testing.T) {
	fixture, provider, _, dir := newProfileReloadFixture(t)
	if err := fixture.telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	writeKnowledgeProfileForReload(t, dir, "2.0.0", 0.7)

	if err := fixture.server.ReloadProfiles(context.Background()); err != nil {
		t.Fatalf("closed telemetry sink affected reload: %v", err)
	}
	updated, err := provider.Provider.Load(context.Background(), "internal", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ProfileVersion != "2.0.0" {
		t.Fatalf("profile version = %q, want 2.0.0", updated.ProfileVersion)
	}
}

func newProfileReloadFixture(t *testing.T) (*traceTestFixture, *recordingProfileProvider, *trackingPolicyLoader, string) {
	t.Helper()
	fixture := newTraceTestFixture(t)
	dir := t.TempDir()
	writeKnowledgeProfileForReload(t, dir, "1.0.0", 0.6)
	provider, err := kprofile.NewFileProvider(kprofile.FileConfig{Dir: dir, DefaultProfile: defaultKnowledgeProfileID})
	if err != nil {
		t.Fatal(err)
	}
	recording := &recordingProfileProvider{Provider: provider}
	policyLoader := &trackingPolicyLoader{}
	fixture.server.profile = recording
	fixture.server.policy = policyLoader
	return fixture, recording, policyLoader, dir
}

func writeKnowledgeProfileForReload(t *testing.T, dir, version string, unknownFresh float64) {
	t.Helper()
	content := fmt.Sprintf(`schema_version = "1"
profile_id = "engineering_v1"
profile_version = %q
profile_kind = "governance"
description = "reload test profile"
[defaults]
missing_coverage = "NOT_COVERED"
unknown_fresh = %s
`, version, strconv.FormatFloat(unknownFresh, 'f', 1, 64))
	if err := os.WriteFile(filepath.Join(dir, "engineering_v1.toml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertKnowledgeProfileTraceIdentity(t *testing.T, record qaqdTraceRecord, prefix string, snapshot *kprofile.Snapshot) {
	t.Helper()
	if record.Fields[prefix+"_knowledge_profile_id"] != snapshot.ProfileID ||
		record.Fields[prefix+"_knowledge_profile_version"] != snapshot.ProfileVersion ||
		record.Fields[prefix+"_knowledge_config_hash"] != snapshot.ConfigHash {
		t.Fatalf("%s trace identity = %+v, want %+v", prefix, record.Fields, snapshot)
	}
}
