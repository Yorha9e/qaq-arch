package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
)

func TestHashJobRequestIncludesKnowledgeProfileContentIdentity(t *testing.T) {
	base := testJob("tenant-a", "actor-a", jobs.JobTypeFeedback, "profile-key", "same")
	base.KnowledgeProfileID = "engineering_v1"
	base.KnowledgeProfileVersion = "1.0.0"
	base.KnowledgeConfigHash = "profile-config-1"
	baseHash := hashJobRequest(base)
	if repeated := hashJobRequest(base); repeated != baseHash {
		t.Fatalf("request hash is unstable: %q != %q", repeated, baseHash)
	}

	tests := []struct {
		name   string
		mutate func(*jobs.Job)
	}{
		{name: "profile id", mutate: func(job *jobs.Job) { job.KnowledgeProfileID = "product_ops_v1" }},
		{name: "profile config hash", mutate: func(job *jobs.Job) { job.KnowledgeConfigHash = "profile-config-2" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			changed := base
			test.mutate(&changed)
			if got := hashJobRequest(changed); got == baseHash {
				t.Fatal("knowledge profile identity did not change request hash")
			}
		})
	}

	versionOnly := base
	versionOnly.KnowledgeProfileVersion = "2.0.0"
	if got := hashJobRequest(versionOnly); got != baseHash {
		t.Fatal("version-only profile bump changed content-level request hash")
	}
}

func TestSubmitJobRejectsKnowledgeProfileContentConflict(t *testing.T) {
	db := newTestDB(t)
	store := NewJobStore(db)
	original := testJob("tenant-a", "actor-a", jobs.JobTypeFeedback, "profile-key", "same")
	original.KnowledgeProfileID = "engineering_v1"
	original.KnowledgeProfileVersion = "1.0.0"
	original.KnowledgeConfigHash = "profile-config-1"
	stored := submitJob(t, db, original)

	replay := original
	replay.ID = ""
	replay.RequestID = "request-2"
	got, replayed, err := store.SubmitJob(context.Background(), replay)
	if err != nil {
		t.Fatalf("equivalent profile replay: %v", err)
	}
	if !replayed || got.ID != stored.ID {
		t.Fatalf("equivalent profile replay = %+v, replayed=%v", got, replayed)
	}

	versionOnlyReplay := original
	versionOnlyReplay.ID = ""
	versionOnlyReplay.KnowledgeProfileVersion = "2.0.0"
	if got, replayed, err := store.SubmitJob(context.Background(), versionOnlyReplay); err != nil || !replayed || got.ID != stored.ID {
		t.Fatalf("version-only profile replay = %+v, replayed=%v, err=%v", got, replayed, err)
	}

	conflict := original
	conflict.ID = ""
	conflict.KnowledgeConfigHash = "profile-config-2"
	if _, _, err := store.SubmitJob(context.Background(), conflict); err == nil {
		t.Fatal("different knowledge profile content with the same idempotency key succeeded")
	} else {
		var known *apierr.Error
		if !errors.As(err, &known) || known.Code != apierr.CodeIdempotencyConflict {
			t.Fatalf("conflict error = %v, want %q", err, apierr.CodeIdempotencyConflict)
		}
	}

	var profileColumns int
	if err := db.RO().Get(&profileColumns, `SELECT COUNT(*) FROM pragma_table_info('jobs')
		WHERE name IN ('knowledge_profile_id', 'knowledge_profile_version', 'knowledge_config_hash')`); err != nil {
		t.Fatal(err)
	}
	if profileColumns != 0 {
		t.Fatalf("ephemeral knowledge profile identity added %d job columns", profileColumns)
	}
}
