package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
)

func TestSubmitJobIdempotentReplayAndConflict(t *testing.T) {
	db := newTestDB(t)
	store := NewJobStore(db)
	original := submitJob(t, db, testJob("tenant-a", "actor-a", jobs.JobTypeUploadCommit, "key-1", "same"))

	replayedJob := original
	replayedJob.ID = ""
	got, replayed, err := store.SubmitJob(context.Background(), replayedJob)
	if err != nil {
		t.Fatalf("replay SubmitJob: %v", err)
	}
	if !replayed || got.ID != original.ID {
		t.Fatalf("replay = %v, id = %q, want true and %q", replayed, got.ID, original.ID)
	}

	conflict := testJob("tenant-a", "actor-a", jobs.JobTypeUploadCommit, "key-1", "different")
	if _, _, err := store.SubmitJob(context.Background(), conflict); err == nil {
		t.Fatal("different request with same idempotency key succeeded")
	}
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM jobs`); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("job count = %d, want 1", count)
	}
	found, err := store.FindJobByIdempotencyKey(context.Background(), "tenant-a", "actor-a", jobs.JobTypeUploadCommit, "key-1")
	if err != nil {
		t.Fatalf("FindJobByIdempotencyKey: %v", err)
	}
	if found.ID != original.ID {
		t.Fatalf("found id = %q, want %q", found.ID, original.ID)
	}
}

func TestSubmitJobIdempotentReplayIgnoresVolatileRequestMetadata(t *testing.T) {
	db := newTestDB(t)
	store := NewJobStore(db)
	original := submitJob(t, db, testJob("tenant-a", "actor-a", jobs.JobTypeUploadCommit, "key-1", "same"))

	replay := testJob("tenant-a", "actor-a", jobs.JobTypeUploadCommit, "key-1", "same")
	replay.RequestID = "request-2"
	replay.TraceID = "trace-2"
	replay.PolicyVersion = "v2"
	replay.ConfigHash = "config-2"
	got, replayed, err := store.SubmitJob(context.Background(), replay)
	if err != nil {
		t.Fatalf("replay with changed request metadata returned %v, want original job", err)
	}
	if !replayed || got.ID != original.ID {
		t.Fatalf("replay = %v, id = %q, want true and %q", replayed, got.ID, original.ID)
	}
	if got.RequestID != original.RequestID || got.TraceID != original.TraceID ||
		got.PolicyVersion != original.PolicyVersion || got.ConfigHash != original.ConfigHash {
		t.Fatalf("replay changed stored request metadata: %+v", got)
	}
	if string(got.Payload) != "same" {
		t.Fatalf("replayed payload = %q, want same", got.Payload)
	}

	var jobCount, eventCount, outboxCount int
	if err := db.RO().Get(&jobCount, `SELECT COUNT(*) FROM jobs`); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&eventCount, `SELECT COUNT(*) FROM events`); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&outboxCount, `SELECT COUNT(*) FROM outbox`); err != nil {
		t.Fatal(err)
	}
	if jobCount != 1 || eventCount != 1 || outboxCount != 1 {
		t.Fatalf("replay duplicated rows: jobs=%d events=%d outbox=%d", jobCount, eventCount, outboxCount)
	}
}

func TestSubmitJobIdempotencyScopeTenantActorAndJobType(t *testing.T) {
	db := newTestDB(t)
	store := NewJobStore(db)
	jobsToSubmit := []jobs.Job{
		testJob("tenant-a", "actor-a", jobs.JobTypeUploadCommit, "shared-key", "one"),
		testJob("tenant-a", "actor-b", jobs.JobTypeUploadCommit, "shared-key", "one"),
		testJob("tenant-a", "actor-a", jobs.JobTypeFeedback, "shared-key", "one"),
		testJob("tenant-b", "actor-a", jobs.JobTypeUploadCommit, "shared-key", "one"),
	}
	ids := make(map[string]bool)
	for _, job := range jobsToSubmit {
		got, replayed, err := store.SubmitJob(context.Background(), job)
		if err != nil {
			t.Fatalf("SubmitJob scope %s/%s/%s: %v", job.TenantID, job.Actor, job.JobType, err)
		}
		if replayed {
			t.Fatalf("scope %s/%s/%s unexpectedly replayed", job.TenantID, job.Actor, job.JobType)
		}
		if ids[got.ID] {
			t.Fatalf("scope collision produced duplicate id %q", got.ID)
		}
		ids[got.ID] = true
	}
	if len(ids) != 4 {
		t.Fatalf("distinct ids = %d, want 4", len(ids))
	}
	if _, err := store.FindJobByIdempotencyKey(context.Background(), "tenant-a", "actor-c", jobs.JobTypeUploadCommit, "shared-key"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("wrong actor lookup error = %v, want sql.ErrNoRows", err)
	}
	if _, err := store.FindJobByIdempotencyKey(context.Background(), "tenant-a", "actor-a", jobs.JobTypeIngest, "shared-key"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("wrong job type lookup error = %v, want sql.ErrNoRows", err)
	}
}

func TestSubmitJobWritesOutboxAndEventAtomically(t *testing.T) {
	db := newTestDB(t)
	if _, err := db.RW().Exec(`CREATE TRIGGER fail_outbox BEFORE INSERT ON outbox
		BEGIN SELECT RAISE(ABORT, 'forced outbox failure'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if _, _, err := NewJobStore(db).SubmitJob(context.Background(), testJob("tenant-a", "actor-a", jobs.JobTypeUploadCommit, "key-1", "one")); err == nil {
		t.Fatal("SubmitJob succeeded despite outbox failure")
	}
	var jobsCount, eventsCount, outboxCount int
	if err := db.RO().Get(&jobsCount, `SELECT COUNT(*) FROM jobs`); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&eventsCount, `SELECT COUNT(*) FROM events`); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&outboxCount, `SELECT COUNT(*) FROM outbox`); err != nil {
		t.Fatal(err)
	}
	if jobsCount != 0 || eventsCount != 0 || outboxCount != 0 {
		t.Fatalf("partial write after rollback: jobs=%d events=%d outbox=%d", jobsCount, eventsCount, outboxCount)
	}
}

func TestClaimJobLease(t *testing.T) {
	db := newTestDB(t)
	store := NewJobStore(db)
	submitted := submitJob(t, db, testJob("tenant-a", "actor-a", jobs.JobTypeIngest, "key-1", "one"))
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	claimed, ok, err := store.ClaimJob(context.Background(), "worker-1", now)
	if err != nil {
		t.Fatalf("ClaimJob worker-1: %v", err)
	}
	if !ok || claimed.ID != submitted.ID || claimed.Attempts != 1 {
		t.Fatalf("first claim = %+v, ok=%v", claimed, ok)
	}
	if _, ok, err := store.ClaimJob(context.Background(), "worker-2", now); err != nil || ok {
		t.Fatalf("active lease reclaimed: ok=%v err=%v", ok, err)
	}
	reclaimed, ok, err := store.ClaimJob(context.Background(), "worker-2", now.Add(ClaimLeaseDuration+time.Nanosecond))
	if err != nil {
		t.Fatalf("ClaimJob worker-2: %v", err)
	}
	if !ok || reclaimed.ID != submitted.ID || reclaimed.Attempts != 2 {
		t.Fatalf("expired lease claim = %+v, ok=%v", reclaimed, ok)
	}
	stored, err := store.GetJob(context.Background(), submitted.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Attempts != 2 {
		t.Fatalf("stored attempts = %d, want 2", stored.Attempts)
	}
}

func TestUpdateJobStateAndCancel(t *testing.T) {
	db := newTestDB(t)
	store := NewJobStore(db)
	submitted := submitJob(t, db, testJob("tenant-a", "actor-a", jobs.JobTypeUploadCommit, "key-1", "one"))
	if err := store.UpdateJobState(context.Background(), submitted.ID, jobs.JobStateUploading, "upload", 1, nil, "", 0, 1, ""); err != nil {
		t.Fatalf("UpdateJobState: %v", err)
	}
	if err := store.UpdateJobState(context.Background(), submitted.ID, jobs.JobStateCommitted, "skip", 1, nil, "", 0, 2, ""); err == nil {
		t.Fatal("invalid state transition succeeded")
	}
	if err := store.CancelJob(context.Background(), submitted.ID); err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	cancelled, err := store.GetJob(context.Background(), submitted.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.Status != jobs.JobStateCancelled || cancelled.FinishedAt == nil {
		t.Fatalf("cancelled job = %+v", cancelled)
	}
	if err := store.CancelJob(context.Background(), submitted.ID); err != nil {
		t.Fatalf("idempotent CancelJob: %v", err)
	}
	if err := store.UpdateJobState(context.Background(), submitted.ID, jobs.JobStateFailed, "done", 1, nil, "", 0, 2, ""); err == nil {
		t.Fatal("terminal job transition succeeded")
	}
}

func TestNonUploadJobStartsCommitted(t *testing.T) {
	db := newTestDB(t)
	got := submitJob(t, db, testJob("tenant-a", "actor-a", jobs.JobTypeIngest, "key-1", "one"))
	if got.Status != jobs.JobStateCommitted {
		t.Fatalf("ingest initial status = %q, want committed", got.Status)
	}
}

func TestClaimJobWithLeaseEnforcesTenantOrder(t *testing.T) {
	db := newTestDB(t)
	store := NewJobStore(db)
	first := submitJob(t, db, testJob("tenant-a", "actor-a", jobs.JobTypeIngest, "first", "one"))
	second := submitJob(t, db, testJob("tenant-a", "actor-a", jobs.JobTypeFeedback, "second", "two"))
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	claimed, ok, err := store.ClaimJobWithLease(context.Background(), "worker-1", now, 30*time.Second)
	if err != nil || !ok || claimed.ID != first.ID {
		t.Fatalf("first claim = %+v ok=%v err=%v", claimed, ok, err)
	}
	if _, ok, err := store.ClaimJobWithLease(context.Background(), "worker-2", now, 30*time.Second); err != nil || ok {
		t.Fatalf("same-tenant successor was claimed early: ok=%v err=%v", ok, err)
	}
	otherTenant := submitJob(t, db, testJob("tenant-b", "actor-a", jobs.JobTypeFeedback, "other", "three"))
	claimed, ok, err = store.ClaimJobWithLease(context.Background(), "worker-2", now, 30*time.Second)
	if err != nil || !ok || claimed.ID != otherTenant.ID {
		t.Fatalf("other tenant claim = %+v ok=%v err=%v", claimed, ok, err)
	}
	if err := store.CancelJob(context.Background(), first.ID); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err = store.ClaimJobWithLease(context.Background(), "worker-3", now, 30*time.Second)
	if err != nil || !ok || claimed.ID != second.ID {
		t.Fatalf("successor claim after terminal = %+v ok=%v err=%v", claimed, ok, err)
	}
}

func TestLeaseOwnerFencingAndRenewal(t *testing.T) {
	db := newTestDB(t)
	store := NewJobStore(db)
	submitted := submitJob(t, db, testJob("tenant-a", "actor-a", jobs.JobTypeIngest, "lease-fence", "one"))
	now := time.Now().UTC()
	first, ok, err := store.ClaimJobWithLease(context.Background(), "worker-1", now, time.Second)
	if err != nil || !ok || first.ID != submitted.ID {
		t.Fatalf("first claim = %+v ok=%v err=%v", first, ok, err)
	}
	if renewed, err := store.RenewJobLease(context.Background(), first.ID, "worker-1", first.Attempts, now.Add(500*time.Millisecond), 2*time.Second); err != nil || !renewed {
		t.Fatalf("renew = %v err=%v", renewed, err)
	}
	if _, ok, err := store.ClaimJobWithLease(context.Background(), "worker-2", now.Add(time.Second), time.Second); err != nil || ok {
		t.Fatalf("renewed lease was reclaimed: ok=%v err=%v", ok, err)
	}
	second, ok, err := store.ClaimJobWithLease(context.Background(), "worker-2", now.Add(3*time.Second), time.Second)
	if err != nil || !ok || second.ID != submitted.ID {
		t.Fatalf("expired claim = %+v ok=%v err=%v", second, ok, err)
	}
	if err := store.UpdateJobStateWithLease(context.Background(), first.ID, first.LeaseOwner, first.Attempts,
		jobs.JobStateValidating, "validating", first.Attempts, nil, "", 0, 0, ""); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale owner transition error = %v, want ErrLeaseLost", err)
	}
	current, err := store.GetJob(context.Background(), submitted.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != jobs.JobStateCommitted || current.LeaseOwner != "worker-2" {
		t.Fatalf("stale owner changed job = %+v", current)
	}
	if err := store.UpdateJobStateWithLease(context.Background(), second.ID, second.LeaseOwner, second.Attempts,
		jobs.JobStateValidating, "validating", second.Attempts, nil, "", 0, 0, ""); err != nil {
		t.Fatalf("current owner transition: %v", err)
	}
}

func TestDeferJobRetryAndDeadLetter(t *testing.T) {
	db := newTestDB(t)
	store := NewJobStore(db)
	submitted := submitJob(t, db, testJob("tenant-a", "actor-a", jobs.JobTypeIngest, "retry", "one"))
	now := time.Now().UTC()
	retryErr := apierr.New(apierr.CodeIndexUnavailable, "temporary")
	next := now.Add(2 * time.Second)
	if err := store.DeferJobRetry(context.Background(), submitted.ID, 1, retryErr, next); err != nil {
		t.Fatalf("DeferJobRetry: %v", err)
	}
	deferred, err := store.GetJob(context.Background(), submitted.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deferred.Status != jobs.JobStateCommitted || deferred.Attempts != 1 || deferred.LastErrorCode != string(apierr.CodeIndexUnavailable) {
		t.Fatalf("deferred job = %+v", deferred)
	}
	if _, ok, err := store.ClaimJobWithLease(context.Background(), "worker-1", now, time.Minute); err != nil || ok {
		t.Fatalf("deferred job was claimed before retry time: ok=%v err=%v", ok, err)
	}
	claimed, ok, err := store.ClaimJobWithLease(context.Background(), "worker-1", next, time.Minute)
	if err != nil || !ok || claimed.ID != submitted.ID {
		t.Fatalf("claim at retry time = %+v ok=%v err=%v", claimed, ok, err)
	}
	if err := store.UpdateJobStateWithLease(context.Background(), submitted.ID, claimed.LeaseOwner, claimed.Attempts, jobs.JobStateFailed, "dead_letter", 2, retryErr, "", 0, 1, ""); err != nil {
		t.Fatal(err)
	}
	dead, err := store.GetJob(context.Background(), submitted.ID)
	if err != nil {
		t.Fatal(err)
	}
	if dead.Status != jobs.JobStateFailed || dead.Stage != "dead_letter" || !dead.DeadLettered {
		t.Fatalf("dead letter job = %+v", dead)
	}
}

func TestCountJobBacklogExcludesTerminalAndUploadLifecycle(t *testing.T) {
	db := newTestDB(t)
	store := NewJobStore(db)
	states := []jobs.JobState{
		jobs.JobStateCommitted, jobs.JobStateValidating, jobs.JobStateIngesting, jobs.JobStateIndexing,
		jobs.JobStateCreated, jobs.JobStateUploading, jobs.JobStateUploaded,
		jobs.JobStateSucceeded, jobs.JobStateFailed, jobs.JobStatePartial, jobs.JobStateCancelled,
	}
	for _, state := range states {
		jobType := jobs.JobTypeIngest
		switch state {
		case jobs.JobStateCreated, jobs.JobStateUploading, jobs.JobStateUploaded:
			jobType = jobs.JobTypeUploadCommit
		}
		job := submitJob(t, db, testJob("tenant-a", "actor-a", jobType, "key-"+string(state), "one"))
		if _, err := db.RW().Exec(`UPDATE jobs SET status=? WHERE id=?`, state, job.ID); err != nil {
			t.Fatalf("set status %s: %v", state, err)
		}
	}

	got, err := store.CountJobBacklog(context.Background())
	if err != nil {
		t.Fatalf("CountJobBacklog: %v", err)
	}
	if got != 4 {
		t.Fatalf("backlog = %d, want 4", got)
	}
}

func TestCountClaimableJobsMatchesClaimEligibilityWithoutMutating(t *testing.T) {
	db := newTestDB(t)
	store := NewJobStore(db)
	now := time.Now().UTC()
	base := now.Add(-2 * time.Hour)
	sequence := 0
	nextCreatedAt := func() time.Time {
		sequence++
		return base.Add(time.Duration(sequence) * time.Second)
	}
	setJob := func(job jobs.Job, status jobs.JobState, createdAt time.Time, leaseOwner string, leaseUntil time.Time) {
		t.Helper()
		var leaseUntilValue interface{}
		if !leaseUntil.IsZero() {
			leaseUntilValue = leaseUntil.UnixNano()
		}
		if _, err := db.RW().Exec(`UPDATE jobs SET status=?, created_at=?, lease_owner=?, lease_until=? WHERE id=?`,
			status, createdAt.UnixNano(), leaseOwner, leaseUntilValue, job.ID); err != nil {
			t.Fatalf("set job metric fixture: %v", err)
		}
	}

	activeFirst := submitJob(t, db, testJob("tenant-active", "actor-a", jobs.JobTypeIngest, "first", "one"))
	setJob(activeFirst, jobs.JobStateCommitted, nextCreatedAt(), "worker-active", now.Add(time.Hour))
	activeSecond := submitJob(t, db, testJob("tenant-active", "actor-a", jobs.JobTypeFeedback, "second", "two"))
	setJob(activeSecond, jobs.JobStateCommitted, nextCreatedAt(), "", time.Time{})

	expiredFirst := submitJob(t, db, testJob("tenant-expired", "actor-a", jobs.JobTypeIngest, "first", "one"))
	setJob(expiredFirst, jobs.JobStateCommitted, nextCreatedAt(), "worker-expired", now.Add(-time.Hour))
	expiredSecond := submitJob(t, db, testJob("tenant-expired", "actor-a", jobs.JobTypeFeedback, "second", "two"))
	setJob(expiredSecond, jobs.JobStateCommitted, nextCreatedAt(), "", time.Time{})

	terminalFirst := submitJob(t, db, testJob("tenant-terminal", "actor-a", jobs.JobTypeIngest, "first", "one"))
	setJob(terminalFirst, jobs.JobStateSucceeded, nextCreatedAt(), "", time.Time{})
	terminalSecond := submitJob(t, db, testJob("tenant-terminal", "actor-a", jobs.JobTypeFeedback, "second", "two"))
	setJob(terminalSecond, jobs.JobStateCommitted, nextCreatedAt(), "", time.Time{})

	uploadFirst := submitJob(t, db, testJob("tenant-upload", "actor-a", jobs.JobTypeUploadCommit, "first", "one"))
	setJob(uploadFirst, jobs.JobStateUploaded, nextCreatedAt(), "", time.Time{})
	uploadSecond := submitJob(t, db, testJob("tenant-upload", "actor-a", jobs.JobTypeFeedback, "second", "two"))
	setJob(uploadSecond, jobs.JobStateCommitted, nextCreatedAt(), "", time.Time{})

	standalone := submitJob(t, db, testJob("tenant-standalone", "actor-a", jobs.JobTypeIngest, "first", "one"))
	setJob(standalone, jobs.JobStateCommitted, nextCreatedAt(), "", time.Time{})
	terminalOnly := submitJob(t, db, testJob("tenant-terminal-only", "actor-a", jobs.JobTypeIngest, "first", "one"))
	setJob(terminalOnly, jobs.JobStateFailed, nextCreatedAt(), "", time.Time{})
	uploadOnly := submitJob(t, db, testJob("tenant-upload-only", "actor-a", jobs.JobTypeUploadCommit, "first", "one"))
	setJob(uploadOnly, jobs.JobStateUploading, nextCreatedAt(), "", time.Time{})

	got, err := store.CountClaimableJobs(context.Background())
	if err != nil {
		t.Fatalf("CountClaimableJobs: %v", err)
	}
	if got != 4 {
		t.Fatalf("claimable = %d, want 4", got)
	}
	stored, err := store.GetJob(context.Background(), expiredFirst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Attempts != 0 || stored.LeaseOwner != "worker-expired" {
		t.Fatalf("count mutated expired job: %+v", stored)
	}
}
