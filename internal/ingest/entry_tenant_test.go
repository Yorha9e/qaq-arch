package ingest

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestEntryEditUsesTenantAwareIDAndDoesNotCollide(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenRW(filepath.Join(t.TempDir(), "entries.db"), 5000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	service := NewService(db, embed.NewDeterministic("model", 4), "")
	write := EntryWrite{
		Path: "doc.md", Section: "s", BlockIdx: 0, Text: "acme body",
		Scope: "project:p1", ProjectID: "p1", Status: "active", SourceType: "formal",
	}
	job := jobs.Job{ID: "job-1", TenantID: "acme", Actor: "user", ProjectID: "p1", JobType: jobs.JobTypeEntryUpsert, RequestID: "req-1"}
	created, err := service.HandleEntryUpsert(ctx, job, write)
	if err != nil {
		t.Fatal(err)
	}
	if len(created.EntryIDs) != 1 {
		t.Fatalf("entry ids = %v", created.EntryIDs)
	}
	job.JobType = jobs.JobTypeEntryEdit
	write.Text = "shared body"
	edited, err := service.HandleEntryEdit(ctx, job, created.EntryIDs[0], write, "change")
	if err != nil {
		t.Fatal(err)
	}
	wantHash := ContentHashForTenant("acme", write.Scope, write.ProjectID, write.Path, write.Section, write.BlockIdx, write.Text)
	wantID := EntryID(wantHash)
	if len(edited.EntryIDs) != 1 || edited.EntryIDs[0] != wantID {
		t.Fatalf("edited entry ids = %v, want %s", edited.EntryIDs, wantID)
	}

	internalJob := jobs.Job{ID: "job-2", TenantID: "internal", Actor: "user", ProjectID: "p1", JobType: jobs.JobTypeEntryUpsert, RequestID: "req-2"}
	internalResult, err := service.HandleEntryUpsert(ctx, internalJob, write)
	if err != nil {
		t.Fatalf("internal upsert after acme edit: %v", err)
	}
	if len(internalResult.EntryIDs) != 1 || internalResult.EntryIDs[0] == wantID {
		t.Fatalf("internal entry ids = %v, want a distinct v1 id", internalResult.EntryIDs)
	}
	for tenantID, want := range map[string]int{"acme": 1, "internal": 1} {
		var count int
		if err := db.RO().Get(&count, `SELECT COUNT(*) FROM entries WHERE tenant_id=? AND status='active'`, tenantID); err != nil {
			t.Fatal(err)
		}
		if count != want {
			t.Fatalf("%s active entries = %d, want %d", tenantID, count, want)
		}
	}
}
