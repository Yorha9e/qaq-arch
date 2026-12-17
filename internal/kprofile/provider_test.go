package kprofile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

const defaultOverlayProfile = `schema_version = "1"
profile_id = "default_v1"
profile_version = "1.0.0"
profile_kind = "governance"
description = "default profile"
[visibility]
hide = ["meeting_decision"]
protect = ["status"]
[mapping]
a = "status"
b = "source_type"
[status_mapping]
active = "active"
[timeline]
enabled = true
use_for_credit = false
entity_key = ["project_id"]
distance_source = "git_events"
coverage_field = "freshness_coverage"
event_types = ["document_updated"]
[[timeline.distance_bands]]
max = 0
multiplier = 1.0
[[timeline.distance_bands]]
max = -1
multiplier = 0.6
[defaults]
missing_coverage = "NOT_COVERED"
unknown_fresh = 0.8
[compatibility]
legacy_sync = true
`

const tenantOverlayProfile = `schema_version = "1"
profile_id = "tenant_v1"
profile_version = "2.0.0"
profile_kind = "governance"
description = "tenant profile"
[mapping]
c = "status"
[timeline]
enabled = true
use_for_credit = false
entity_key = ["project_id"]
distance_source = "relevant_events"
coverage_field = "timeline_coverage"
event_types = []
[[timeline.distance_bands]]
max = -1
multiplier = 0.0
[defaults]
missing_coverage = "NOT_COVERED"
unknown_fresh = 0.4
`

const projectOverlayProfile = `schema_version = "1"
profile_id = "project_v1"
profile_version = "3.0.0"
profile_kind = "governance"
description = "project profile"
[visibility]
hide = []
protect = ["status"]
[mapping]
[status_mapping]
[timeline]
enabled = false
use_for_credit = false
entity_key = []
distance_source = "git_events"
coverage_field = "freshness_coverage"
event_types = []
distance_bands = []
[defaults]
missing_coverage = "NOT_COVERED"
unknown_fresh = 0.0
[compatibility]
legacy_sync = false
`

func TestFileProviderDefaultTenantProjectReplacement(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", defaultOverlayProfile)
	writeProfile(t, dir, "tenant", tenantOverlayProfile)
	writeProfile(t, dir, "project", projectOverlayProfile)
	provider, err := NewFileProvider(FileConfig{
		Dir:             dir,
		DefaultProfile:  "default",
		TenantProfiles:  map[string]string{"tenant": "tenant"},
		ProjectProfiles: map[string]string{"tenant/project": "project"},
	})
	if err != nil {
		t.Fatal(err)
	}

	base, err := provider.Load(context.Background(), "other", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if base.ProfileID != "default_v1" || base.ProfileVersion != "1.0.0" || len(base.FieldMappings) != 2 || base.Defaults.UnknownFresh != 0.8 {
		t.Fatalf("unexpected base snapshot: %+v", base)
	}

	tenant, err := provider.Load(context.Background(), "tenant", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if tenant.ProfileID != "default_v1" || tenant.ProfileVersion != "2.0.0" {
		t.Fatalf("scalar overlay was not applied: %+v", tenant)
	}
	if len(tenant.FieldMappings) != 1 || tenant.FieldMappings["c"] != "status" {
		t.Fatalf("mapping table was merged instead of replaced: %+v", tenant.FieldMappings)
	}
	if len(tenant.HiddenFields) != 1 || tenant.HiddenFields[0] != "meeting_decision" {
		t.Fatalf("absent visibility table should be inherited: %+v", tenant.HiddenFields)
	}
	if len(tenant.Timeline.DistanceBands) != 1 || tenant.Timeline.DistanceBands[0].Max != -1 || tenant.Timeline.DistanceBands[0].Multiplier != 0 {
		t.Fatalf("array-of-tables was not replaced or explicit zero was lost: %+v", tenant.Timeline.DistanceBands)
	}

	project, err := provider.Load(context.Background(), "tenant", "project", "")
	if err != nil {
		t.Fatal(err)
	}
	if project.ProfileID != "default_v1" || project.ProfileVersion != "3.0.0" {
		t.Fatalf("project scalar overlay was not applied: %+v", project)
	}
	if len(project.HiddenFields) != 0 || len(project.FieldMappings) != 0 || len(project.StatusMapping) != 0 {
		t.Fatalf("project tables/arrays were not replaced: %+v", project)
	}
	if project.Timeline.Enabled || len(project.Timeline.EntityKey) != 0 || len(project.Timeline.EventTypes) != 0 || len(project.Timeline.DistanceBands) != 0 {
		t.Fatalf("project timeline was not replaced as a group: %+v", project.Timeline)
	}
	if project.Defaults.UnknownFresh != 0 {
		t.Fatalf("explicit zero default was lost: %+v", project.Defaults)
	}
	if project.Compatibility.LegacySync {
		t.Fatal("project compatibility scalar was not applied")
	}
}

func TestFileProviderExplicitProfileAndUnknownProfile(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", minimalProfile("default_v1", "1.0.0"))
	writeProfile(t, dir, "alternate", minimalProfile("alternate_v1", "2.0.0"))
	provider, err := NewFileProvider(FileConfig{Dir: dir, DefaultProfile: "default"})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := provider.Load(context.Background(), "tenant", "project", "alternate_v1")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ProfileID != "alternate_v1" || snapshot.ProfileVersion != "2.0.0" {
		t.Fatalf("explicit profile was not selected: %+v", snapshot)
	}
	if _, err := provider.Load(context.Background(), "tenant", "", "missing"); err == nil || !errors.Is(err, ErrUnknownProfile) {
		t.Fatalf("unknown profile error = %v, want ErrUnknownProfile", err)
	}
	if _, err := provider.Load(context.Background(), "", "", ""); err == nil {
		t.Fatal("empty tenant was accepted")
	}
}

func TestFileProviderReloadIsAtomic(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", defaultOverlayProfile)
	provider, err := NewFileProvider(FileConfig{Dir: dir, DefaultProfile: "default"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := provider.Load(context.Background(), "tenant", "", "")
	if err != nil {
		t.Fatal(err)
	}

	writeProfile(t, dir, "default", minimalProfile("default_v1", "1.0.0")+"unknown = true\n")
	if err := provider.Reload(context.Background()); err == nil {
		t.Fatal("invalid reload succeeded")
	}
	afterFailure, err := provider.Load(context.Background(), "tenant", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if afterFailure.ConfigHash != before.ConfigHash || len(afterFailure.FieldMappings) != 2 {
		t.Fatal("failed reload replaced the active state")
	}

	writeProfile(t, dir, "default", minimalProfile("default_v1", "4.0.0")+"[mapping]\nchanged = \"status\"\n")
	if err := provider.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	updated, err := provider.Load(context.Background(), "tenant", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if updated.ConfigHash == before.ConfigHash || updated.ProfileVersion != "4.0.0" || len(updated.FieldMappings) != 1 {
		t.Fatalf("valid reload was not published: %+v", updated)
	}
}

func TestFileProviderReopenPreservesResolution(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", defaultOverlayProfile)
	config := FileConfig{Dir: dir, DefaultProfile: "default"}
	firstProvider, err := NewFileProvider(config)
	if err != nil {
		t.Fatal(err)
	}
	first, err := firstProvider.Load(context.Background(), "tenant", "project", "")
	if err != nil {
		t.Fatal(err)
	}

	secondProvider, err := NewFileProvider(config)
	if err != nil {
		t.Fatal(err)
	}
	second, err := secondProvider.Load(context.Background(), "tenant", "project", "")
	if err != nil {
		t.Fatal(err)
	}
	if first.ConfigHash != second.ConfigHash || first.ProfileVersion != second.ProfileVersion {
		t.Fatalf("reopen changed resolution: %+v != %+v", first, second)
	}
}

func TestFileProviderRejectsDuplicateDefaultAndReferenceErrors(t *testing.T) {
	t.Run("duplicate profile id", func(t *testing.T) {
		dir := t.TempDir()
		writeProfile(t, dir, "one", minimalProfile("duplicate_v1", "1.0.0"))
		writeProfile(t, dir, "two", minimalProfile("duplicate_v1", "2.0.0"))
		if _, err := NewFileProvider(FileConfig{Dir: dir, DefaultProfile: "one"}); err == nil {
			t.Fatal("duplicate profile_id was accepted")
		}
	})
	t.Run("missing default", func(t *testing.T) {
		dir := t.TempDir()
		writeProfile(t, dir, "one", minimalProfile("one_v1", "1.0.0"))
		if _, err := NewFileProvider(FileConfig{Dir: dir, DefaultProfile: "missing"}); err == nil {
			t.Fatal("missing default was accepted")
		}
	})
	t.Run("missing tenant reference", func(t *testing.T) {
		dir := t.TempDir()
		writeProfile(t, dir, "one", minimalProfile("one_v1", "1.0.0"))
		if _, err := NewFileProvider(FileConfig{Dir: dir, DefaultProfile: "one", TenantProfiles: map[string]string{"tenant": "missing"}}); err == nil {
			t.Fatal("missing tenant reference was accepted")
		}
	})
	t.Run("missing project reference", func(t *testing.T) {
		dir := t.TempDir()
		writeProfile(t, dir, "one", minimalProfile("one_v1", "1.0.0"))
		if _, err := NewFileProvider(FileConfig{Dir: dir, DefaultProfile: "one", ProjectProfiles: map[string]string{"tenant/project": "missing"}}); err == nil {
			t.Fatal("missing project reference was accepted")
		}
	})
}

func TestFileProviderSnapshotCannotMutateFutureLoads(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", defaultOverlayProfile)
	provider, err := NewFileProvider(FileConfig{Dir: dir, DefaultProfile: "default"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := provider.Load(context.Background(), "tenant", "", "")
	if err != nil {
		t.Fatal(err)
	}
	first.FieldMappings["a"] = "owner"
	first.HiddenFields[0] = "repo"
	first.Timeline.DistanceBands[0].Multiplier = 0
	second, err := provider.Load(context.Background(), "tenant", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if second.FieldMappings["a"] != "status" || second.HiddenFields[0] != "meeting_decision" || second.Timeline.DistanceBands[0].Multiplier != 1 {
		t.Fatal("caller mutation leaked into provider state")
	}
}

func TestFileProviderContextCancellation(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", minimalProfile("default_v1", "1.0.0"))
	provider, err := NewFileProvider(FileConfig{Dir: dir, DefaultProfile: "default"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := provider.Load(ctx, "tenant", "", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("Load cancellation error = %v", err)
	}
	if err := provider.Reload(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Reload cancellation error = %v", err)
	}
}

func TestFileProviderConcurrentLoadsAndReload(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", defaultOverlayProfile)
	provider, err := NewFileProvider(FileConfig{Dir: dir, DefaultProfile: "default"})
	if err != nil {
		t.Fatal(err)
	}
	const workers = 16
	var wait sync.WaitGroup
	errorsCh := make(chan error, workers+1)
	wait.Add(1)
	go func() {
		defer wait.Done()
		for index := 0; index < 20; index++ {
			if err := provider.Reload(context.Background()); err != nil {
				errorsCh <- err
				return
			}
		}
	}()
	for index := 0; index < workers; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			snapshot, err := provider.Load(context.Background(), "tenant", "project", "")
			if err != nil {
				errorsCh <- err
				return
			}
			if snapshot.ConfigHash == "" {
				errorsCh <- errors.New("empty config hash")
			}
		}()
	}
	wait.Wait()
	close(errorsCh)
	for err := range errorsCh {
		t.Error(err)
	}
}

func TestFileProviderRejectsEmptyDirectory(t *testing.T) {
	if _, err := NewFileProvider(FileConfig{Dir: t.TempDir(), DefaultProfile: "default"}); err == nil {
		t.Fatal("empty profile directory was accepted")
	}
}

func TestFileProviderEngineeringOverlayIsNotIdentity(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "engineering", minimalProfile("engineering_v1", "1.0.0"))
	writeProfile(t, dir, "tenant", minimalProfile("tenant_v1", "2.0.0")+"[visibility]\nhide = [\"text\"]\n")
	writeProfile(t, dir, "project", minimalProfile("project_v1", "3.0.0")+"[visibility]\nhide = [\"content_hash\"]\n")
	provider, err := NewFileProvider(FileConfig{
		Dir:             dir,
		DefaultProfile:  "engineering_v1",
		TenantProfiles:  map[string]string{"tenant-a": "tenant_v1"},
		ProjectProfiles: map[string]string{"tenant-a/p1": "project_v1"},
	})
	if err != nil {
		t.Fatal(err)
	}

	base, err := provider.Load(context.Background(), "other", "", "engineering_v1")
	if err != nil {
		t.Fatal(err)
	}
	if !base.IsIdentity() {
		t.Fatal("base engineering profile lost identity projection")
	}
	tenant, err := provider.Load(context.Background(), "tenant-a", "", "engineering_v1")
	if err != nil {
		t.Fatal(err)
	}
	if tenant.IsIdentity() || len(tenant.HiddenFields) != 1 || tenant.HiddenFields[0] != "text" {
		t.Fatalf("tenant overlay was short-circuited: %+v", tenant)
	}
	project, err := provider.Load(context.Background(), "tenant-a", "p1", "engineering_v1")
	if err != nil {
		t.Fatal(err)
	}
	if project.IsIdentity() || len(project.HiddenFields) != 1 || project.HiddenFields[0] != "content_hash" {
		t.Fatalf("project overlay was short-circuited: %+v", project)
	}
}

func TestFileProviderLoadsDeploymentDirectory(t *testing.T) {
	dir := filepath.Join("..", "..", "deploy", "knowledge-profiles")
	provider, err := NewFileProvider(FileConfig{Dir: dir, DefaultProfile: "engineering_v1"})
	if err != nil {
		t.Fatal(err)
	}
	engineering, err := provider.Load(context.Background(), "tenant", "", "")
	if err != nil {
		t.Fatal(err)
	}
	product, err := provider.Load(context.Background(), "tenant", "", "product_ops_v1")
	if err != nil {
		t.Fatal(err)
	}
	if engineering.ProfileID != "engineering_v1" || product.ProfileID != "product_ops_v1" || engineering.ConfigHash == product.ConfigHash {
		t.Fatalf("unexpected deployment resolutions: %+v / %+v", engineering, product)
	}
	if _, err := os.Stat(filepath.Join(dir, "engineering_v1.toml")); err != nil {
		t.Fatal(err)
	}
}

func TestFileProviderListReturnsActiveSortedBaseProfiles(t *testing.T) {
	dir := filepath.Join("..", "..", "deploy", "knowledge-profiles")
	provider, err := NewFileProvider(FileConfig{Dir: dir, DefaultProfile: "engineering_v1"})
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := provider.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 2 || profiles[0].ProfileID != "engineering_v1" || profiles[1].ProfileID != "product_ops_v1" {
		t.Fatalf("profiles = %+v", profiles)
	}
	for _, profile := range profiles {
		if profile.ConfigHash == "" || profile.TenantID != "" || profile.ProjectID != "" {
			t.Fatalf("invalid base profile: %+v", profile)
		}
	}
}
