package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/ingest"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestSubmitJobIdempotentReplay(t *testing.T) {
	service, db := newTestService(t, nil)
	request := &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_INGEST,
		IdempotencyKey: "ingest-key-1",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "ingest-v1",
			TypedPayload: &workerv1.JobPayload_Ingest{Ingest: &workerv1.IngestPayload{
				Path:      "docs/rule.md",
				Format:    "md",
				Content:   "# Rule\n\nKeep facts immutable.",
				Scope:     "project:p1",
				ProjectId: "p1",
			}},
		},
		SchemaVersion: serviceSchemaVersion,
	}

	first, err := service.SubmitJob(context.Background(), request)
	if err != nil {
		t.Fatalf("first SubmitJob: %v", err)
	}
	second, err := service.SubmitJob(context.Background(), request)
	if err != nil {
		t.Fatalf("replay SubmitJob: %v", err)
	}
	if first.GetJobId() == "" || second.GetJobId() != first.GetJobId() {
		t.Fatalf("job ids = %q, %q", first.GetJobId(), second.GetJobId())
	}
	if first.GetIdempotentReplay() || !second.GetIdempotentReplay() {
		t.Fatalf("replay flags = %v, %v", first.GetIdempotentReplay(), second.GetIdempotentReplay())
	}

	var raw []byte
	if err := db.RO().QueryRow(`SELECT payload FROM jobs WHERE id=?`, first.GetJobId()).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(raw) {
		t.Fatalf("stored payload is not JSON: %q", raw)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["schema_version"] != "ingest-v1" {
		t.Fatalf("schema_version = %#v", decoded["schema_version"])
	}
	if _, ok := decoded["ingest"].(map[string]any); !ok {
		t.Fatalf("typed ingest payload missing: %s", raw)
	}

	found, err := service.FindJobByIdempotencyKey(context.Background(), &workerv1.FindJobByIdempotencyKeyRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_INGEST,
		IdempotencyKey: "ingest-key-1",
		SchemaVersion:  serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("FindJobByIdempotencyKey: %v", err)
	}
	if found.GetJob().GetJobId() != first.GetJobId() {
		t.Fatalf("found job = %q, want %q", found.GetJob().GetJobId(), first.GetJobId())
	}

	conflict := protoCloneSubmitRequest(request)
	conflict.Payload.GetIngest().Content = "different content"
	if _, err := service.SubmitJob(context.Background(), conflict); err == nil {
		t.Fatal("same idempotency key with different payload succeeded")
	} else {
		var envelope *apierr.Error
		if !errors.As(err, &envelope) || envelope.Code != apierr.CodeIdempotencyConflict {
			t.Fatalf("conflict error = %v", err)
		}
	}
}

func TestSubmitJobWaitTimeoutIncludesJobID(t *testing.T) {
	service, _ := newTestService(t, nil)
	service.pollInterval = time.Millisecond
	request := &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_FEEDBACK,
		IdempotencyKey: "feedback-wait-timeout",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "feedback-v1",
			TypedPayload:  &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{Type: "down"}},
		},
		Wait:          true,
		Deadline:      timestamppb.New(time.Now().Add(15 * time.Millisecond)),
		SchemaVersion: serviceSchemaVersion,
	}
	_, err := service.SubmitJob(context.Background(), request)
	if err == nil {
		t.Fatal("wait=true without a runner unexpectedly succeeded")
	}
	var envelope *apierr.Error
	if !errors.As(err, &envelope) {
		t.Fatalf("error = %T %v, want *apierr.Error", err, err)
	}
	if envelope.Code != apierr.CodeLegacySyncTimeout {
		t.Fatalf("error code = %q, want %q", envelope.Code, apierr.CodeLegacySyncTimeout)
	}
	jobID, ok := envelope.Details["job_id"].(string)
	if !ok || jobID == "" {
		t.Fatalf("details.job_id = %#v", envelope.Details["job_id"])
	}
	if _, err := service.jobStore.GetJob(context.Background(), jobID); err != nil {
		t.Fatalf("timed-out job was not persisted: %v", err)
	}
}

func TestIngestSucceedsOnlyAfterSnapshotActivation(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	released := false
	service, db := newTestService(t, func(ctx context.Context, request *indexv1.ActivateSnapshotRequest, opts ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		close(entered)
		<-release
		return activeActivationResponse(request.GetManifest()), nil
	})
	defer func() {
		if !released {
			close(release)
		}
	}()

	submitted := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_INGEST, &workerv1.JobPayload{
		SchemaVersion: "ingest-v1",
		TypedPayload: &workerv1.JobPayload_Ingest{Ingest: &workerv1.IngestPayload{
			Path:      "docs/activation.md",
			Format:    "md",
			Content:   "# Activation\n\nPublish before success.",
			Scope:     "project:p1",
			ProjectId: "p1",
		}},
	}, "ingest-activation")
	claimed, ok, err := service.jobStore.ClaimJob(context.Background(), "worker-test", time.Now())
	if err != nil || !ok {
		t.Fatalf("ClaimJob ok=%v err=%v", ok, err)
	}
	done := make(chan error, 1)
	go func() { done <- service.processJob(context.Background(), claimed) }()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		job, getErr := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
		if getErr != nil {
			t.Fatalf("index activation was not called; get job: %v", getErr)
		}
		t.Fatalf("index activation was not called; job status=%s stage=%s error=%s:%s", job.Status, job.Stage, job.LastErrorCode, job.LastErrorMessage)
	}
	during, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if during.Status != jobs.JobStateIndexing {
		t.Fatalf("status during activation = %q, want indexing", during.Status)
	}
	if during.IndexVersion == "" || during.FactSeq <= 0 {
		t.Fatalf("indexing result missing: fact_seq=%d index_version=%q", during.FactSeq, during.IndexVersion)
	}
	manifest, err := store.GetSnapshotManifest(context.Background(), db, during.TenantID, during.IndexVersion)
	if err != nil {
		t.Fatalf("manifest was not saved before activation: %v", err)
	}
	wantURI := filepath.ToSlash(filepath.Join(during.TenantID, during.IndexVersion+".json"))
	if manifest.ArtifactURI != wantURI {
		t.Fatalf("artifact URI = %q, want %q", manifest.ArtifactURI, wantURI)
	}
	artifact, err := service.readSnapshotArtifact(manifest)
	if err != nil {
		t.Fatalf("artifact was not written before activation: %v", err)
	}
	if !bytes.Contains(artifact, []byte("Publish before success.")) {
		t.Fatalf("artifact does not contain ingested content: %s", artifact)
	}

	close(release)
	released = true
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("processJob: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("job did not finish after activation")
	}
	succeeded, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if succeeded.Status != jobs.JobStateSucceeded {
		t.Fatalf("final status = %q, error=%s:%s", succeeded.Status, succeeded.LastErrorCode, succeeded.LastErrorMessage)
	}
	if succeeded.ResultRef == "" || succeeded.IndexVersion == "" {
		t.Fatalf("successful ingest missing result: %+v", succeeded)
	}
}

func TestIngestActivationFailureIsTerminalFailure(t *testing.T) {
	service, _ := newTestService(t, func(context.Context, *indexv1.ActivateSnapshotRequest, ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		return nil, errors.New("index unavailable")
	})
	service.maxAttempts = 1
	submitted := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_INGEST, testIngestPayload(), "ingest-activation-failure")
	claimed, ok, err := service.jobStore.ClaimJob(context.Background(), "worker-test", time.Now())
	if err != nil || !ok {
		t.Fatalf("ClaimJob ok=%v err=%v", ok, err)
	}
	if err := service.processJob(context.Background(), claimed); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	failed, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if failed.Status != jobs.JobStateFailed {
		t.Fatalf("status = %q, want failed", failed.Status)
	}
	if failed.LastErrorCode != string(apierr.CodeIndexUnavailable) {
		t.Fatalf("last error code = %q, want %q", failed.LastErrorCode, apierr.CodeIndexUnavailable)
	}
}

func TestLeaseHeartbeatPreventsDuplicateExecution(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	service, _ := newTestService(t, func(ctx context.Context, request *indexv1.ActivateSnapshotRequest, opts ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		close(entered)
		<-release
		return activeActivationResponse(request.GetManifest()), nil
	})
	service.leaseDuration = 300 * time.Millisecond
	submitted := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_INGEST, testIngestPayload(), "lease-heartbeat")
	claimed, ok, err := service.jobStore.ClaimJobWithLease(context.Background(), "worker-1", time.Now(), service.leaseDuration)
	if err != nil || !ok {
		t.Fatalf("ClaimJob ok=%v err=%v", ok, err)
	}
	done := make(chan error, 1)
	go func() { done <- service.processJob(context.Background(), claimed) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("activation was not reached")
	}
	time.Sleep(700 * time.Millisecond)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	job, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != jobs.JobStateSucceeded || job.Attempts != 1 {
		t.Fatalf("heartbeat job = %+v", job)
	}
}

func TestRenewErrorDoesNotSwallowTerminalFailure(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	service, _ := newTestService(t, func(ctx context.Context, request *indexv1.ActivateSnapshotRequest, opts ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		close(entered)
		<-release
		return nil, errors.New("activation failed")
	})
	service.leaseDuration = 2 * time.Second
	service.maxAttempts = 1
	service.jobStore = &renewErrorJobStore{JobStore: service.jobStore}
	submitted := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_INGEST, testIngestPayload(), "renew-error-terminal")
	claimed, ok, err := service.jobStore.ClaimJob(context.Background(), "worker-1", time.Now())
	if err != nil || !ok {
		t.Fatalf("ClaimJob ok=%v err=%v", ok, err)
	}
	done := make(chan error, 1)
	go func() { done <- service.processJob(context.Background(), claimed) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("activation was not reached")
	}
	time.Sleep(800 * time.Millisecond)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	job, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != jobs.JobStateFailed || job.Stage != "dead_letter" || job.LastErrorCode != string(apierr.CodeIndexUnavailable) {
		t.Fatalf("renew error job = %+v", job)
	}
}

type renewErrorJobStore struct {
	store.JobStore
}

func (s *renewErrorJobStore) RenewJobLease(context.Context, string, string, int, time.Time, time.Duration) (bool, error) {
	return false, errors.New("renew unavailable")
}

func TestRetryableFailureBacksOffThenDeadLetters(t *testing.T) {
	service, db := newTestService(t, func(context.Context, *indexv1.ActivateSnapshotRequest, ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		return nil, errors.New("index unavailable")
	})
	service.maxAttempts = 2
	service.retryBase = time.Millisecond
	service.retryMax = time.Millisecond
	submitted := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_INGEST, testIngestPayload(), "backoff-dead-letter")
	claimed, ok, err := service.jobStore.ClaimJob(context.Background(), "worker-1", time.Now())
	if err != nil || !ok {
		t.Fatalf("first ClaimJob ok=%v err=%v", ok, err)
	}
	if err := service.processJob(context.Background(), claimed); err != nil {
		t.Fatal(err)
	}
	deferred, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if deferred.Status != jobs.JobStateIndexing || deferred.Attempts != 1 || deferred.DeadLettered {
		t.Fatalf("deferred job = %+v", deferred)
	}
	var leaseUntil int64
	if err := db.RO().Get(&leaseUntil, `SELECT lease_until FROM jobs WHERE id=?`, submitted.GetJobId()); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err = service.jobStore.ClaimJob(context.Background(), "worker-2", time.Unix(0, leaseUntil))
	if err != nil || !ok {
		t.Fatalf("second ClaimJob ok=%v err=%v", ok, err)
	}
	if err := service.processJob(context.Background(), claimed); err != nil {
		t.Fatal(err)
	}
	dead, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if dead.Status != jobs.JobStateFailed || dead.Stage != "dead_letter" || !dead.DeadLettered || dead.Attempts != 2 {
		t.Fatalf("dead letter job = %+v", dead)
	}
}

func TestFeedbackAppendsTenantEventAndSucceeds(t *testing.T) {
	service, db := newTestService(t, nil)
	contentHash := strings.Repeat("a", 64)
	if _, err := db.RW().Exec(`INSERT INTO entries(
		id, tenant_id, content_hash, path, section, block_idx, text, scope, project_id,
		status, source_type, source_ref, version, created_seq, updated_seq)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"entry-feedback", "tenant-1", contentHash, "docs/feedback.md", "Section", 0,
		"Feedback target", "project:p1", "p1", "active", "formal", "docs/feedback.md#Section~0", 1, 1, 1); err != nil {
		t.Fatal(err)
	}
	submitted := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_FEEDBACK, &workerv1.JobPayload{
		SchemaVersion: "feedback-v1",
		TypedPayload: &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{
			Type:          "up",
			Content:       "The source paragraph is useful.",
			TraceId:       "trace-feedback-1",
			FeedbackScope: "project:p1",
			TargetRefs: []*workerv1.FeedbackTargetRef{{
				Ref: "docs/feedback.md#Section~0", EntryId: "entry-feedback",
				ContentHash: contentHash, EntryVersion: 1, Scope: "project:p1", ProjectId: "p1",
			}},
		}},
	}, "feedback-event-1")
	claimed, ok, err := service.jobStore.ClaimJob(context.Background(), "worker-test", time.Now())
	if err != nil || !ok {
		t.Fatalf("ClaimJob ok=%v err=%v", ok, err)
	}
	if err := service.processJob(context.Background(), claimed); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	job, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != jobs.JobStateSucceeded || job.FactSeq <= 0 {
		t.Fatalf("feedback job = %+v", job)
	}
	state, err := store.LoadFeedbackState(context.Background(), db, "tenant-1", "project:p1")
	if err != nil {
		t.Fatal(err)
	}
	if state.StateVersion != 1 || !strings.Contains(string(state.StateJSON), `"reputation":5`) {
		t.Fatalf("feedback state = %+v json=%s", state, state.StateJSON)
	}

	rows, err := db.RO().Query(`SELECT payload FROM events WHERE tenant_id=? ORDER BY seq`, job.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(payload, []byte(`"event":"feedback"`)) && bytes.Contains(payload, []byte(job.ID)) {
			found = true
			break
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("feedback tenant event was not appended")
	}
	if err := store.VerifyChain(context.Background(), db, job.TenantID); err != nil {
		t.Fatalf("VerifyChain: %v", err)
	}
}

func TestInvalidRegressionFailsWithoutSuccess(t *testing.T) {
	service, _ := newTestService(t, nil)
	submitted := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_REGRESSION, &workerv1.JobPayload{
		SchemaVersion: "regression-v1",
		TypedPayload:  &workerv1.JobPayload_Regression{Regression: &workerv1.RegressionPayload{Scope: "project:p1"}},
	}, "unsupported-regression")
	claimed, ok, err := service.jobStore.ClaimJob(context.Background(), "worker-test", time.Now())
	if err != nil || !ok {
		t.Fatalf("ClaimJob ok=%v err=%v", ok, err)
	}
	if err := service.processJob(context.Background(), claimed); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	job, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != jobs.JobStateFailed || job.LastErrorCode != string(apierr.CodeBadRequest) {
		t.Fatalf("unsupported job = %+v", job)
	}
	if !strings.Contains(job.LastErrorMessage, "schema_version") {
		t.Fatalf("invalid regression error = %q", job.LastErrorMessage)
	}
}

func TestRetryResumesIndexingWithoutDuplicatingFacts(t *testing.T) {
	activations := 0
	service, db := newTestService(t, nil)
	service.maxAttempts = 1
	service.indexClient = &fakeIndexClient{activate: func(ctx context.Context, request *indexv1.ActivateSnapshotRequest, opts ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		activations++
		if activations == 1 {
			return nil, errors.New("temporary index outage")
		}
		return activeActivationResponse(request.GetManifest()), nil
	}}
	submitted := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_INGEST, testIngestPayload(), "ingest-retry")
	claimed, ok, err := service.jobStore.ClaimJob(context.Background(), "worker-test", time.Now())
	if err != nil || !ok {
		t.Fatalf("ClaimJob ok=%v err=%v", ok, err)
	}
	if err := service.processJob(context.Background(), claimed); err != nil {
		t.Fatalf("first processJob: %v", err)
	}
	failed, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if failed.Status != jobs.JobStateFailed || failed.FactSeq <= 0 {
		t.Fatalf("first attempt = %+v", failed)
	}

	adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
	retried, err := service.RetryJob(adminCtx, &workerv1.RetryJobRequest{
		Context:       testRequestContext(),
		JobId:         submitted.GetJobId(),
		Reason:        "index recovered",
		SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("RetryJob: %v", err)
	}
	if retried.GetJob().GetStatus() != workerv1.JobState_JOB_STATE_INDEXING {
		t.Fatalf("retry status = %v, want indexing", retried.GetJob().GetStatus())
	}
	claimed, ok, err = service.jobStore.ClaimJob(context.Background(), "worker-test", time.Now())
	if err != nil || !ok {
		t.Fatalf("second ClaimJob ok=%v err=%v", ok, err)
	}
	if err := service.processJob(context.Background(), claimed); err != nil {
		t.Fatalf("second processJob: %v", err)
	}
	succeeded, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if succeeded.Status != jobs.JobStateSucceeded {
		t.Fatalf("retry final status = %q error=%s:%s", succeeded.Status, succeeded.LastErrorCode, succeeded.LastErrorMessage)
	}
	var entries int
	if err := db.RO().Get(&entries, `SELECT COUNT(*) FROM entries WHERE tenant_id=?`, succeeded.TenantID); err != nil {
		t.Fatal(err)
	}
	if entries != 1 {
		t.Fatalf("entries after retry = %d, want 1", entries)
	}
	if activations != 2 {
		t.Fatalf("activations = %d, want 2", activations)
	}
}

func TestWorkerLoopClaimsAndCompletesFeedback(t *testing.T) {
	service, _ := newTestService(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx, "loop-test", 1) }()
	defer cancel()

	submitted := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_FEEDBACK, &workerv1.JobPayload{
		SchemaVersion: "feedback-v1",
		TypedPayload:  &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{Type: "gap", Content: "Missing knowledge"}},
	}, "feedback-loop")
	deadline := time.Now().Add(3 * time.Second)
	for {
		job, err := service.jobStore.GetJob(context.Background(), submitted.GetJobId())
		if err != nil {
			t.Fatal(err)
		}
		if jobs.IsTerminal(job.Status) {
			if job.Status != jobs.JobStateSucceeded {
				t.Fatalf("loop terminal status = %q error=%s:%s", job.Status, job.LastErrorCode, job.LastErrorMessage)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker loop did not complete feedback job")
		}
		time.Sleep(5 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker loop did not stop")
	}
}

func TestSubmitJobReplayPrecedesPreconditions(t *testing.T) {
	service, db := newTestService(t, nil)
	expectedSeq := int64(1)
	payload := &workerv1.JobPayload{
		SchemaVersion: "feedback-v1",
		TypedPayload:  &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{Type: "up"}},
	}
	request := &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_FEEDBACK,
		IdempotencyKey: "replay-before-precondition",
		Payload:        payload,
		ExpectedSeq:    &expectedSeq,
		SchemaVersion:  serviceSchemaVersion,
	}
	first, err := service.SubmitJob(context.Background(), request)
	if err != nil {
		t.Fatalf("first SubmitJob: %v", err)
	}
	if first.GetIdempotentReplay() {
		t.Fatal("first SubmitJob unexpectedly replayed")
	}

	submitTestJob(t, service, workerv1.JobType_JOB_TYPE_FEEDBACK, payload, "advance-fact-seq")
	var currentSeq int64
	if err := db.RO().Get(&currentSeq, `SELECT COALESCE(MAX(seq), 0) FROM events WHERE tenant_id=?`, "tenant-1"); err != nil {
		t.Fatal(err)
	}
	if currentSeq <= expectedSeq {
		t.Fatalf("current seq = %d, want greater than replayed precondition %d", currentSeq, expectedSeq)
	}

	replayed, err := service.SubmitJob(context.Background(), request)
	if err != nil {
		t.Fatalf("replay SubmitJob checked stale precondition: %v", err)
	}
	if !replayed.GetIdempotentReplay() || replayed.GetJobId() != first.GetJobId() {
		t.Fatalf("replay = %+v, want original job %q", replayed, first.GetJobId())
	}
	stored, err := service.jobStore.GetJob(context.Background(), first.GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if stored.ExpectedSeq == nil || *stored.ExpectedSeq != expectedSeq {
		t.Fatalf("stored expected_seq = %v, want %d", stored.ExpectedSeq, expectedSeq)
	}
	var jobCount int
	if err := db.RO().Get(&jobCount, `SELECT COUNT(*) FROM jobs`); err != nil {
		t.Fatal(err)
	}
	if jobCount != 2 {
		t.Fatalf("job count = %d, want 2", jobCount)
	}
}

func TestExpectedSeqMismatchFailsTerminally(t *testing.T) {
	service, _ := newTestService(t, nil)
	expectedSeq := int64(0)
	submitted, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_FEEDBACK,
		IdempotencyKey: "expected-seq-mismatch",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "feedback-v1",
			TypedPayload:  &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{Type: "up"}},
		},
		ExpectedSeq:   &expectedSeq,
		SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	job := processSubmittedTestJob(t, service, submitted.GetJobId())
	assertVersionConflictFailure(t, job, "expected_seq")
	if job.FactSeq != 0 {
		t.Fatalf("fact_seq = %d, want 0 after precondition failure", job.FactSeq)
	}
}

func TestExpectedEntryVersionMismatchFailsTerminally(t *testing.T) {
	service, db := newTestService(t, nil)
	if _, err := db.RW().Exec(`INSERT INTO entries(
		id, tenant_id, content_hash, path, text, scope, status, source_type, source_ref, version
	) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"entry-1", "tenant-1", strings.Repeat("a", 64), "docs/rule.md", "Current fact",
		"project:p1", "active", "formal", "docs/rule.md#Rule~0", 2); err != nil {
		t.Fatalf("insert entry: %v", err)
	}
	expectedEntryVersion := int64(1)
	submitted, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_FEEDBACK,
		IdempotencyKey: "expected-entry-version-mismatch",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "feedback-v1",
			TypedPayload: &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{
				Type: "correction",
				TargetRefs: []*workerv1.FeedbackTargetRef{{
					Ref:          "docs/rule.md#Rule~0",
					EntryId:      "entry-1",
					EntryVersion: 2,
					Scope:        "project:p1",
					ProjectId:    "p1",
				}},
			}},
		},
		ExpectedEntryVersion: &expectedEntryVersion,
		SchemaVersion:        serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	job := processSubmittedTestJob(t, service, submitted.GetJobId())
	assertVersionConflictFailure(t, job, "expected_entry_version")
	if job.FactSeq != 0 {
		t.Fatalf("fact_seq = %d, want 0 after precondition failure", job.FactSeq)
	}
}

func TestDuplicateMarkdownIngestSucceedsIdempotently(t *testing.T) {
	service, db := newTestService(t, nil)
	payload := testIngestPayload()
	first := processSubmittedTestJob(t, service, submitTestJob(t, service, workerv1.JobType_JOB_TYPE_INGEST, payload, "duplicate-markdown-1").GetJobId())
	if first.Status != jobs.JobStateSucceeded {
		t.Fatalf("first ingest status = %q error=%s:%s", first.Status, first.LastErrorCode, first.LastErrorMessage)
	}
	var firstResult struct {
		Idempotent bool `json:"idempotent"`
	}
	if err := json.Unmarshal(first.Result, &firstResult); err != nil {
		t.Fatalf("decode first ingest result: %v", err)
	}
	if firstResult.Idempotent {
		t.Fatal("first ingest unexpectedly reported idempotent=true")
	}

	second := processSubmittedTestJob(t, service, submitTestJob(t, service, workerv1.JobType_JOB_TYPE_INGEST, payload, "duplicate-markdown-2").GetJobId())
	if second.Status != jobs.JobStateSucceeded {
		t.Fatalf("duplicate ingest status = %q error=%s:%s", second.Status, second.LastErrorCode, second.LastErrorMessage)
	}
	var secondResult struct {
		Idempotent bool `json:"idempotent"`
	}
	if err := json.Unmarshal(second.Result, &secondResult); err != nil {
		t.Fatalf("decode duplicate ingest result: %v", err)
	}
	if !secondResult.Idempotent {
		t.Fatalf("duplicate ingest result = %s, want idempotent=true", second.Result)
	}
	var entryCount, contentHashCount int
	if err := db.RO().Get(&entryCount, `SELECT COUNT(*) FROM entries WHERE tenant_id=?`, "tenant-1"); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&contentHashCount, `SELECT COUNT(DISTINCT content_hash) FROM entries WHERE tenant_id=?`, "tenant-1"); err != nil {
		t.Fatal(err)
	}
	if entryCount != 1 || contentHashCount != 1 {
		t.Fatalf("duplicate ingest entries=%d distinct content hashes=%d, want 1 and 1", entryCount, contentHashCount)
	}
}

func processSubmittedTestJob(t *testing.T, service *Service, jobID string) jobs.Job {
	t.Helper()
	claimed, ok, err := service.jobStore.ClaimJob(context.Background(), "worker-test", time.Now())
	if err != nil || !ok {
		t.Fatalf("ClaimJob ok=%v err=%v", ok, err)
	}
	if claimed.ID != jobID {
		t.Fatalf("claimed job = %q, want %q", claimed.ID, jobID)
	}
	if err := service.processJob(context.Background(), claimed); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	job, err := service.jobStore.GetJob(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func assertVersionConflictFailure(t *testing.T, job jobs.Job, field string) {
	t.Helper()
	if job.Status != jobs.JobStateFailed {
		t.Fatalf("status = %q, want failed", job.Status)
	}
	if job.LastErrorCode != string(apierr.CodeVersionConflict) {
		t.Fatalf("last error code = %q, want %q", job.LastErrorCode, apierr.CodeVersionConflict)
	}
	if !strings.Contains(job.LastErrorMessage, field) {
		t.Fatalf("last error message = %q, want mention of %s", job.LastErrorMessage, field)
	}
	if job.FinishedAt == nil {
		t.Fatal("failed job has no finished_at")
	}
	if status := apierr.Status(apierr.Code(job.LastErrorCode)); status != http.StatusConflict {
		t.Fatalf("HTTP status = %d, want 409", status)
	}
}

type fakeIndexClient struct {
	indexv1.IndexServiceClient
	activate    func(context.Context, *indexv1.ActivateSnapshotRequest, ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error)
	getSnapshot func(context.Context, *indexv1.GetSnapshotRequest, ...grpc.CallOption) (*indexv1.GetSnapshotResponse, error)
}

func (f *fakeIndexClient) GetSnapshot(ctx context.Context, request *indexv1.GetSnapshotRequest, opts ...grpc.CallOption) (*indexv1.GetSnapshotResponse, error) {
	if f.getSnapshot == nil {
		return nil, errors.New("snapshot not found")
	}
	return f.getSnapshot(ctx, request, opts...)
}

func (f *fakeIndexClient) ActivateSnapshot(ctx context.Context, request *indexv1.ActivateSnapshotRequest, opts ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
	if f.activate == nil {
		return activeActivationResponse(request.GetManifest()), nil
	}
	return f.activate(ctx, request, opts...)
}

func activeActivationResponse(manifest *indexv1.SnapshotManifest) *indexv1.ActivateSnapshotResponse {
	return &indexv1.ActivateSnapshotResponse{
		Status: &indexv1.SnapshotStatus{
			Manifest: manifest,
			State:    indexv1.SnapshotState_SNAPSHOT_STATE_ACTIVE,
			IsActive: true,
		},
		SchemaVersion: serviceSchemaVersion,
	}
}

func newTestService(t *testing.T, activate func(context.Context, *indexv1.ActivateSnapshotRequest, ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error)) (*Service, *store.DB) {
	t.Helper()
	db, err := store.OpenRW(filepath.Join(t.TempDir(), "qaq.db"), 5000)
	if err != nil {
		t.Fatalf("OpenRW: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	embedder := embed.NewDeterministic("deterministic-dev", 4)
	service, err := NewService(
		db,
		nil,
		ingest.NewService(db, embedder, ""),
		&fakeIndexClient{activate: activate},
		filepath.Join(t.TempDir(), "snapshots"),
		embedder.Model(),
		embedder.Dimension(),
	)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	service.pollInterval = time.Millisecond
	return service, db
}

func testRequestContext() *commonv1.RequestContext {
	return &commonv1.RequestContext{
		TenantId:               "tenant-1",
		ActorOrServiceIdentity: "actor-1",
		RequestId:              "request-1",
		TraceId:                "trace-1",
		PolicyId:               "policy-1",
		PolicyVersion:          "v1",
		ConfigHash:             "config-1",
		ProjectId:              "p1",
		OrgId:                  "org-1",
		SchemaVersion:          serviceSchemaVersion,
	}
}

func testIngestPayload() *workerv1.JobPayload {
	return &workerv1.JobPayload{
		SchemaVersion: "ingest-v1",
		TypedPayload: &workerv1.JobPayload_Ingest{Ingest: &workerv1.IngestPayload{
			Path:      "docs/retry.md",
			Format:    "md",
			Content:   "# Retry\n\nDo not duplicate committed facts.",
			Scope:     "project:p1",
			ProjectId: "p1",
		}},
	}
}

func submitTestJob(t *testing.T, service *Service, jobType workerv1.JobType, payload *workerv1.JobPayload, key string) *workerv1.SubmitJobResponse {
	t.Helper()
	response, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        jobType,
		IdempotencyKey: key,
		Payload:        payload,
		SchemaVersion:  serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	return response
}

func protoCloneSubmitRequest(request *workerv1.SubmitJobRequest) *workerv1.SubmitJobRequest {
	cloned := &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        request.GetJobType(),
		IdempotencyKey: request.GetIdempotencyKey(),
		Payload: &workerv1.JobPayload{
			SchemaVersion: request.GetPayload().GetSchemaVersion(),
			TypedPayload: &workerv1.JobPayload_Ingest{Ingest: &workerv1.IngestPayload{
				Path:      request.GetPayload().GetIngest().GetPath(),
				Format:    request.GetPayload().GetIngest().GetFormat(),
				Content:   request.GetPayload().GetIngest().GetContent(),
				Scope:     request.GetPayload().GetIngest().GetScope(),
				ProjectId: request.GetPayload().GetIngest().GetProjectId(),
			}},
		},
		SchemaVersion: request.GetSchemaVersion(),
	}
	return cloned
}
