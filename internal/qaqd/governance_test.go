package qaqd

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/policy"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestCreateRegressionJobConvertsMetricsAndPrecondition(t *testing.T) {
	fixture := newTestFixture(t)
	profile := policy.DefaultProfile()
	profile.FeedbackShadowEnabled = true
	fixture.server.policy = &fakePolicyLoader{profile: profile}
	var captured *workerv1.SubmitJobRequest
	fixture.worker.submit = func(_ context.Context, request *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error) {
		captured = request
		now := timestamppb.Now()
		return &workerv1.SubmitJobResponse{JobId: "job-regression", Job: &workerv1.JobStatus{
			JobId: "job-regression", Context: request.Context, JobType: request.JobType,
			Status: workerv1.JobState_JOB_STATE_COMMITTED, Stage: "committed", CreatedAt: now, UpdatedAt: now,
			SchemaVersion: SchemaVersion,
		}}, nil
	}
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"job_type":"regression","idempotency_key":"reg-1","payload":{"scope":"project:p1","state_version":0,"baseline":` + testMetricsJSON(1) + `,"candidate":` + testMetricsJSON(1) + `,"core_diff_count":0}}`
	recorder := fixture.request(http.MethodPost, "/v1/jobs", body)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if captured == nil || captured.JobType != workerv1.JobType_JOB_TYPE_REGRESSION || captured.ExpectedStateVersion == nil || *captured.ExpectedStateVersion != 0 {
		t.Fatalf("captured request = %+v", captured)
	}
	regression := captured.Payload.GetRegression()
	if regression == nil || regression.Baseline.GetSchemaVersion() != "qaq-gate-metrics-v3" || regression.Candidate.GetQuestions() != 1 {
		t.Fatalf("regression payload = %+v", regression)
	}
}

func TestGlobalRegressionScopeAndContextMismatch(t *testing.T) {
	fixture := newTestFixture(t)
	profile := policy.DefaultProfile()
	profile.FeedbackShadowEnabled = true
	fixture.server.policy = &fakePolicyLoader{profile: profile}
	fixture.worker.submit = func(_ context.Context, request *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error) {
		now := timestamppb.Now()
		return &workerv1.SubmitJobResponse{JobId: "job-global", Job: &workerv1.JobStatus{
			JobId: "job-global", Context: request.Context, JobType: request.JobType,
			Status: workerv1.JobState_JOB_STATE_COMMITTED, Stage: "committed", CreatedAt: now, UpdatedAt: now,
			SchemaVersion: SchemaVersion,
		}}, nil
	}
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a"},"job_type":"regression","idempotency_key":"global-reg","payload":{"scope":"global","state_version":0,"baseline":` + testMetricsJSON(1) + `,"candidate":` + testMetricsJSON(1) + `,"core_diff_count":0}}`
	recorder := fixture.request(http.MethodPost, "/v1/jobs", body)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("global status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	body = `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"job_type":"regression","idempotency_key":"global-reg-conflict","payload":{"scope":"global","state_version":0,"baseline":` + testMetricsJSON(1) + `,"candidate":` + testMetricsJSON(1) + `,"core_diff_count":0}}`
	recorder = fixture.request(http.MethodPost, "/v1/jobs", body)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("mismatch status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestCreateEntryUpsertJobAndTenantIsolation(t *testing.T) {
	fixture := newTestFixture(t)
	var captured *workerv1.SubmitJobRequest
	fixture.worker.submit = func(_ context.Context, request *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error) {
		captured = request
		now := timestamppb.Now()
		return &workerv1.SubmitJobResponse{JobId: "job-entry", Job: &workerv1.JobStatus{
			JobId: "job-entry", Context: request.Context, JobType: request.JobType,
			Status: workerv1.JobState_JOB_STATE_COMMITTED, Stage: "committed", CreatedAt: now, UpdatedAt: now,
			SchemaVersion: SchemaVersion,
		}}, nil
	}
	entry := `{"path":"docs/entry.md","section":"Section","block_idx":0,"text":"Entry text","scope":"project:p1","project_id":"p1","status":"active","source_type":"formal","version":1,"alias_of":"e_target","conflict_with":["e_conflict"]}`
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"job_type":"entry_upsert","idempotency_key":"entry-1","payload":{"entry":` + entry + `}}`
	recorder := fixture.request(http.MethodPost, "/v1/jobs", body)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if captured == nil {
		t.Fatalf("captured request = %+v", captured)
	}
	protoEntry := captured.Payload.GetEntryUpsert().GetEntry()
	if protoEntry.GetText() != "Entry text" || protoEntry.GetAliasOf() != "e_target" || len(protoEntry.GetConflictWith()) != 1 || protoEntry.GetConflictWith()[0] != "e_conflict" {
		t.Fatalf("captured request = %+v", captured)
	}
	captured = nil
	body = `{"schema_version":"1","context":{"tenant_id":"tenant-b","project_id":"p1"},"job_type":"entry_upsert","idempotency_key":"entry-2","payload":{"entry":` + entry + `}}`
	recorder = fixture.request(http.MethodPost, "/v1/jobs", body)
	if recorder.Code != http.StatusForbidden || captured != nil {
		t.Fatalf("cross-tenant status=%d captured=%+v", recorder.Code, captured)
	}
	customID := `{"id":"custom-entry-1","path":"docs/entry.md","section":"Section","block_idx":0,"text":"Entry text","scope":"project:p1","project_id":"p1","status":"active","source_type":"formal","version":1}`
	body = `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"job_type":"entry_upsert","idempotency_key":"entry-custom","payload":{"entry":` + customID + `}}`
	recorder = fixture.request(http.MethodPost, "/v1/jobs", body)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("custom id status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestLegacyFeedbackAdapterReturnsGovernanceResult(t *testing.T) {
	fixture := newTestFixture(t)
	result, err := structpb.NewStruct(map[string]any{
		"event_id": "fb-job-1", "seq": float64(4), "state_version": float64(1),
		"applied": true, "applied_to_runtime": false, "reason_codes": []any{},
		"cache_epoch": float64(0), "invalidation_required": false, "shadow_validated": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := anypb.New(result)
	if err != nil {
		t.Fatal(err)
	}
	fixture.worker.submit = func(_ context.Context, request *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error) {
		now := timestamppb.Now()
		return &workerv1.SubmitJobResponse{JobId: "job-1", Job: &workerv1.JobStatus{
			JobId: "job-1", Context: request.Context, JobType: request.JobType,
			Status: workerv1.JobState_JOB_STATE_SUCCEEDED, Stage: "succeeded", CreatedAt: now, UpdatedAt: now,
			Outcome: &workerv1.JobStatus_Result{Result: wrapped}, SchemaVersion: SchemaVersion,
		}}, nil
	}
	body := `{"schema_version":"1","trace_id":"trace-1","type":"gap","content":"Missing knowledge","feedback_scope":"project:p1","idempotency_key":"legacy-feedback-1"}`
	recorder := fixture.request(http.MethodPost, "/v1/feedback", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), `"state_version":1`) || !strings.Contains(recorder.Body.String(), `"event_id":"fb-job-1"`) {
		t.Fatalf("response = %s", recorder.Body.String())
	}
}

func TestLegacyEntriesGetAndSearch(t *testing.T) {
	fixture := newTestFixture(t)
	db, err := store.OpenRW(filepath.Join(t.TempDir(), "qaq.db"), 5000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixture.server.facts = db
	if _, err := db.RW().Exec(`INSERT INTO entries(
		id, tenant_id, content_hash, path, section, block_idx, text, scope, project_id,
		status, source_type, source_ref, version, created_seq, updated_seq)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"entry-1", "tenant-a", strings.Repeat("a", 64), "docs/entry.md", "Section", 0,
		"Legacy entry text", "project:p1", "p1", "active", "formal", "docs/entry.md#Section~0", 1, 1, 1); err != nil {
		t.Fatal(err)
	}
	recorder := fixture.request(http.MethodPost, "/v1/entries", `{"schema_version":"1","op":"get","id":"entry-1","project_id":"p1"}`)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"id":"entry-1"`) {
		t.Fatalf("get status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	fixture.index.search = func(_ context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		return &indexv1.SearchResponse{Context: request.Context, Representatives: []*indexv1.Representative{{
			EntryId: "entry-1", ChunkId: "chunk-1", EvidenceId: "evidence-1", Text: "Legacy entry text",
			TenantId: "tenant-a", Scope: "project:p1", ProjectId: "p1", Status: "active",
			SourceType: "formal", Version: 1, SourceRef: "docs/entry.md#Section~0", Qualified: true,
		}}}, nil
	}
	recorder = fixture.request(http.MethodPost, "/v1/entries", `{"schema_version":"1","op":"search","query":"Legacy","project_id":"p1"}`)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"entries"`) {
		t.Fatalf("search status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func testMetricsJSON(gt int) string {
	return `{"schema_version":"qaq-gate-metrics-v3","questions":1,"gt":{"num":` + jsonNumber(gt) + `,"den":1},"current_recall":{"num":0,"den":0},"machine_ok":{"num":0,"den":0},"a0":{"num":0,"den":0},"a3":{"num":0,"den":0},"a4":{"num":0,"den":0},"cross_talk":{"num":0,"den":0},"out_domain":{"num":0,"den":0},"noise":{"num":0,"den":0},"in_place_unused":{"num":0,"den":0}}`
}
