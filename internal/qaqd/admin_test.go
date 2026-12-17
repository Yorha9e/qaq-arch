package qaqd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/identity"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
)

const (
	adminReadToken      = "admin-read-token-secret"
	adminWriteToken     = "admin-write-token-secret"
	adminAllAccessToken = "admin-all-access-token-secret"
	adminNoScopeToken   = "admin-no-scope-token-secret"
	adminRawProfileText = "raw-profile-content-secret"
	adminReasonText     = "query-secret prompt-secret token-secret"
)

type adminTestFixture struct {
	server   *Server
	worker   *fakeWorker
	provider *kprofile.FileProvider
	dir      string
}

type reloadLockObservingProvider struct {
	kprofile.Provider
	server   *Server
	lockHeld []bool
}

func (p *reloadLockObservingProvider) Load(ctx context.Context, tenantID, projectID, profileID string) (*kprofile.Snapshot, error) {
	held := !p.server.profileReload.TryLock()
	if !held {
		p.server.profileReload.Unlock()
	}
	p.lockHeld = append(p.lockHeld, held)
	return p.Provider.Load(ctx, tenantID, projectID, profileID)
}

func newAdminTestFixture(t *testing.T) *adminTestFixture {
	t.Helper()
	dir := t.TempDir()
	writeAdminKnowledgeProfile(t, dir, "engineering_v1.toml", defaultKnowledgeProfileID, "1.0.0", adminRawProfileText)
	writeAdminKnowledgeProfile(t, dir, "alpha_v1.toml", "alpha_v1", "0.9.0", "alpha profile")
	provider, err := kprofile.NewFileProvider(kprofile.FileConfig{
		Dir:            dir,
		DefaultProfile: defaultKnowledgeProfileID,
	})
	if err != nil {
		t.Fatalf("NewFileProvider: %v", err)
	}
	worker := &fakeWorker{}
	authenticator := identity.NewStaticAuthenticator([]identity.Token{
		{
			Token: adminReadToken,
			Claims: identity.Claims{
				Subject: "admin-reader", TenantID: "tenant-a", Projects: []string{"p1"}, Scopes: []string{"admin:read"},
			},
		},
		{
			Token: adminWriteToken,
			Claims: identity.Claims{
				Subject: "admin-writer", TenantID: "tenant-a", Projects: []string{"p1"}, Scopes: []string{"admin:read", "admin:write"},
			},
		},
		{
			Token: adminAllAccessToken,
			Claims: identity.Claims{
				Subject: "admin-all-access", TenantID: "tenant-a", AllAccess: true,
			},
		},
		{
			Token: adminNoScopeToken,
			Claims: identity.Claims{
				Subject: "ordinary-user", TenantID: "tenant-a",
			},
		},
	})
	server, err := New(Config{
		Authenticator:    authenticator,
		Policy:           &fakePolicyLoader{},
		Profile:          provider,
		ProfileDir:       dir,
		DefaultProfileID: defaultKnowledgeProfileID,
		Worker:           worker,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &adminTestFixture{server: server, worker: worker, provider: provider, dir: dir}
}

func (f *adminTestFixture) request(method, path, body, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("X-Request-ID", "admin-request-1")
	request.Header.Set("X-Trace-ID", "admin-trace-1")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	f.server.AdminHandler().ServeHTTP(recorder, request)
	return recorder
}

func writeAdminKnowledgeProfile(t *testing.T, dir, filename, profileID, version, description string) {
	t.Helper()
	writeAdminKnowledgeProfileWithFresh(t, dir, filename, profileID, version, description, 0.6)
}

func writeAdminKnowledgeProfileWithFresh(t *testing.T, dir, filename, profileID, version, description string, unknownFresh float64) {
	t.Helper()
	content := fmt.Sprintf(`schema_version = "1"
profile_id = %q
profile_version = %q
profile_kind = "governance"
description = %q
[defaults]
missing_coverage = "NOT_COVERED"
unknown_fresh = %v
`, profileID, version, description, unknownFresh)
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}
}

func adminJSONBody(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return string(body)
}

func captureAdminAudits(worker *fakeWorker) *[]*workerv1.RecordOpsAuditRequest {
	audits := &[]*workerv1.RecordOpsAuditRequest{}
	worker.audit = func(_ context.Context, request *workerv1.RecordOpsAuditRequest) (*workerv1.RecordOpsAuditResponse, error) {
		*audits = append(*audits, request)
		return &workerv1.RecordOpsAuditResponse{SchemaVersion: SchemaVersion}, nil
	}
	return audits
}

func TestAdminHandlerRequiresBearerAndScope(t *testing.T) {
	fixture := newAdminTestFixture(t)

	if recorder := fixture.request(http.MethodGet, "/v1/admin/knowledge-profile", "", ""); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder := fixture.request(http.MethodGet, "/v1/admin/knowledge-profile", "", adminNoScopeToken); recorder.Code != http.StatusForbidden {
		t.Fatalf("missing scope status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder := fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/reload", `{}`, adminReadToken); recorder.Code != http.StatusForbidden {
		t.Fatalf("read token reload status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder := fixture.request(http.MethodGet, "/v1/admin/knowledge-profile", "", adminReadToken); recorder.Code != http.StatusOK {
		t.Fatalf("read token list status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestAdminKnowledgeProfileListAndStatus(t *testing.T) {
	fixture := newAdminTestFixture(t)

	recorder := fixture.request(http.MethodGet, "/v1/admin/knowledge-profile", "", adminReadToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var list knowledgeProfileListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.SchemaVersion != SchemaVersion || len(list.Profiles) != 2 {
		t.Fatalf("list response = %+v", list)
	}
	if list.Profiles[0].ProfileID != "alpha_v1" || list.Profiles[1].ProfileID != defaultKnowledgeProfileID {
		t.Fatalf("profiles are not sorted: %+v", list.Profiles)
	}
	for _, profile := range list.Profiles {
		if !sha256Pattern.MatchString(profile.ConfigHash) {
			t.Fatalf("invalid profile config hash: %+v", profile)
		}
	}

	recorder = fixture.request(http.MethodGet, "/v1/admin/knowledge-profile/status?tenant=tenant-a&project=p1&profile=engineering_v1", "", adminReadToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var status kprofile.Snapshot
	if err := json.Unmarshal(recorder.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.SchemaVersion != SchemaVersion || status.ProfileID != defaultKnowledgeProfileID || status.ProfileVersion != "1.0.0" {
		t.Fatalf("status snapshot = %+v", status)
	}
	if status.TenantID != "tenant-a" || status.ProjectID != "p1" || status.ConfigHash == "" {
		t.Fatalf("status snapshot identity = %+v", status)
	}
}

func TestAdminKnowledgeProfileListUsesListerWithoutProfileDir(t *testing.T) {
	fixture := newAdminTestFixture(t)
	fixture.server.profileDir = ""

	recorder := fixture.request(http.MethodGet, "/v1/admin/knowledge-profile", "", adminReadToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var list knowledgeProfileListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Profiles) != 2 {
		t.Fatalf("list response = %+v", list)
	}
}

func TestAdminKnowledgeProfileStatusAuthorization(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		token     string
		want      int
		tenantID  string
		projectID string
	}{
		{name: "default tenant", path: "/v1/admin/knowledge-profile/status?profile=engineering_v1", token: adminReadToken, want: http.StatusOK, tenantID: "tenant-a"},
		{name: "cross tenant", path: "/v1/admin/knowledge-profile/status?tenant=tenant-b&profile=engineering_v1", token: adminReadToken, want: http.StatusForbidden},
		{name: "invisible project", path: "/v1/admin/knowledge-profile/status?tenant=tenant-a&project=p2&profile=engineering_v1", token: adminReadToken, want: http.StatusForbidden},
		{name: "unknown profile", path: "/v1/admin/knowledge-profile/status?tenant=tenant-a&profile=missing_v1", token: adminReadToken, want: http.StatusBadRequest},
		{name: "all access", path: "/v1/admin/knowledge-profile/status?tenant=tenant-b&project=p2&profile=engineering_v1", token: adminAllAccessToken, want: http.StatusOK, tenantID: "tenant-b", projectID: "p2"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAdminTestFixture(t)
			recorder := fixture.request(http.MethodGet, test.path, "", test.token)
			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, test.want, recorder.Body.String())
			}
			if test.want == http.StatusOK {
				var snapshot kprofile.Snapshot
				if err := json.Unmarshal(recorder.Body.Bytes(), &snapshot); err != nil {
					t.Fatal(err)
				}
				if snapshot.TenantID != test.tenantID || snapshot.ProjectID != test.projectID {
					t.Fatalf("snapshot scope = %+v", snapshot)
				}
			}
		})
	}
}

func TestAdminKnowledgeProfileValidate(t *testing.T) {
	fixture := newAdminTestFixture(t)
	content, err := os.ReadFile(filepath.Join(fixture.dir, "engineering_v1.toml"))
	if err != nil {
		t.Fatal(err)
	}
	body := adminJSONBody(t, knowledgeProfileValidateRequest{
		SchemaVersion: SchemaVersion,
		ContentType:   "application/toml",
		Content:       string(content),
	})
	recorder := fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/validate", body, adminWriteToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("validate status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var valid knowledgeProfileValidateResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &valid); err != nil {
		t.Fatal(err)
	}
	if !valid.Valid || len(valid.Errors) != 0 || valid.ConfigHash == nil || !sha256Pattern.MatchString(*valid.ConfigHash) {
		t.Fatalf("valid response = %+v", valid)
	}

	body = adminJSONBody(t, knowledgeProfileValidateRequest{
		SchemaVersion: SchemaVersion,
		ContentType:   "application/toml",
		Content:       "schema_version = \"1\"\nunknown = true\n",
	})
	recorder = fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/validate", body, adminWriteToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("invalid candidate status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var invalid knowledgeProfileValidateResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &invalid); err != nil {
		t.Fatal(err)
	}
	if invalid.Valid || len(invalid.Errors) != 1 || invalid.Errors[0].Code == "" || invalid.Errors[0].Message == "" || invalid.ConfigHash != nil {
		t.Fatalf("invalid response = %+v", invalid)
	}

	body = adminJSONBody(t, knowledgeProfileValidateRequest{
		SchemaVersion: SchemaVersion,
		ContentType:   "application/toml",
		Content:       "schema_version =",
	})
	recorder = fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/validate", body, adminWriteToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("malformed candidate status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &invalid); err != nil {
		t.Fatal(err)
	}
	if invalid.Valid || len(invalid.Errors) != 1 || invalid.Errors[0].Code != "invalid_toml" || invalid.Errors[0].Line <= 0 {
		t.Fatalf("malformed response = %+v", invalid)
	}

	body = adminJSONBody(t, knowledgeProfileValidateRequest{SchemaVersion: SchemaVersion, ContentType: "text/plain", Content: string(content)})
	if recorder := fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/validate", body, adminWriteToken); recorder.Code != http.StatusBadRequest {
		t.Fatalf("wrong content type status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestAdminKnowledgeProfileReloadAuthorization(t *testing.T) {
	tests := []struct {
		name  string
		input knowledgeProfileReloadRequest
		want  int
	}{
		{name: "cross tenant", input: knowledgeProfileReloadRequest{TenantID: "tenant-b"}, want: http.StatusForbidden},
		{name: "invisible project", input: knowledgeProfileReloadRequest{TenantID: "tenant-a", ProjectID: "p2"}, want: http.StatusForbidden},
		{name: "unknown profile", input: knowledgeProfileReloadRequest{TenantID: "tenant-a", ProfileID: "missing_v1"}, want: http.StatusBadRequest},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAdminTestFixture(t)
			audits := captureAdminAudits(fixture.worker)
			test.input.SchemaVersion = SchemaVersion
			test.input.ExpectedConfigHash = strings.Repeat("a", 64)
			body := adminJSONBody(t, test.input)
			recorder := fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/reload", body, adminWriteToken)
			if recorder.Code != test.want {
				t.Fatalf("reload status = %d, want %d, body = %s", recorder.Code, test.want, recorder.Body.String())
			}
			if len(*audits) != 0 {
				t.Fatalf("rejected reload recorded %d audits", len(*audits))
			}
		})
	}
}

func TestAdminKnowledgeProfileReloadAllAccessCanSelectTenant(t *testing.T) {
	fixture := newAdminTestFixture(t)
	audits := captureAdminAudits(fixture.worker)
	oldSnapshot, err := fixture.provider.Load(context.Background(), "tenant-b", "p2", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	writeAdminKnowledgeProfileWithFresh(t, fixture.dir, "engineering_v1.toml", defaultKnowledgeProfileID, "2.0.0", adminRawProfileText, 0.7)
	body := adminJSONBody(t, knowledgeProfileReloadRequest{
		SchemaVersion:      SchemaVersion,
		ExpectedConfigHash: oldSnapshot.ConfigHash,
		TenantID:           "tenant-b",
		ProjectID:          "p2",
	})
	recorder := fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/reload", body, adminAllAccessToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("reload status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var reloaded kprofile.Snapshot
	if err := json.Unmarshal(recorder.Body.Bytes(), &reloaded); err != nil {
		t.Fatal(err)
	}
	if reloaded.TenantID != "tenant-b" || reloaded.ProjectID != "p2" || reloaded.ProfileVersion != "2.0.0" {
		t.Fatalf("reloaded snapshot = %+v", reloaded)
	}
	if len(*audits) != 2 {
		t.Fatalf("audit count = %d, want 2", len(*audits))
	}
	for _, audit := range *audits {
		if audit.Details.Fields["tenant_id"].GetStringValue() != "tenant-b" ||
			audit.Details.Fields["project_id"].GetStringValue() != "p2" ||
			audit.Details.Fields["profile_id"].GetStringValue() != defaultKnowledgeProfileID {
			t.Fatalf("audit selection details = %+v", audit.Details)
		}
	}
}

func TestAdminKnowledgeProfileReloadHashCheckAndReloadHoldLock(t *testing.T) {
	fixture := newAdminTestFixture(t)
	captureAdminAudits(fixture.worker)
	oldSnapshot, err := fixture.provider.Load(context.Background(), "tenant-a", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	observer := &reloadLockObservingProvider{Provider: fixture.server.profile, server: fixture.server}
	fixture.server.profile = observer
	writeAdminKnowledgeProfileWithFresh(t, fixture.dir, "engineering_v1.toml", defaultKnowledgeProfileID, "2.0.0", adminRawProfileText, 0.7)
	body := adminJSONBody(t, knowledgeProfileReloadRequest{
		SchemaVersion:      SchemaVersion,
		ExpectedConfigHash: oldSnapshot.ConfigHash,
	})
	recorder := fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/reload", body, adminWriteToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("reload status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if len(observer.lockHeld) < 3 {
		t.Fatalf("profile load calls = %d, want hash check and reload loads", len(observer.lockHeld))
	}
	for index, held := range observer.lockHeld {
		if !held {
			t.Fatalf("profile load %d ran without the reload lock", index)
		}
	}
}

func TestAdminKnowledgeProfileReloadSuccessAuditsIdentitiesWithoutSensitiveDetails(t *testing.T) {
	fixture := newAdminTestFixture(t)
	audits := captureAdminAudits(fixture.worker)
	oldSnapshot, err := fixture.provider.Load(context.Background(), "tenant-a", "p1", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	writeAdminKnowledgeProfileWithFresh(t, fixture.dir, "engineering_v1.toml", defaultKnowledgeProfileID, "2.0.0", adminRawProfileText, 0.7)

	body := adminJSONBody(t, knowledgeProfileReloadRequest{
		SchemaVersion:      SchemaVersion,
		ExpectedConfigHash: oldSnapshot.ConfigHash,
		ProjectID:          "p1",
	})
	recorder := fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/reload", body, adminWriteToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("reload status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var reloaded kprofile.Snapshot
	if err := json.Unmarshal(recorder.Body.Bytes(), &reloaded); err != nil {
		t.Fatal(err)
	}
	if reloaded.ProfileVersion != "2.0.0" || reloaded.ConfigHash == oldSnapshot.ConfigHash {
		t.Fatalf("reloaded snapshot = %+v", reloaded)
	}
	if reloaded.TenantID != "tenant-a" || reloaded.ProjectID != "p1" {
		t.Fatalf("reloaded snapshot scope = %+v", reloaded)
	}
	if len(*audits) != 2 {
		t.Fatalf("audit count = %d, want 2", len(*audits))
	}
	if (*audits)[0].Event != knowledgeProfileReloadRequested || (*audits)[1].Event != knowledgeProfileReloadApplied {
		t.Fatalf("audit events = %q, %q", (*audits)[0].Event, (*audits)[1].Event)
	}
	for _, audit := range *audits {
		if audit.Actor != "admin-writer" || audit.Context.ActorOrServiceIdentity != "admin-writer" {
			t.Fatalf("audit actor = %+v", audit)
		}
		if audit.Context.RequestId != "admin-request-1" || audit.Context.TraceId != "admin-trace-1" || audit.Context.TenantId != "tenant-a" {
			t.Fatalf("audit context = %+v", audit.Context)
		}
		if audit.SchemaVersion != SchemaVersion {
			t.Fatalf("audit schema version = %q", audit.SchemaVersion)
		}
		if audit.Details.Fields["tenant_id"].GetStringValue() != "tenant-a" ||
			audit.Details.Fields["project_id"].GetStringValue() != "p1" ||
			audit.Details.Fields["profile_id"].GetStringValue() != defaultKnowledgeProfileID {
			t.Fatalf("audit selection details = %+v", audit.Details)
		}
		details, err := json.Marshal(audit.Details.AsMap())
		if err != nil {
			t.Fatal(err)
		}
		for _, sensitive := range []string{adminWriteToken, adminRawProfileText, "query-secret", "prompt-secret"} {
			if strings.Contains(string(details), sensitive) {
				t.Fatalf("audit details contain %q: %s", sensitive, details)
			}
		}
	}
	if (*audits)[0].Details.Fields["old_knowledge_config_hash"].GetStringValue() != oldSnapshot.ConfigHash {
		t.Fatalf("requested audit details = %+v", (*audits)[0].Details)
	}
	if (*audits)[1].Details.Fields["new_knowledge_config_hash"].GetStringValue() != reloaded.ConfigHash {
		t.Fatalf("applied audit details = %+v", (*audits)[1].Details)
	}
}

func TestAdminKnowledgeProfileReloadHashMismatchDoesNotAuditOrReload(t *testing.T) {
	fixture := newAdminTestFixture(t)
	audits := captureAdminAudits(fixture.worker)
	body := adminJSONBody(t, knowledgeProfileReloadRequest{
		SchemaVersion:      SchemaVersion,
		ExpectedConfigHash: strings.Repeat("f", 64),
	})
	recorder := fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/reload", body, adminWriteToken)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("hash mismatch status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if len(*audits) != 0 {
		t.Fatalf("hash mismatch recorded %d audits", len(*audits))
	}
	snapshot, err := fixture.provider.Load(context.Background(), "tenant-a", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ProfileVersion != "1.0.0" {
		t.Fatalf("hash mismatch reloaded profile: %+v", snapshot)
	}
}

func TestAdminKnowledgeProfileReloadRequestedAuditFailurePreventsReload(t *testing.T) {
	fixture := newAdminTestFixture(t)
	oldSnapshot, err := fixture.provider.Load(context.Background(), "tenant-a", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	auditCalls := 0
	fixture.worker.audit = func(context.Context, *workerv1.RecordOpsAuditRequest) (*workerv1.RecordOpsAuditResponse, error) {
		auditCalls++
		return nil, errors.New("audit unavailable")
	}
	writeAdminKnowledgeProfileWithFresh(t, fixture.dir, "engineering_v1.toml", defaultKnowledgeProfileID, "2.0.0", adminRawProfileText, 0.7)
	body := adminJSONBody(t, knowledgeProfileReloadRequest{SchemaVersion: SchemaVersion, ExpectedConfigHash: oldSnapshot.ConfigHash})
	recorder := fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/reload", body, adminWriteToken)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("requested audit failure status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if auditCalls != 1 {
		t.Fatalf("audit calls = %d, want 1", auditCalls)
	}
	retained, err := fixture.provider.Load(context.Background(), "tenant-a", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if retained.ConfigHash != oldSnapshot.ConfigHash || retained.ProfileVersion != "1.0.0" {
		t.Fatalf("requested audit failure reloaded profile: %+v", retained)
	}
}

func TestAdminKnowledgeProfileReloadAppliedAuditFailureIsReportedAndFailedAuditAttempted(t *testing.T) {
	fixture := newAdminTestFixture(t)
	audits := captureAdminAudits(fixture.worker)
	oldSnapshot, err := fixture.provider.Load(context.Background(), "tenant-a", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	writeAdminKnowledgeProfileWithFresh(t, fixture.dir, "engineering_v1.toml", defaultKnowledgeProfileID, "2.0.0", adminRawProfileText, 0.7)
	fixture.worker.audit = func(_ context.Context, request *workerv1.RecordOpsAuditRequest) (*workerv1.RecordOpsAuditResponse, error) {
		*audits = append(*audits, request)
		if request.Event == knowledgeProfileReloadApplied {
			return nil, errors.New("applied audit unavailable")
		}
		return &workerv1.RecordOpsAuditResponse{SchemaVersion: SchemaVersion}, nil
	}
	body := adminJSONBody(t, knowledgeProfileReloadRequest{SchemaVersion: SchemaVersion, ExpectedConfigHash: oldSnapshot.ConfigHash})
	recorder := fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/reload", body, adminWriteToken)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("applied audit failure status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if len(*audits) != 3 || (*audits)[0].Event != knowledgeProfileReloadRequested || (*audits)[1].Event != knowledgeProfileReloadApplied || (*audits)[2].Event != knowledgeProfileReloadFailed {
		t.Fatalf("audit events = %+v", *audits)
	}
	if (*audits)[2].Details.Fields["error_code"].GetStringValue() != knowledgeProfileReloadAuditFailedCode {
		t.Fatalf("failed audit details = %+v", (*audits)[2].Details)
	}
	reloaded, err := fixture.provider.Load(context.Background(), "tenant-a", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.ProfileVersion != "2.0.0" {
		t.Fatalf("applied audit failure rolled back profile: %+v", reloaded)
	}
	var envelope apierr.HTTPEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error == nil || envelope.Error.Details["reload_applied"] != true {
		t.Fatalf("applied audit failure envelope = %+v", envelope)
	}
}

func TestAdminKnowledgeProfileReloadFailureRecordsFailedAudit(t *testing.T) {
	fixture := newAdminTestFixture(t)
	audits := captureAdminAudits(fixture.worker)
	oldSnapshot, err := fixture.provider.Load(context.Background(), "tenant-a", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.dir, "engineering_v1.toml"), []byte("schema_version = \"1\"\nunknown = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := adminJSONBody(t, knowledgeProfileReloadRequest{SchemaVersion: SchemaVersion, ExpectedConfigHash: oldSnapshot.ConfigHash})
	recorder := fixture.request(http.MethodPost, "/v1/admin/knowledge-profile/reload", body, adminWriteToken)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("reload failure status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if len(*audits) != 2 || (*audits)[0].Event != knowledgeProfileReloadRequested || (*audits)[1].Event != knowledgeProfileReloadFailed {
		t.Fatalf("audit events = %+v", *audits)
	}
	retained, err := fixture.provider.Load(context.Background(), "tenant-a", "", defaultKnowledgeProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if retained.ConfigHash != oldSnapshot.ConfigHash {
		t.Fatalf("failed reload changed active profile: %+v", retained)
	}
}

func TestAdminJobGetUsesAdminWorkerAndAllowsCrossActorSameTenant(t *testing.T) {
	fixture := newAdminTestFixture(t)
	businessGetCalls := 0
	fixture.worker.get = func(context.Context, *workerv1.GetJobRequest) (*workerv1.GetJobResponse, error) {
		businessGetCalls++
		return nil, errors.New("business GetJob must not be called")
	}
	job := traceTestJob(nil, workerv1.JobType_JOB_TYPE_INGEST, workerv1.JobState_JOB_STATE_FAILED)
	job.Context.ActorOrServiceIdentity = "another-actor"
	fixture.worker.adminGet = func(_ context.Context, request *workerv1.GetJobRequest) (*workerv1.GetJobResponse, error) {
		if request.JobId != "job-trace" || request.Context.TenantId != "tenant-a" {
			t.Fatalf("admin get request = %+v", request)
		}
		return &workerv1.GetJobResponse{Job: job, SchemaVersion: SchemaVersion}, nil
	}
	recorder := fixture.request(http.MethodGet, "/v1/admin/jobs/job-trace", "", adminReadToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("admin job get status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if businessGetCalls != 0 {
		t.Fatalf("business GetJob calls = %d, want 0", businessGetCalls)
	}
	var view jobStatusView
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.JobID != "job-trace" || view.Status != "failed" || view.SchemaVersion != SchemaVersion {
		t.Fatalf("admin job view = %+v", view)
	}
}

func TestAdminJobGetRejectsCrossTenantWorkerResponse(t *testing.T) {
	fixture := newAdminTestFixture(t)
	job := traceTestJob(nil, workerv1.JobType_JOB_TYPE_INGEST, workerv1.JobState_JOB_STATE_FAILED)
	job.Context.TenantId = "tenant-b"
	fixture.worker.adminGet = func(context.Context, *workerv1.GetJobRequest) (*workerv1.GetJobResponse, error) {
		return &workerv1.GetJobResponse{Job: job, SchemaVersion: SchemaVersion}, nil
	}
	recorder := fixture.request(http.MethodGet, "/v1/admin/jobs/job-trace", "", adminReadToken)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("admin job get status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestAdminJobRetryDoesNotDuplicateWorkerAudits(t *testing.T) {
	fixture := newAdminTestFixture(t)
	audits := captureAdminAudits(fixture.worker)
	retryCalls := 0
	fixture.worker.retry = func(_ context.Context, request *workerv1.RetryJobRequest) (*workerv1.RetryJobResponse, error) {
		retryCalls++
		if request.Reason != adminReasonText || request.JobId != "job-trace" {
			t.Fatalf("retry request = %+v", request)
		}
		return &workerv1.RetryJobResponse{
			Job:           traceTestJob(request.Context, workerv1.JobType_JOB_TYPE_INGEST, workerv1.JobState_JOB_STATE_VALIDATING),
			SchemaVersion: SchemaVersion,
		}, nil
	}
	body := adminJSONBody(t, adminRetryJobRequest{
		SchemaVersion: SchemaVersion,
		Context:       &requestContextInput{ProjectID: "p1"},
		JobID:         "job-trace",
		Reason:        adminReasonText,
	})
	recorder := fixture.request(http.MethodPost, "/v1/admin/jobs/job-trace/retry", body, adminWriteToken)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("retry status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if retryCalls != 1 || len(*audits) != 0 {
		t.Fatalf("retry calls = %d, qaqd audits = %d", retryCalls, len(*audits))
	}
	var view jobStatusView
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.JobID != "job-trace" || view.Status != "validating" {
		t.Fatalf("retry view = %+v", view)
	}
}

func TestAdminJobRetryRejectsMissingOrMismatchedJobID(t *testing.T) {
	tests := []struct {
		name  string
		jobID string
		want  int
	}{
		{name: "missing", want: http.StatusBadRequest},
		{name: "invalid", jobID: "bad job", want: http.StatusBadRequest},
		{name: "mismatch", jobID: "job-other", want: http.StatusConflict},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAdminTestFixture(t)
			audits := captureAdminAudits(fixture.worker)
			retryCalls := 0
			fixture.worker.retry = func(context.Context, *workerv1.RetryJobRequest) (*workerv1.RetryJobResponse, error) {
				retryCalls++
				return nil, errors.New("retry must not be called")
			}
			body := adminJSONBody(t, adminRetryJobRequest{
				SchemaVersion: SchemaVersion,
				Context:       &requestContextInput{ProjectID: "p1"},
				JobID:         test.jobID,
				Reason:        "retry requested",
			})
			recorder := fixture.request(http.MethodPost, "/v1/admin/jobs/job-trace/retry", body, adminWriteToken)
			if recorder.Code != test.want {
				t.Fatalf("retry status = %d, want %d, body = %s", recorder.Code, test.want, recorder.Body.String())
			}
			if retryCalls != 0 || len(*audits) != 0 {
				t.Fatalf("retry calls = %d, qaqd audits = %d", retryCalls, len(*audits))
			}
		})
	}
}

func TestAdminJobRetryWorkerFailureMapsErrorWithoutQAQDAudit(t *testing.T) {
	fixture := newAdminTestFixture(t)
	audits := captureAdminAudits(fixture.worker)
	fixture.worker.retry = func(context.Context, *workerv1.RetryJobRequest) (*workerv1.RetryJobResponse, error) {
		return nil, apierr.New(apierr.CodeConflict, "job is not retryable")
	}
	body := adminJSONBody(t, adminRetryJobRequest{
		SchemaVersion: SchemaVersion,
		Context:       &requestContextInput{ProjectID: "p1"},
		JobID:         "job-trace",
		Reason:        "retry requested",
	})
	recorder := fixture.request(http.MethodPost, "/v1/admin/jobs/job-trace/retry", body, adminWriteToken)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("retry failure status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if len(*audits) != 0 {
		t.Fatalf("worker failure recorded %d qaqd audits", len(*audits))
	}
}
