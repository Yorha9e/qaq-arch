package worker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestLegacyFeedbackWithoutScopeIsAuditOnly(t *testing.T) {
	service, db := newTestService(t, nil)
	legacyContext := testRequestContext()
	legacyContext.ProjectId = ""
	legacyContext.OrgId = ""
	submitted, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
		Context: legacyContext, JobType: workerv1.JobType_JOB_TYPE_FEEDBACK, IdempotencyKey: "legacy-feedback-audit-only",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "feedback-v1",
			TypedPayload: &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{
				Type: "up", Content: "Legacy feedback", TraceId: "trace-legacy",
			}},
		},
		SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	job := processSubmittedTestJob(t, service, submitted.GetJobId())
	if job.Status != jobs.JobStateSucceeded {
		t.Fatalf("legacy feedback job = %+v", job)
	}
	var result map[string]any
	if err := json.Unmarshal(job.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result["applied"] != false || len(result["reason_codes"].([]any)) != 1 || result["reason_codes"].([]any)[0] != "LEGACY_NO_SCOPE" {
		t.Fatalf("legacy result = %+v", result)
	}
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM feedback_states WHERE tenant_id=?`, "tenant-1"); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("legacy feedback created scoped state rows: %d", count)
	}
}

func TestFeedbackStaleBindingAfterEntryEdit(t *testing.T) {
	service, db := newTestService(t, nil)
	oldHash := strings.Repeat("a", 64)
	if _, err := db.RW().Exec(`INSERT INTO entries(
		id, tenant_id, content_hash, path, section, block_idx, text, scope, project_id,
		status, source_type, source_ref, version, created_seq, updated_seq)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"entry-old", "tenant-1", oldHash, "docs/stale.md", "Section", 0, "Old text",
		"project:p1", "p1", "active", "formal", "docs/stale.md#Section~0", 1, 1, 1); err != nil {
		t.Fatal(err)
	}
	feedbackPayload := &workerv1.JobPayload{
		SchemaVersion: "feedback-v1",
		TypedPayload: &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{
			Type: "up", Content: "Useful", TraceId: "trace-stale", FeedbackScope: "project:p1",
			TargetRefs: []*workerv1.FeedbackTargetRef{{
				Ref: "docs/stale.md#Section~0", EntryId: "entry-old", ContentHash: oldHash,
				EntryVersion: 1, Scope: "project:p1", ProjectId: "p1",
			}},
		}},
	}
	first := processSubmittedTestJob(t, service, submitTestJob(t, service, workerv1.JobType_JOB_TYPE_FEEDBACK, feedbackPayload, "stale-feedback-1").GetJobId())
	if first.Status != jobs.JobStateSucceeded || first.StateVersion != 1 {
		t.Fatalf("first feedback = %+v", first)
	}
	newHash := strings.Repeat("b", 64)
	if _, err := db.RW().Exec(`UPDATE entries SET status='historical', updated_seq=2 WHERE id='entry-old'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RW().Exec(`INSERT INTO entries(
		id, tenant_id, content_hash, path, section, block_idx, text, scope, project_id,
		status, source_type, source_ref, version, created_seq, updated_seq)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"entry-new", "tenant-1", newHash, "docs/stale.md", "Section", 0, "New text",
		"project:p1", "p1", "active", "formal", "docs/stale.md#Section~0", 2, 2, 2); err != nil {
		t.Fatal(err)
	}
	second := processSubmittedTestJob(t, service, submitTestJob(t, service, workerv1.JobType_JOB_TYPE_FEEDBACK, feedbackPayload, "stale-feedback-2").GetJobId())
	if second.Status != jobs.JobStateSucceeded || second.StateVersion != 0 {
		t.Fatalf("stale feedback = %+v", second)
	}
	state, err := store.LoadFeedbackState(context.Background(), db, "tenant-1", "project:p1")
	if err != nil {
		t.Fatal(err)
	}
	if !state.StaleBinding || state.StateVersion != 0 {
		t.Fatalf("stale state = %+v", state)
	}
}

func TestRegressionUsesTypedPayloadScope(t *testing.T) {
	for _, scope := range []string{"global", "org:o1"} {
		t.Run(scope, func(t *testing.T) {
			service, db := newTestService(t, nil)
			requestContext := testRequestContext()
			requestContext.ProjectId = ""
			requestContext.OrgId = ""
			if scope == "org:o1" {
				requestContext.OrgId = "o1"
			}
			expected := int64(0)
			submitted, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
				Context: requestContext, JobType: workerv1.JobType_JOB_TYPE_REGRESSION, IdempotencyKey: "scope-" + scope,
				ExpectedStateVersion: &expected,
				Payload: &workerv1.JobPayload{
					SchemaVersion: "regression-v1",
					TypedPayload: &workerv1.JobPayload_Regression{Regression: &workerv1.RegressionPayload{
						Scope: scope, StateVersion: 0,
						Baseline: testGateMetrics("qaq-gate-metrics-v3", 1), Candidate: testGateMetrics("qaq-gate-metrics-v3", 1),
					}},
				},
				SchemaVersion: serviceSchemaVersion,
			})
			if err != nil {
				t.Fatal(err)
			}
			job := processSubmittedTestJob(t, service, submitted.GetJobId())
			if job.Status != jobs.JobStateSucceeded {
				t.Fatalf("scope %s job = %+v", scope, job)
			}
			if _, err := store.LoadFeedbackState(context.Background(), db, "tenant-1", scope); err != nil {
				t.Fatalf("scope %s state: %v", scope, err)
			}
		})
	}
}

func TestRegressionPassFailAndRollback(t *testing.T) {
	service, db := newTestService(t, nil)
	pass := submitGovernanceJob(t, service, workerv1.JobType_JOB_TYPE_REGRESSION, &workerv1.JobPayload{
		SchemaVersion: "regression-v1",
		TypedPayload: &workerv1.JobPayload_Regression{Regression: &workerv1.RegressionPayload{
			Scope: "project:p1", StateVersion: 0,
			Baseline: testGateMetrics("qaq-gate-metrics-v3", 1), Candidate: testGateMetrics("qaq-gate-metrics-v3", 1),
		}},
	}, "regression-pass", 0)
	passed := processSubmittedTestJob(t, service, pass.GetJobId())
	if passed.Status != jobs.JobStateSucceeded || passed.StateVersion != 1 {
		t.Fatalf("regression pass job = %+v", passed)
	}
	var passResult map[string]any
	if err := json.Unmarshal(passed.Result, &passResult); err != nil {
		t.Fatal(err)
	}
	if passResult["verdict"] != "pass" || passResult["shadow_validated"] != true {
		t.Fatalf("regression pass result = %+v", passResult)
	}

	fail := submitGovernanceJob(t, service, workerv1.JobType_JOB_TYPE_REGRESSION, &workerv1.JobPayload{
		SchemaVersion: "regression-v1",
		TypedPayload: &workerv1.JobPayload_Regression{Regression: &workerv1.RegressionPayload{
			Scope: "project:p1", StateVersion: 1,
			Baseline: testGateMetrics("qaq-gate-metrics-v3", 1), Candidate: testGateMetrics("qaq-gate-metrics-v3", 0),
		}},
	}, "regression-fail", 1)
	failedGate := processSubmittedTestJob(t, service, fail.GetJobId())
	if failedGate.Status != jobs.JobStateSucceeded || failedGate.StateVersion != 1 {
		t.Fatalf("regression fail job = %+v", failedGate)
	}
	var failResult map[string]any
	if err := json.Unmarshal(failedGate.Result, &failResult); err != nil {
		t.Fatal(err)
	}
	if failResult["verdict"] != "fail" {
		t.Fatalf("regression fail result = %+v", failResult)
	}

	rollback := submitGovernanceJob(t, service, workerv1.JobType_JOB_TYPE_ROLLBACK, &workerv1.JobPayload{
		SchemaVersion: "rollback-v1",
		TypedPayload: &workerv1.JobPayload_Rollback{Rollback: &workerv1.RollbackPayload{
			Scope: "project:p1", ToVersion: 0, Reason: "restore baseline",
		}},
	}, "rollback-0", 1)
	rolledBack := processSubmittedTestJob(t, service, rollback.GetJobId())
	if rolledBack.Status != jobs.JobStateSucceeded || rolledBack.StateVersion != 0 {
		t.Fatalf("rollback job = %+v", rolledBack)
	}
	state, err := store.LoadFeedbackState(context.Background(), db, "tenant-1", "project:p1")
	if err != nil {
		t.Fatal(err)
	}
	if state.StateVersion != 0 || state.MaxVersion != 1 || !strings.Contains(string(state.StateJSON), `"refs":{}`) {
		t.Fatalf("rollback state = %+v json=%s", state, state.StateJSON)
	}
}

func TestGovernanceRetryDoesNotAppendDuplicateEvent(t *testing.T) {
	service, db := newTestService(t, nil)
	submitGovernanceJob(t, service, workerv1.JobType_JOB_TYPE_FEEDBACK, &workerv1.JobPayload{
		SchemaVersion: "feedback-v1",
		TypedPayload: &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{
			Type: "gap", Content: "Missing knowledge", FeedbackScope: "project:p1",
		}},
	}, "governance-idempotent", 0)
	claimed, ok, err := service.jobStore.ClaimJob(context.Background(), "worker-1", time.Now())
	if err != nil || !ok {
		t.Fatalf("ClaimJob ok=%v err=%v", ok, err)
	}
	stored, err := service.jobStore.GetJob(context.Background(), claimed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.commitGovernanceEvent(context.Background(), stored, "feedback"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.commitGovernanceEvent(context.Background(), stored, "feedback"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM events WHERE tenant_id=?`, "tenant-1"); err != nil {
		t.Fatal(err)
	}
	if count != 2 { // job.submitted + one feedback effect; replay must not append.
		t.Fatalf("event count = %d, want 2", count)
	}
}

func testGateMetrics(schema string, gt int) *workerv1.FeedbackMetrics {
	metric := func(num int32) *workerv1.FeedbackMetric {
		return &workerv1.FeedbackMetric{Num: num, Den: 1}
	}
	return &workerv1.FeedbackMetrics{
		SchemaVersion: schema, Questions: 1,
		Gt: metric(int32(gt)), CurrentRecall: metric(0), MachineOk: metric(0),
		A0: metric(0), A3: metric(0), A4: metric(0), CrossTalk: metric(0),
		OutDomain: metric(0), Noise: metric(0), InPlaceUnused: metric(0),
	}
}

func submitGovernanceJob(t *testing.T, service *Service, jobType workerv1.JobType, payload *workerv1.JobPayload, key string, expectedState int64) *workerv1.SubmitJobResponse {
	t.Helper()
	response, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
		Context: testRequestContext(), JobType: jobType, IdempotencyKey: key, Payload: payload,
		ExpectedStateVersion: &expectedState, SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	return response
}
