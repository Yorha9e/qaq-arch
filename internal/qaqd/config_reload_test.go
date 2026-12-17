package qaqd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/identity"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
	"github.com/Yorha9e/qaq-arch/internal/policy"
)

const configAdminToken = "config-admin-token"

type configReloadFixture struct {
	server  *Server
	worker  *fakeWorker
	content []byte
	path    string
	dir     string
}

func newConfigReloadFixture(t *testing.T) *configReloadFixture {
	t.Helper()
	dir := t.TempDir()
	profileDir := filepath.Join(dir, "knowledge-profiles")
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeAdminKnowledgeProfile(t, profileDir, "engineering_v1.toml", defaultKnowledgeProfileID, "1.0.0", "engineering")
	writeAdminKnowledgeProfile(t, profileDir, "alpha_v1.toml", "alpha_v1", "2.0.0", "alpha")
	policyDir, err := filepath.Abs(filepath.Join("..", "..", "deploy", "profiles"))
	if err != nil {
		t.Fatal(err)
	}
	example, err := os.ReadFile(filepath.Join("..", "..", "deploy", "config.example.toml"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(example)
	replacements := map[string]string{
		"./deploy/profiles":           filepath.ToSlash(policyDir),
		"./deploy/knowledge-profiles": filepath.ToSlash(profileDir),
		"./var/qaq.db":                filepath.ToSlash(filepath.Join(dir, "qaq.db")),
		"./var/snapshots":             filepath.ToSlash(filepath.Join(dir, "snapshots")),
		"./var/uploads":               filepath.ToSlash(filepath.Join(dir, "uploads")),
		"./var/traces.jsonl":          filepath.ToSlash(filepath.Join(dir, "traces.jsonl")),
	}
	for old, replacement := range replacements {
		content = strings.ReplaceAll(content, old, replacement)
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	deployment, err := config.Parse([]byte(content))
	if err != nil {
		t.Fatalf("config.Parse: %v", err)
	}
	policyLoader, err := policy.NewLoader(policy.LoaderConfig{
		Dir:             deployment.Policy.ProfileDir,
		DefaultProfile:  deployment.Policy.DefaultProfile,
		TenantProfiles:  deployment.Policy.TenantProfiles,
		ProjectProfiles: deployment.Policy.ProjectProfiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	profileProvider, err := kprofile.NewFileProvider(kprofile.FileConfig{
		Dir:             deployment.KnowledgeProfile.ProfileDir,
		DefaultProfile:  deployment.KnowledgeProfile.DefaultProfile,
		TenantProfiles:  deployment.KnowledgeProfile.TenantProfiles,
		ProjectProfiles: deployment.KnowledgeProfile.ProjectProfiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	worker := &fakeWorker{}
	worker.audit = func(_ context.Context, request *workerv1.RecordOpsAuditRequest) (*workerv1.RecordOpsAuditResponse, error) {
		return &workerv1.RecordOpsAuditResponse{SchemaVersion: SchemaVersion}, nil
	}
	authenticator := identity.NewStaticAuthenticator([]identity.Token{
		{Token: configAdminToken, Claims: identity.Claims{Subject: "config-admin", TenantID: "tenant-a", AllAccess: true, Scopes: []string{"admin:read", "admin:write"}}},
		{Token: "tenant-admin-token", Claims: identity.Claims{Subject: "tenant-admin", TenantID: "tenant-a", Scopes: []string{"admin:read", "admin:write"}}},
	})
	server, err := New(Config{
		Authenticator:    authenticator,
		Policy:           policyLoader,
		Profile:          profileProvider,
		ProfileDir:       profileDir,
		DefaultProfileID: defaultKnowledgeProfileID,
		Worker:           worker,
		Deployment:       deployment,
		ConfigPath:       path,
		ConfigContent:    []byte(content),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &configReloadFixture{server: server, worker: worker, content: []byte(content), path: path, dir: dir}
}

func (f *configReloadFixture) request(method, path, body, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	f.server.AdminHandler().ServeHTTP(recorder, request)
	return recorder
}

func TestAdminConfigGetAndValidate(t *testing.T) {
	fixture := newConfigReloadFixture(t)
	recorder := fixture.request(http.MethodGet, "/v1/admin/config", "", configAdminToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var document configDocumentView
	if err := json.Unmarshal(recorder.Body.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	if document.ConfigHash == "" || document.PolicyID == "" || document.ContentType != "application/toml" {
		t.Fatalf("document = %+v", document)
	}
	if !strings.Contains(document.Content, "[REDACTED]") || strings.Contains(document.Content, "qaqd.key") {
		t.Fatalf("config document was not redacted: %s", document.Content)
	}

	candidate := strings.Replace(string(fixture.content), `default_profile = "engineering_v1"`, `default_profile = "alpha_v1"`, 1)
	body := adminJSONBody(t, configValidateRequest{SchemaVersion: SchemaVersion, ContentType: "application/toml", Content: candidate})
	recorder = fixture.request(http.MethodPost, "/v1/admin/config/validate", body, configAdminToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("validate status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var validation configValidationResult
	if err := json.Unmarshal(recorder.Body.Bytes(), &validation); err != nil {
		t.Fatal(err)
	}
	if !validation.Valid || validation.ConfigHash == nil || *validation.ConfigHash == document.ConfigHash {
		t.Fatalf("validation = %+v", validation)
	}
}

func TestAdminConfigRejectsNonAllAccessAndImmutableChanges(t *testing.T) {
	fixture := newConfigReloadFixture(t)
	recorder := fixture.request(http.MethodGet, "/v1/admin/config", "", "tenant-admin-token")
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("non-AllAccess status = %d", recorder.Code)
	}

	candidate := strings.Replace(string(fixture.content), "concurrency = 4", "concurrency = 8", 1)
	body := adminJSONBody(t, configValidateRequest{SchemaVersion: SchemaVersion, ContentType: "application/toml", Content: candidate})
	recorder = fixture.request(http.MethodPost, "/v1/admin/config/validate", body, configAdminToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("validate status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var validation configValidationResult
	if err := json.Unmarshal(recorder.Body.Bytes(), &validation); err != nil {
		t.Fatal(err)
	}
	if validation.Valid || len(validation.Errors) != 1 || validation.Errors[0].Field != "worker" || validation.Errors[0].Code != "immutable_field" {
		t.Fatalf("validation = %+v", validation)
	}
}

func TestAdminConfigReloadPersistsAndAtomicallySwapsProfile(t *testing.T) {
	fixture := newConfigReloadFixture(t)
	var audits []string
	fixture.worker.audit = func(_ context.Context, request *workerv1.RecordOpsAuditRequest) (*workerv1.RecordOpsAuditResponse, error) {
		audits = append(audits, request.GetEvent())
		return &workerv1.RecordOpsAuditResponse{SchemaVersion: SchemaVersion}, nil
	}
	oldHash := fixture.server.configState().hash
	candidate := strings.Replace(string(fixture.content), `default_profile = "engineering_v1"`, `default_profile = "alpha_v1"`, 1)
	body := adminJSONBody(t, configReloadRequest{SchemaVersion: SchemaVersion, ExpectedConfigHash: oldHash, ContentType: "application/toml", Content: candidate})
	recorder := fixture.request(http.MethodPost, "/v1/admin/config/reload", body, configAdminToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("reload status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if fixture.server.defaultProfileID() != "alpha_v1" {
		t.Fatalf("default profile = %q", fixture.server.defaultProfileID())
	}
	persisted, err := os.ReadFile(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(persisted) != candidate {
		t.Fatal("persisted config does not match candidate")
	}
	if len(audits) != 2 || audits[0] != configReloadRequested || audits[1] != configReloadApplied {
		t.Fatalf("audits = %v", audits)
	}
}

func TestAdminConfigReloadStaleHashDoesNotPersistOrAudit(t *testing.T) {
	fixture := newConfigReloadFixture(t)
	auditCalls := 0
	fixture.worker.audit = func(_ context.Context, request *workerv1.RecordOpsAuditRequest) (*workerv1.RecordOpsAuditResponse, error) {
		auditCalls++
		return &workerv1.RecordOpsAuditResponse{SchemaVersion: SchemaVersion}, nil
	}
	candidate := strings.Replace(string(fixture.content), `default_profile = "engineering_v1"`, `default_profile = "alpha_v1"`, 1)
	body := adminJSONBody(t, configReloadRequest{SchemaVersion: SchemaVersion, ExpectedConfigHash: strings.Repeat("f", 64), ContentType: "application/toml", Content: candidate})
	recorder := fixture.request(http.MethodPost, "/v1/admin/config/reload", body, configAdminToken)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("stale hash status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if auditCalls != 0 || fixture.server.defaultProfileID() != defaultKnowledgeProfileID {
		t.Fatalf("audit calls = %d, default profile = %q", auditCalls, fixture.server.defaultProfileID())
	}
	persisted, err := os.ReadFile(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(persisted) != string(fixture.content) {
		t.Fatal("stale hash reload changed the config file")
	}
}

func TestAdminConfigReloadRequestedAuditFailurePreventsUpdate(t *testing.T) {
	fixture := newConfigReloadFixture(t)
	fixture.worker.audit = func(_ context.Context, request *workerv1.RecordOpsAuditRequest) (*workerv1.RecordOpsAuditResponse, error) {
		return nil, errors.New("audit unavailable")
	}
	oldHash := fixture.server.configState().hash
	candidate := strings.Replace(string(fixture.content), `default_profile = "engineering_v1"`, `default_profile = "alpha_v1"`, 1)
	body := adminJSONBody(t, configReloadRequest{SchemaVersion: SchemaVersion, ExpectedConfigHash: oldHash, ContentType: "application/toml", Content: candidate})
	recorder := fixture.request(http.MethodPost, "/v1/admin/config/reload", body, configAdminToken)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("audit failure status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if fixture.server.defaultProfileID() != defaultKnowledgeProfileID {
		t.Fatalf("default profile = %q", fixture.server.defaultProfileID())
	}
	persisted, err := os.ReadFile(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(persisted) != string(fixture.content) {
		t.Fatal("requested audit failure changed the config file")
	}
}

func TestProfileReloadDoesNotApplyOnDiskDeploymentConfig(t *testing.T) {
	fixture := newConfigReloadFixture(t)
	oldHash := fixture.server.configState().hash
	changed := strings.Replace(string(fixture.content), `default_mode = "legacy"`, `default_mode = "new"`, 1)
	if err := os.WriteFile(fixture.path, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fixture.server.ReloadProfiles(context.Background()); err != nil {
		t.Fatalf("ReloadProfiles: %v", err)
	}
	if got := fixture.server.configState().hash; got != oldHash {
		t.Fatalf("profile reload changed config hash: got %q, want %q", got, oldHash)
	}
	if got := fixture.server.migrationConfig().DefaultMode; got != "legacy" {
		t.Fatalf("profile reload changed migration mode: %q", got)
	}
}

func TestAdminConfigReloadAppliedAuditFailureReportsApplied(t *testing.T) {
	fixture := newConfigReloadFixture(t)
	var audits []*workerv1.RecordOpsAuditRequest
	fixture.worker.audit = func(_ context.Context, request *workerv1.RecordOpsAuditRequest) (*workerv1.RecordOpsAuditResponse, error) {
		audits = append(audits, request)
		if request.GetEvent() == configReloadApplied {
			return nil, errors.New("audit unavailable")
		}
		return &workerv1.RecordOpsAuditResponse{SchemaVersion: SchemaVersion}, nil
	}
	oldHash := fixture.server.configState().hash
	candidate := strings.Replace(string(fixture.content), `default_profile = "engineering_v1"`, `default_profile = "alpha_v1"`, 1)
	body := adminJSONBody(t, configReloadRequest{SchemaVersion: SchemaVersion, ExpectedConfigHash: oldHash, ContentType: "application/toml", Content: candidate})
	recorder := fixture.request(http.MethodPost, "/v1/admin/config/reload", body, configAdminToken)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if fixture.server.defaultProfileID() != "alpha_v1" {
		t.Fatalf("reload was not applied: %q", fixture.server.defaultProfileID())
	}
	if len(audits) != 3 || audits[2].GetEvent() != configReloadFailed || audits[2].GetDetails().Fields["applied"].GetBoolValue() != true {
		t.Fatalf("audits = %+v", audits)
	}
	var envelope apierr.HTTPEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error == nil || envelope.Error.Details["reload_applied"] != true {
		t.Fatalf("error envelope = %+v", envelope)
	}
}

func TestAdminConfigReloadPersistenceFailureRetainsActive(t *testing.T) {
	fixture := newConfigReloadFixture(t)
	fixture.server.configPath = fixture.dir
	oldHash := fixture.server.configState().hash
	candidate := strings.Replace(string(fixture.content), `default_profile = "engineering_v1"`, `default_profile = "alpha_v1"`, 1)
	body := adminJSONBody(t, configReloadRequest{SchemaVersion: SchemaVersion, ExpectedConfigHash: oldHash, ContentType: "application/toml", Content: candidate})
	recorder := fixture.request(http.MethodPost, "/v1/admin/config/reload", body, configAdminToken)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("persist failure status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if fixture.server.defaultProfileID() != defaultKnowledgeProfileID {
		t.Fatalf("default profile = %q", fixture.server.defaultProfileID())
	}
}
