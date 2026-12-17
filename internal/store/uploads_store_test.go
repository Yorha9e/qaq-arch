package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
)

func TestUploadStoreCreateReplayCommitAndCancelSync(t *testing.T) {
	db := newTestDB(t)
	uploads := NewUploadStore(db)
	job := testJob("tenant-a", "actor-a", jobs.JobTypeUploadCommit, "upload-create-1", "unused")
	session := UploadSession{
		TenantID: job.TenantID, Actor: job.Actor, ProjectID: job.ProjectID, OrgID: job.OrgID,
		IdempotencyKey: job.IdempotencyKey, PackageFormat: "markdown_metadata_v1",
		MaxFileBytes: 1024, MaxTotalBytes: 2048, ExpiresAt: time.Now().Add(time.Hour),
	}
	files := []UploadFile{{
		FileID: "file-1", Path: "docs/a.md", Format: "md", SizeBytes: 3, SHA256: strings.Repeat("a", 64),
	}}
	created, replayed, err := uploads.CreateSession(context.Background(), job, session, files)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if replayed || created.Status != jobs.JobStateCreated || created.JobID == "" || created.ManifestSHA256 == "" {
		t.Fatalf("created session = %+v, replayed=%v", created, replayed)
	}
	if _, ok, err := NewJobStore(db).ClaimJob(context.Background(), "worker-1", time.Now()); err != nil || ok {
		t.Fatalf("uncommitted upload was claimable: ok=%v err=%v", ok, err)
	}

	replaySession := session
	replaySession.ID = "ignored-new-id"
	replayedSession, replayed, err := uploads.CreateSession(context.Background(), job, replaySession, files)
	if err != nil {
		t.Fatalf("replay CreateSession: %v", err)
	}
	if !replayed || replayedSession.ID != created.ID || replayedSession.JobID != created.JobID {
		t.Fatalf("replay = %+v, want original %+v", replayedSession, created)
	}

	conflictFiles := append([]UploadFile(nil), files...)
	conflictFiles[0].Path = "docs/other.md"
	if _, _, err := uploads.CreateSession(context.Background(), job, session, conflictFiles); err == nil {
		t.Fatal("same idempotency key with different manifest succeeded")
	} else {
		var envelope *apierr.Error
		if !errors.As(err, &envelope) || envelope.Code != apierr.CodeIdempotencyConflict {
			t.Fatalf("conflict error = %v", err)
		}
	}

	uploaded, err := uploads.RecordFile(context.Background(), created.ID, "file-1", "/tmp/artifact", 3, strings.Repeat("a", 64))
	if err != nil {
		t.Fatalf("RecordFile: %v", err)
	}
	if uploaded.Status != jobs.JobStateUploaded || len(uploaded.Files) != 1 || !uploaded.Files[0].SHA256Verified {
		t.Fatalf("uploaded session = %+v", uploaded)
	}
	committed, err := uploads.Commit(context.Background(), created.ID, "commit-1", created.ManifestSHA256)
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if committed.Status != jobs.JobStateCommitted || committed.CommitKey != "commit-1" {
		t.Fatalf("committed session = %+v", committed)
	}
	if _, ok, err := NewJobStore(db).ClaimJob(context.Background(), "worker-1", time.Now()); err != nil || !ok {
		t.Fatalf("committed upload was not claimable: ok=%v err=%v", ok, err)
	}
	if err := NewJobStore(db).CancelJob(context.Background(), created.JobID); err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	cancelled, err := uploads.GetSession(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.Status != jobs.JobStateCancelled {
		t.Fatalf("session status after job cancel = %q", cancelled.Status)
	}
}

func TestUploadStoreRejectsPrematureCommitAndContentConflict(t *testing.T) {
	db := newTestDB(t)
	uploads := NewUploadStore(db)
	job := testJob("tenant-a", "actor-a", jobs.JobTypeUploadCommit, "upload-create-2", "unused")
	session := UploadSession{
		TenantID: job.TenantID, Actor: job.Actor, ProjectID: job.ProjectID, OrgID: job.OrgID,
		IdempotencyKey: job.IdempotencyKey, PackageFormat: "markdown_metadata_v1",
		MaxFileBytes: 1024, MaxTotalBytes: 2048, ExpiresAt: time.Now().Add(time.Hour),
	}
	files := []UploadFile{{
		FileID: "file-1", Path: "docs/a.md", Format: "md", SizeBytes: 3, SHA256: strings.Repeat("a", 64),
	}}
	created, _, err := uploads.CreateSession(context.Background(), job, session, files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := uploads.Commit(context.Background(), created.ID, "commit-1", created.ManifestSHA256); err == nil {
		t.Fatal("commit before upload succeeded")
	}
	if _, err := uploads.RecordFile(context.Background(), created.ID, "file-1", "/tmp/artifact", 4, strings.Repeat("a", 64)); err == nil {
		t.Fatal("mismatched file content was recorded")
	}
	if _, err := uploads.RecordFile(context.Background(), created.ID, "file-1", "/tmp/artifact", 3, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := uploads.RecordFile(context.Background(), created.ID, "file-1", "/tmp/artifact", 3, strings.Repeat("b", 64)); err == nil {
		t.Fatal("same file with different checksum was accepted")
	}
}
