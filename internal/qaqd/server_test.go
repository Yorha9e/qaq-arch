package qaqd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/identity"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
	"github.com/Yorha9e/qaq-arch/internal/policy"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type fakePolicyLoader struct {
	profile policy.Profile
	err     error
}

func (f *fakePolicyLoader) Resolve(_ context.Context, tenantID, projectID, policyID string) (*policy.Snapshot, error) {
	if f.err != nil {
		return nil, f.err
	}
	profile := f.profile
	if profile.PolicyID == "" {
		profile = policy.DefaultProfile()
	}
	if policyID != "" {
		profile.PolicyID = policyID
	}
	return &policy.Snapshot{
		Profile: profile, TenantID: tenantID, ProjectID: projectID,
		PolicyVersion: "v1", ConfigHash: strings.Repeat("a", 64),
	}, nil
}

type fakeProfileLoader struct {
	snapshots map[string]*kprofile.Snapshot
	err       error
	calls     int
	tenantID  string
	projectID string
	profileID string
}

func (f *fakeProfileLoader) Load(_ context.Context, tenantID, projectID, profileID string) (*kprofile.Snapshot, error) {
	f.calls++
	f.tenantID = tenantID
	f.projectID = projectID
	f.profileID = profileID
	if f.err != nil {
		return nil, f.err
	}
	selected := profileID
	if selected == "" {
		selected = defaultKnowledgeProfileID
	}
	snapshot, ok := f.snapshots[selected]
	if !ok {
		if selected != defaultKnowledgeProfileID {
			return nil, fmt.Errorf("%w: %s", kprofile.ErrUnknownProfile, selected)
		}
		snapshot = &kprofile.Snapshot{ProfileID: defaultKnowledgeProfileID}
	}
	clone := *snapshot
	if clone.ProfileID == "" {
		clone.ProfileID = selected
	}
	if clone.ProfileVersion == "" {
		clone.ProfileVersion = "v1"
	}
	if clone.ConfigHash == "" {
		clone.ConfigHash = strings.Repeat("b", 64)
	}
	if clone.TenantID == "" {
		clone.TenantID = tenantID
	}
	if clone.ProjectID == "" {
		clone.ProjectID = projectID
	}
	return &clone, nil
}

func (f *fakeProfileLoader) Reload(context.Context) error { return nil }

type fakeEmbedder struct {
	calls int
	err   error
}

func (f *fakeEmbedder) Embed(context.Context, string) ([]float32, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return []float32{1, 0, 0, 0}, nil
}
func (f *fakeEmbedder) EmbedBatch(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index := range texts {
		vector, err := f.Embed(context.Background(), texts[index])
		if err != nil {
			return nil, err
		}
		out[index] = vector
	}
	return out, nil
}
func (f *fakeEmbedder) Model() string  { return "deterministic-dev" }
func (f *fakeEmbedder) Dimension() int { return 4 }

type fakeIndex struct {
	search        func(context.Context, *indexv1.SearchRequest) (*indexv1.SearchResponse, error)
	fetchEvidence func(context.Context, *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error)
	fetchDocument func(context.Context, *indexv1.FetchDocumentRequest) (*indexv1.FetchDocumentResponse, error)
	getSnapshot   func(context.Context, *indexv1.GetSnapshotRequest) (*indexv1.GetSnapshotResponse, error)
}

func (f *fakeIndex) Search(ctx context.Context, request *indexv1.SearchRequest, _ ...grpc.CallOption) (*indexv1.SearchResponse, error) {
	if f.search == nil {
		return nil, errors.New("unexpected Search call")
	}
	return f.search(ctx, request)
}
func (f *fakeIndex) FetchEvidence(ctx context.Context, request *indexv1.FetchEvidenceRequest, _ ...grpc.CallOption) (*indexv1.FetchEvidenceResponse, error) {
	if f.fetchEvidence == nil {
		return nil, errors.New("unexpected FetchEvidence call")
	}
	return f.fetchEvidence(ctx, request)
}
func (f *fakeIndex) FetchDocument(ctx context.Context, request *indexv1.FetchDocumentRequest, _ ...grpc.CallOption) (*indexv1.FetchDocumentResponse, error) {
	if f.fetchDocument == nil {
		return nil, errors.New("unexpected FetchDocument call")
	}
	return f.fetchDocument(ctx, request)
}
func (f *fakeIndex) GetSnapshot(ctx context.Context, request *indexv1.GetSnapshotRequest, _ ...grpc.CallOption) (*indexv1.GetSnapshotResponse, error) {
	if f.getSnapshot == nil {
		return nil, errors.New("unexpected GetSnapshot call")
	}
	return f.getSnapshot(ctx, request)
}

type fakeWorker struct {
	submit        func(context.Context, *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error)
	createUpload  func(context.Context, *workerv1.CreateUploadSessionRequest) (*workerv1.CreateUploadSessionResponse, error)
	uploadFile    func(context.Context, *workerv1.UploadFileRequest) (*workerv1.UploadFileResponse, error)
	commitUpload  func(context.Context, *workerv1.CommitUploadRequest) (*workerv1.CommitUploadResponse, error)
	getUpload     func(context.Context, *workerv1.GetUploadSessionRequest) (*workerv1.GetUploadSessionResponse, error)
	get           func(context.Context, *workerv1.GetJobRequest) (*workerv1.GetJobResponse, error)
	adminGet      func(context.Context, *workerv1.GetJobRequest) (*workerv1.GetJobResponse, error)
	cancel        func(context.Context, *workerv1.CancelJobRequest) (*workerv1.CancelJobResponse, error)
	lookup        func(context.Context, *workerv1.FindJobByIdempotencyKeyRequest) (*workerv1.FindJobByIdempotencyKeyResponse, error)
	retry         func(context.Context, *workerv1.RetryJobRequest) (*workerv1.RetryJobResponse, error)
	listSnapshots func(context.Context, *workerv1.ListSnapshotManifestsRequest) (*workerv1.ListSnapshotManifestsResponse, error)
	audit         func(context.Context, *workerv1.RecordOpsAuditRequest) (*workerv1.RecordOpsAuditResponse, error)
}

func (f *fakeWorker) SubmitJob(ctx context.Context, request *workerv1.SubmitJobRequest, _ ...grpc.CallOption) (*workerv1.SubmitJobResponse, error) {
	if f.submit == nil {
		return nil, errors.New("unexpected SubmitJob call")
	}
	return f.submit(ctx, request)
}
func (f *fakeWorker) CreateUploadSession(ctx context.Context, request *workerv1.CreateUploadSessionRequest, _ ...grpc.CallOption) (*workerv1.CreateUploadSessionResponse, error) {
	if f.createUpload == nil {
		return nil, errors.New("unexpected CreateUploadSession call")
	}
	return f.createUpload(ctx, request)
}
func (f *fakeWorker) UploadFile(ctx context.Context, request *workerv1.UploadFileRequest, _ ...grpc.CallOption) (*workerv1.UploadFileResponse, error) {
	if f.uploadFile == nil {
		return nil, errors.New("unexpected UploadFile call")
	}
	return f.uploadFile(ctx, request)
}
func (f *fakeWorker) CommitUpload(ctx context.Context, request *workerv1.CommitUploadRequest, _ ...grpc.CallOption) (*workerv1.CommitUploadResponse, error) {
	if f.commitUpload == nil {
		return nil, errors.New("unexpected CommitUpload call")
	}
	return f.commitUpload(ctx, request)
}
func (f *fakeWorker) GetUploadSession(ctx context.Context, request *workerv1.GetUploadSessionRequest, _ ...grpc.CallOption) (*workerv1.GetUploadSessionResponse, error) {
	if f.getUpload == nil {
		return nil, errors.New("unexpected GetUploadSession call")
	}
	return f.getUpload(ctx, request)
}
func (f *fakeWorker) GetJob(ctx context.Context, request *workerv1.GetJobRequest, _ ...grpc.CallOption) (*workerv1.GetJobResponse, error) {
	if f.get == nil {
		return nil, errors.New("unexpected GetJob call")
	}
	return f.get(ctx, request)
}
func (f *fakeWorker) AdminGetJob(ctx context.Context, request *workerv1.GetJobRequest, _ ...grpc.CallOption) (*workerv1.GetJobResponse, error) {
	if f.adminGet == nil {
		return nil, errors.New("unexpected AdminGetJob call")
	}
	return f.adminGet(ctx, request)
}
func (f *fakeWorker) CancelJob(ctx context.Context, request *workerv1.CancelJobRequest, _ ...grpc.CallOption) (*workerv1.CancelJobResponse, error) {
	if f.cancel == nil {
		return nil, errors.New("unexpected CancelJob call")
	}
	return f.cancel(ctx, request)
}
func (f *fakeWorker) FindJobByIdempotencyKey(ctx context.Context, request *workerv1.FindJobByIdempotencyKeyRequest, _ ...grpc.CallOption) (*workerv1.FindJobByIdempotencyKeyResponse, error) {
	if f.lookup == nil {
		return nil, errors.New("unexpected FindJobByIdempotencyKey call")
	}
	return f.lookup(ctx, request)
}
func (f *fakeWorker) RetryJob(ctx context.Context, request *workerv1.RetryJobRequest, _ ...grpc.CallOption) (*workerv1.RetryJobResponse, error) {
	if f.retry == nil {
		return nil, errors.New("unexpected RetryJob call")
	}
	return f.retry(ctx, request)
}
func (f *fakeWorker) ListSnapshotManifests(ctx context.Context, request *workerv1.ListSnapshotManifestsRequest, _ ...grpc.CallOption) (*workerv1.ListSnapshotManifestsResponse, error) {
	if f.listSnapshots == nil {
		return nil, errors.New("unexpected ListSnapshotManifests call")
	}
	return f.listSnapshots(ctx, request)
}
func (f *fakeWorker) RecordOpsAudit(ctx context.Context, request *workerv1.RecordOpsAuditRequest, _ ...grpc.CallOption) (*workerv1.RecordOpsAuditResponse, error) {
	if f.audit == nil {
		return nil, errors.New("unexpected RecordOpsAudit call")
	}
	return f.audit(ctx, request)
}

type testFixture struct {
	server   *Server
	index    *fakeIndex
	worker   *fakeWorker
	embedder *fakeEmbedder
	profile  *fakeProfileLoader
}

func newTestFixture(t *testing.T) *testFixture {
	t.Helper()
	index := &fakeIndex{}
	worker := &fakeWorker{}
	embedder := &fakeEmbedder{}
	profile := &fakeProfileLoader{}
	authenticator := identity.NewStaticAuthenticator([]identity.Token{{
		Token: "secret",
		Claims: identity.Claims{
			Subject: "user-1", TenantID: "tenant-a", Projects: []string{"p1"},
			Orgs: []string{"o1"}, GlobalWrite: true,
		},
	}})
	server, err := New(Config{
		Authenticator: authenticator,
		Policy:        &fakePolicyLoader{},
		Profile:       profile,
		Embedder:      embedder,
		Index:         index,
		Worker:        worker,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return &testFixture{server: server, index: index, worker: worker, embedder: embedder, profile: profile}
}

func (f *testFixture) request(method, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer secret")
	request.Header.Set("X-Request-ID", "req-1")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(recorder, request)
	return recorder
}

func TestLegacyRetrieveRejectsFilterOutsideWhitelist(t *testing.T) {
	fixture := newTestFixture(t)
	indexCalled := false
	fixture.index.search = func(context.Context, *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		indexCalled = true
		return &indexv1.SearchResponse{}, nil
	}
	recorder := fixture.request(http.MethodPost, "/v1/retrieve", `{"query":"hello","filter":{"tenant_id":"tenant-a"}}`)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var envelope apierr.HTTPEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error == nil || envelope.Error.Code != apierr.CodeUnsupportedFilter {
		t.Fatalf("error = %+v", envelope.Error)
	}
	if indexCalled {
		t.Fatal("index was called for an unsupported filter")
	}
}

func TestSearchEnforcesTenantIsolation(t *testing.T) {
	fixture := newTestFixture(t)
	indexCalled := false
	fixture.index.search = func(context.Context, *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		indexCalled = true
		return &indexv1.SearchResponse{}, nil
	}
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-b","project_id":"","org_id":"","policy_id":"default"},"query_text":"hello"}`
	recorder := fixture.request(http.MethodPost, "/v1/search", body)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if indexCalled || fixture.embedder.calls != 0 {
		t.Fatal("cross-tenant request reached an upstream dependency")
	}
}

func TestBuildContextRejectsReservedOpsTenant(t *testing.T) {
	server := &Server{policy: &fakePolicyLoader{err: errors.New("policy loader must not be called")}, profile: &fakeProfileLoader{}}
	tests := []struct {
		name   string
		claims identity.Claims
		input  *requestContextInput
	}{
		{
			name:   "claims",
			claims: identity.Claims{Subject: "ops-user", TenantID: "qaq-ops"},
		},
		{
			name:   "matching request",
			claims: identity.Claims{Subject: "ops-user", TenantID: "qaq-ops"},
			input:  &requestContextInput{TenantID: "qaq-ops"},
		},
		{
			name:   "request",
			claims: identity.Claims{Subject: "user-1", TenantID: "tenant-a"},
			input:  &requestContextInput{TenantID: "qaq-ops"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := transport.WithClaims(context.Background(), test.claims)
			_, _, err := server.buildContext(ctx, test.input, "", "")
			if err == nil || !strings.Contains(err.Error(), "reserved for operational audit") {
				t.Fatalf("buildContext error = %v", err)
			}
			var envelope *apierr.Error
			if !errors.As(err, &envelope) || envelope.Code != apierr.CodeForbidden {
				t.Fatalf("buildContext error = %#v, want forbidden", err)
			}
		})
	}
}

func TestSearchRejectsCrossTenantIndexResponse(t *testing.T) {
	fixture := newTestFixture(t)
	fixture.index.search = func(_ context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		return &indexv1.SearchResponse{
			Context: request.Context,
			Representatives: []*indexv1.Representative{{
				ChunkId: "chunk-1", EntryId: "entry-1", EvidenceId: "evidence-1",
				TenantId: "tenant-b", Scope: "global", Text: "secret", Qualified: true,
			}},
		}, nil
	}
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"","org_id":"","policy_id":"default"},"query_text":"hello"}`
	recorder := fixture.request(http.MethodPost, "/v1/search", body)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestDefaultPolicyDoesNotTruncateSearchText(t *testing.T) {
	fixture := newTestFixture(t)
	longText := strings.Repeat("knowledge", 1000)
	var requestedLimit int32
	fixture.index.search = func(_ context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		requestedLimit = request.SearchInlineTextMaxChars
		return &indexv1.SearchResponse{
			Context: request.Context, IndexVersion: "index-1", PolicyVersion: "v1",
			PoolSize: 1,
			Representatives: []*indexv1.Representative{{
				ChunkId: "chunk-1", EntryId: "entry-1", EvidenceId: "evidence-1", Rank: 1,
				TenantId: "tenant-a", Scope: "global", Text: longText, TextSha256: sha256Hex(longText),
				Qualified: true, Status: "active", Version: 1, SourceType: "formal",
				SourceRef: "doc.md#section~0", AnchorState: "resolved",
			}},
		}, nil
	}
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"","org_id":"","policy_id":"default"},"query_text":"hello"}`
	recorder := fixture.request(http.MethodPost, "/v1/search", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if requestedLimit != 0 {
		t.Fatalf("SearchInlineTextMaxChars = %d, want 0", requestedLimit)
	}
	var response struct {
		EvidenceBundle struct {
			Evidence []struct {
				Text string `json:"text"`
			} `json:"evidence"`
		} `json:"evidence_bundle"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.EvidenceBundle.Evidence) != 1 || response.EvidenceBundle.Evidence[0].Text != longText {
		t.Fatal("default policy truncated or lost search text")
	}
}

func TestLegacyIngestTimeoutPreservesJobID(t *testing.T) {
	fixture := newTestFixture(t)
	fixture.worker.submit = func(context.Context, *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error) {
		return nil, apierr.New(apierr.CodeLegacySyncTimeout, "timeout").WithDetail("job_id", "job-1")
	}
	body := `{"schema_version":"1","path":"doc.md","format":"md","content":"hello","scope":"global","project_id":"","source_type":"formal"}`
	recorder := fixture.request(http.MethodPost, "/v1/ingest", body)
	if recorder.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var envelope apierr.HTTPEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error == nil || envelope.Error.Code != apierr.CodeLegacySyncTimeout || envelope.Error.Details["job_id"] != "job-1" {
		t.Fatalf("error = %+v", envelope.Error)
	}
}

func TestSearchFailureIsClosed(t *testing.T) {
	fixture := newTestFixture(t)
	fixture.index.search = func(context.Context, *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		return nil, errors.New("index exploded")
	}
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"","org_id":"","policy_id":"default"},"query_text":"hello"}`
	recorder := fixture.request(http.MethodPost, "/v1/search", body)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var envelope apierr.HTTPEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error == nil || envelope.Error.Code != apierr.CodeIndexUnavailable {
		t.Fatalf("error = %+v", envelope.Error)
	}
}

func TestCreateFeedbackJobConvertsProtoPayload(t *testing.T) {
	fixture := newTestFixture(t)
	var captured *workerv1.SubmitJobRequest
	fixture.worker.submit = func(_ context.Context, request *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error) {
		captured = request
		now := timestamppb.Now()
		return &workerv1.SubmitJobResponse{
			JobId: "job-1",
			Job: &workerv1.JobStatus{
				JobId: "job-1", Context: request.Context, JobType: workerv1.JobType_JOB_TYPE_FEEDBACK,
				Status: workerv1.JobState_JOB_STATE_COMMITTED, Stage: "committed",
				CreatedAt: now, UpdatedAt: now, SchemaVersion: SchemaVersion,
			},
		}, nil
	}
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1","org_id":"","policy_id":"default"},"job_type":"feedback","idempotency_key":"key-1","payload":{"trace_id":"trace-1","type":"correction","content":"fix this","correction_content":"corrected text","correction_kind":"supersede","feedback_scope":"project:p1","target_refs":[{"ref":"doc.md#s~0","entry_id":"entry-1","entry_version":2,"scope":"project:p1","project_id":"p1"}]},"expected_entry_version":2}`
	recorder := fixture.request(http.MethodPost, "/v1/jobs", body)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if captured == nil || captured.Wait || captured.JobType != workerv1.JobType_JOB_TYPE_FEEDBACK {
		t.Fatalf("captured request = %+v", captured)
	}
	feedback := captured.Payload.GetFeedback()
	if feedback == nil || feedback.TraceId != "trace-1" || feedback.Type != "correction" || len(feedback.TargetRefs) != 1 {
		t.Fatalf("feedback payload = %+v", feedback)
	}
	if captured.ExpectedEntryVersion == nil || *captured.ExpectedEntryVersion != 2 {
		t.Fatalf("expected_entry_version = %v", captured.ExpectedEntryVersion)
	}
}

func TestParseTokensJSON(t *testing.T) {
	tokens, err := ParseTokensJSON([]byte(`[{"token":"secret","claims":{"subject":"user-1","tenant_id":"tenant-a","projects":["p1"],"scopes":["knowledge:read"]}}]`))
	if err != nil {
		t.Fatal(err)
	}
	claims, err := identity.NewStaticAuthenticator(tokens).Authenticate(context.Background(), "secret")
	if err != nil {
		t.Fatal(err)
	}
	if claims.Subject != "user-1" || claims.TenantID != "tenant-a" || len(claims.Projects) != 1 {
		t.Fatalf("claims = %+v", claims)
	}
}

var _ embed.Embedder = (*fakeEmbedder)(nil)
