package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/jobs"
)

func newTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := OpenRW(filepath.Join(t.TempDir(), "qaq.db"), 5000)
	if err != nil {
		t.Fatalf("OpenRW: %v", err)
	}
	if err := db.Migrate(context.Background()); err != nil {
		_ = db.Close()
		t.Fatalf("Migrate: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func testJob(tenantID, actor string, jobType jobs.JobType, key, payload string) jobs.Job {
	return jobs.Job{
		TenantID:       tenantID,
		Actor:          actor,
		JobType:        jobType,
		IdempotencyKey: key,
		Payload:        []byte(payload),
		RequestID:      "request-1",
		TraceID:        "trace-1",
		PolicyID:       "policy-1",
		PolicyVersion:  "v1",
		ConfigHash:     "config-1",
		ProjectID:      "project-1",
		OrgID:          "org-1",
	}
}

func submitJob(t *testing.T, db *DB, job jobs.Job) jobs.Job {
	t.Helper()
	got, replayed, err := NewJobStore(db).SubmitJob(context.Background(), job)
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	if replayed {
		t.Fatalf("SubmitJob unexpectedly replayed job %q", got.ID)
	}
	return got
}

func appendTestEvent(t *testing.T, db *DB, tenantID, actor, payload string) Event {
	t.Helper()
	tx, err := db.WriteTx(context.Background())
	if err != nil {
		t.Fatalf("WriteTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	event, err := AppendEventTx(context.Background(), tx, tenantID, actor, []byte(payload))
	if err != nil {
		t.Fatalf("AppendEventTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit event: %v", err)
	}
	return event
}
