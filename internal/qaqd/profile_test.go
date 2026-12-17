package qaqd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/identity"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
	"github.com/Yorha9e/qaq-arch/internal/transport"
)

func TestNewRequiresKnowledgeProfileProvider(t *testing.T) {
	if _, err := New(Config{}); err == nil || !strings.Contains(err.Error(), "knowledge profile provider is required") {
		t.Fatalf("New() error = %v, want fail-closed profile configuration", err)
	}
}

func TestNewConfiguresDefaultKnowledgeProfile(t *testing.T) {
	loader := &fakeProfileLoader{snapshots: map[string]*kprofile.Snapshot{
		"product_ops_v1": {ProfileID: "product_ops_v1", ProfileVersion: "2.0.0"},
	}}
	server, err := New(Config{Policy: &fakePolicyLoader{}, Profile: loader, DefaultProfileID: "product_ops_v1"})
	if err != nil {
		t.Fatal(err)
	}
	if server.DefaultProfileID != "product_ops_v1" {
		t.Fatalf("server default profile = %q", server.DefaultProfileID)
	}
	ctx := transport.WithClaims(context.Background(), identity.Claims{Subject: "user-1", TenantID: "tenant-a"})
	requestContext, _, profileSnapshot, err := server.buildContextWithProfile(ctx, &requestContextInput{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if loader.profileID != "product_ops_v1" || requestContext.KnowledgeProfileId != "product_ops_v1" || profileSnapshot.ProfileID != "product_ops_v1" {
		t.Fatalf("configured default was ignored: loader=%+v context=%+v profile=%+v", loader, requestContext, profileSnapshot)
	}
	defaultSnapshot, err := server.loadDefaultKnowledgeProfileSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if defaultSnapshot.ProfileID != "product_ops_v1" {
		t.Fatalf("reload default snapshot = %+v", defaultSnapshot)
	}
}

func TestNewDefaultKnowledgeProfileFallsBackToEngineering(t *testing.T) {
	server, err := New(Config{Profile: &fakeProfileLoader{}})
	if err != nil {
		t.Fatal(err)
	}
	if server.DefaultProfileID != defaultKnowledgeProfileID || server.defaultProfileID() != defaultKnowledgeProfileID {
		t.Fatalf("default profile fallback = %q / %q", server.DefaultProfileID, server.defaultProfileID())
	}
}

func TestNewRejectsInvalidDefaultKnowledgeProfile(t *testing.T) {
	if _, err := New(Config{Profile: &fakeProfileLoader{}, DefaultProfileID: "Invalid_Profile"}); err == nil {
		t.Fatal("invalid configured default profile was accepted")
	}
}

func TestSearchUsesConfiguredDefaultWhenDirectoryHasNoEngineering(t *testing.T) {
	dir := t.TempDir()
	content := `schema_version = "1"
profile_id = "product_ops_v1"
profile_version = "1.0.0"
profile_kind = "governance"
description = "product only"
`
	if err := os.WriteFile(filepath.Join(dir, "product.toml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	provider, err := kprofile.NewFileProvider(kprofile.FileConfig{Dir: dir, DefaultProfile: "product_ops_v1"})
	if err != nil {
		t.Fatal(err)
	}
	fixture := newTestFixture(t)
	fixture.server.DefaultProfileID = "product_ops_v1"
	fixture.server.profile = provider
	fixture.index.search = func(_ context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		return &indexv1.SearchResponse{Context: request.Context, PolicyVersion: request.Context.PolicyVersion}, nil
	}
	recorder := fixture.request(http.MethodPost, "/v1/search", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"query_text":"hello"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		Context struct {
			KnowledgeProfileID string `json:"knowledge_profile_id"`
		} `json:"context"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Context.KnowledgeProfileID != "product_ops_v1" {
		t.Fatalf("response default profile = %+v", response.Context)
	}
	if _, err := fixture.server.loadDefaultKnowledgeProfileSnapshot(context.Background()); err != nil {
		t.Fatalf("load configured default without engineering profile: %v", err)
	}
}

func TestBuildContextResolvesDefaultKnowledgeProfile(t *testing.T) {
	loader := &fakeProfileLoader{}
	server := &Server{policy: &fakePolicyLoader{}, profile: loader}
	ctx := transport.WithClaims(context.Background(), identity.Claims{
		Subject: "user-1", TenantID: "tenant-a", Projects: []string{"p1"},
	})

	requestContext, policySnapshot, profileSnapshot, err := server.buildContextWithProfile(ctx, &requestContextInput{ProjectID: "p1"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if loader.calls != 1 || loader.profileID != defaultKnowledgeProfileID || loader.tenantID != "tenant-a" || loader.projectID != "p1" {
		t.Fatalf("profile loader call = %+v, calls=%d", loader, loader.calls)
	}
	if requestContext.KnowledgeProfileId != defaultKnowledgeProfileID || requestContext.KnowledgeProfileVersion != "v1" || requestContext.KnowledgeConfigHash != strings.Repeat("b", 64) {
		t.Fatalf("request context profile = %+v", requestContext)
	}
	if requestContext.PolicyId != policySnapshot.PolicyID || requestContext.ConfigHash != strings.Repeat("a", 64) {
		t.Fatalf("policy context was replaced by profile metadata: %+v", requestContext)
	}
	if profileSnapshot.ProfileID != defaultKnowledgeProfileID || profileSnapshot.TenantID != "tenant-a" || profileSnapshot.ProjectID != "p1" {
		t.Fatalf("profile snapshot = %+v", profileSnapshot)
	}
}

func TestBuildContextResolvesExplicitKnowledgeProfile(t *testing.T) {
	loader := &fakeProfileLoader{snapshots: map[string]*kprofile.Snapshot{
		"product_ops_v1": {
			ProfileID: "product_ops_v1", ProfileVersion: "2.3.4", ConfigHash: strings.Repeat("c", 64),
		},
	}}
	server := &Server{policy: &fakePolicyLoader{}, profile: loader}
	ctx := transport.WithClaims(context.Background(), identity.Claims{
		Subject: "user-1", TenantID: "tenant-a", Projects: []string{"p1"},
	})

	requestContext, _, profileSnapshot, err := server.buildContextWithProfile(ctx, &requestContextInput{
		ProjectID: "p1", KnowledgeProfileID: "product_ops_v1",
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if loader.calls != 1 || loader.profileID != "product_ops_v1" {
		t.Fatalf("explicit profile was not selected: %+v", loader)
	}
	if requestContext.KnowledgeProfileId != "product_ops_v1" || requestContext.KnowledgeProfileVersion != "2.3.4" || requestContext.KnowledgeConfigHash != strings.Repeat("c", 64) {
		t.Fatalf("explicit request context profile = %+v", requestContext)
	}
	if profileSnapshot.ProfileID != "product_ops_v1" || profileSnapshot.TenantID != "tenant-a" || profileSnapshot.ProjectID != "p1" {
		t.Fatalf("explicit profile snapshot = %+v", profileSnapshot)
	}
}

func TestBuildContextRejectsInvalidKnowledgeProfileID(t *testing.T) {
	for _, profileID := range []string{"Engineering_v1", "-engineering", "_engineering", "engineering/v1", "engineering v1", strings.Repeat("a", 65)} {
		t.Run(profileID, func(t *testing.T) {
			loader := &fakeProfileLoader{}
			server := &Server{policy: &fakePolicyLoader{}, profile: loader}
			ctx := transport.WithClaims(context.Background(), identity.Claims{Subject: "user-1", TenantID: "tenant-a"})
			_, _, _, err := server.buildContextWithProfile(ctx, &requestContextInput{KnowledgeProfileID: profileID}, "", "")
			assertProfileErrorCode(t, err, apierr.CodeBadRequest)
			if loader.calls != 0 {
				t.Fatalf("invalid profile_id reached provider: %+v", loader)
			}
		})
	}
}

func TestBuildContextUnknownKnowledgeProfileFailsClosed(t *testing.T) {
	loader := &fakeProfileLoader{snapshots: map[string]*kprofile.Snapshot{
		"product_ops_v1": {ProfileID: "product_ops_v1"},
	}}
	server := &Server{policy: &fakePolicyLoader{}, profile: loader}
	ctx := transport.WithClaims(context.Background(), identity.Claims{Subject: "user-1", TenantID: "tenant-a"})

	requestContext, policySnapshot, profileSnapshot, err := server.buildContextWithProfile(ctx, &requestContextInput{KnowledgeProfileID: "missing_v1"}, "", "")
	assertProfileErrorCode(t, err, apierr.CodeBadRequest)
	if err == nil || !strings.Contains(err.Error(), "unknown knowledge_profile_id: missing_v1") {
		t.Fatalf("unknown profile error = %v", err)
	}
	if requestContext != nil || policySnapshot != nil || profileSnapshot != nil {
		t.Fatalf("unknown profile returned partial snapshots: %+v %+v %+v", requestContext, policySnapshot, profileSnapshot)
	}
	if loader.calls != 1 || loader.profileID != "missing_v1" {
		t.Fatalf("unknown profile loader call = %+v", loader)
	}
}

func TestBuildContextRejectsKnowledgeProfileContextMismatch(t *testing.T) {
	tests := []struct {
		name     string
		snapshot *kprofile.Snapshot
	}{
		{
			name:     "tenant",
			snapshot: &kprofile.Snapshot{ProfileID: defaultKnowledgeProfileID, TenantID: "tenant-b"},
		},
		{
			name:     "project",
			snapshot: &kprofile.Snapshot{ProfileID: defaultKnowledgeProfileID, ProjectID: "p2"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			loader := &fakeProfileLoader{snapshots: map[string]*kprofile.Snapshot{defaultKnowledgeProfileID: test.snapshot}}
			server := &Server{policy: &fakePolicyLoader{}, profile: loader}
			ctx := transport.WithClaims(context.Background(), identity.Claims{
				Subject: "user-1", TenantID: "tenant-a", Projects: []string{"p1"},
			})
			_, _, _, err := server.buildContextWithProfile(ctx, &requestContextInput{ProjectID: "p1"}, "", "")
			assertProfileErrorCode(t, err, apierr.CodeInternal)
			if err == nil || !strings.Contains(err.Error(), "knowledge profile snapshot context mismatch") {
				t.Fatalf("context mismatch error = %v", err)
			}
		})
	}
}

func TestBuildContextResolvesPolicyBeforeKnowledgeProfile(t *testing.T) {
	loader := &fakeProfileLoader{}
	server := &Server{
		policy:  &fakePolicyLoader{err: errors.New("policy unavailable")},
		profile: loader,
	}
	ctx := transport.WithClaims(context.Background(), identity.Claims{Subject: "user-1", TenantID: "tenant-a"})
	_, _, _, err := server.buildContextWithProfile(ctx, &requestContextInput{}, "", "")
	if err == nil || !strings.Contains(err.Error(), "policy unavailable") {
		t.Fatalf("buildContext error = %v", err)
	}
	if loader.calls != 0 {
		t.Fatalf("profile loaded before policy resolved: %+v", loader)
	}
}

func TestSearchUnknownKnowledgeProfileFailsClosedBeforeUpstreams(t *testing.T) {
	fixture := newTestFixture(t)
	fixture.profile.snapshots = map[string]*kprofile.Snapshot{
		"product_ops_v1": {ProfileID: "product_ops_v1"},
	}
	indexCalled := false
	fixture.index.search = func(context.Context, *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		indexCalled = true
		return &indexv1.SearchResponse{}, nil
	}

	recorder := fixture.request(http.MethodPost, "/v1/search", `{"schema_version":"1","context":{"tenant_id":"tenant-a","knowledge_profile_id":"missing_v1"},"query_text":"hello"}`)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var envelope apierr.HTTPEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	assertProfileErrorCode(t, envelope.Error, apierr.CodeBadRequest)
	if indexCalled || fixture.embedder.calls != 0 {
		t.Fatalf("unknown profile reached upstreams: index=%v embedder=%d", indexCalled, fixture.embedder.calls)
	}
}

func assertProfileErrorCode(t *testing.T, err error, want apierr.Code) {
	t.Helper()
	var known *apierr.Error
	if !errors.As(err, &known) || known == nil || known.Code != want {
		t.Fatalf("error = %#v, want code %q", err, want)
	}
}

func TestBuildContextProfileProviderFailureIsInternal(t *testing.T) {
	loader := &fakeProfileLoader{err: errors.New("provider unavailable")}
	server := &Server{policy: &fakePolicyLoader{}, profile: loader}
	ctx := transport.WithClaims(context.Background(), identity.Claims{Subject: "user-1", TenantID: "tenant-a"})
	_, _, _, err := server.buildContextWithProfile(ctx, &requestContextInput{KnowledgeProfileID: "product_ops_v1"}, "", "")
	assertProfileErrorCode(t, err, apierr.CodeInternal)
	if strings.Contains(err.Error(), "unknown knowledge_profile_id") {
		t.Fatalf("provider failure was misclassified as an unknown profile: %v", err)
	}
}

func TestBuildContextWithDeploymentFileProvider(t *testing.T) {
	provider, err := kprofile.NewFileProvider(kprofile.FileConfig{
		Dir:            filepath.Join("..", "..", "deploy", "knowledge-profiles"),
		DefaultProfile: "engineering_v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{policy: &fakePolicyLoader{}, profile: provider}
	ctx := transport.WithClaims(context.Background(), identity.Claims{
		Subject: "user-1", TenantID: "tenant-a", Projects: []string{"p1"},
	})

	defaultContext, _, defaultProfile, err := server.buildContextWithProfile(ctx, &requestContextInput{ProjectID: "p1"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if defaultContext.KnowledgeProfileId != "engineering_v1" || defaultProfile.ConfigHash == "" {
		t.Fatalf("default file profile = %+v / %+v", defaultContext, defaultProfile)
	}
	explicitContext, _, explicitProfile, err := server.buildContextWithProfile(ctx, &requestContextInput{
		ProjectID: "p1", KnowledgeProfileID: "product_ops_v1",
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if explicitContext.KnowledgeProfileId != "product_ops_v1" || explicitProfile.ConfigHash == "" || explicitProfile.ConfigHash == defaultProfile.ConfigHash {
		t.Fatalf("explicit file profile = %+v / %+v", explicitContext, explicitProfile)
	}
	_, _, _, err = server.buildContextWithProfile(ctx, &requestContextInput{KnowledgeProfileID: "missing_v1"}, "", "")
	assertProfileErrorCode(t, err, apierr.CodeBadRequest)
}
