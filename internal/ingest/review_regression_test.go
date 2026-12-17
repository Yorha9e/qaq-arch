package ingest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestHandleIngestRejectsHistoricalReactivationAfterEntryEdit(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	ingestJob := jobs.Job{ID: "ingest-original", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	ingestJob.Payload = reviewIngestPayload(t, "docs/history.md", "# Rule\n\nOriginal body.")
	original, err := service.HandleIngest(ctx, ingestJob)
	if err != nil {
		t.Fatal(err)
	}

	editJob := jobs.Job{ID: "edit-original", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryEdit, ProjectID: "p1"}
	edited, err := service.HandleEntryEdit(ctx, editJob, original.EntryIDs[0], EntryWrite{
		Path: "docs/history.md", Section: "Rule", BlockIdx: 0, Text: "Edited body.",
		Scope: "project:p1", ProjectID: "p1", Version: 1,
	}, "regression setup")
	if err != nil {
		t.Fatal(err)
	}
	if edited.EntryIDs[0] == original.EntryIDs[0] {
		t.Fatalf("edit reused original entry id %s", original.EntryIDs[0])
	}

	for attempt := 0; attempt < 2; attempt++ {
		_, err := service.HandleIngest(ctx, ingestJob)
		requireIngestErrorCode(t, err, apierr.CodeConflict)
	}
	var originalStatus, editedStatus string
	if err := db.RO().QueryRow(`SELECT status FROM entries WHERE tenant_id='t1' AND id=?`, original.EntryIDs[0]).Scan(&originalStatus); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().QueryRow(`SELECT status FROM entries WHERE tenant_id='t1' AND id=?`, edited.EntryIDs[0]).Scan(&editedStatus); err != nil {
		t.Fatal(err)
	}
	if originalStatus != "historical" || editedStatus != "active" {
		t.Fatalf("statuses after rejected replay = %s/%s, want historical/active", originalStatus, editedStatus)
	}
	var eventCount int
	if err := db.RO().Get(&eventCount, `SELECT COUNT(*) FROM events WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if eventCount != 2 {
		t.Fatalf("events after rejected replay = %d, want 2", eventCount)
	}
}

func TestEntryUpsertRejectsHistoricalReactivationAfterEntryEdit(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	ingestJob := jobs.Job{ID: "ingest-original", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	ingestJob.Payload = reviewIngestPayload(t, "docs/history.md", "# Rule\n\nOriginal body.")
	original, err := service.HandleIngest(ctx, ingestJob)
	if err != nil {
		t.Fatal(err)
	}
	editJob := jobs.Job{ID: "edit-original", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryEdit, ProjectID: "p1"}
	edited, err := service.HandleEntryEdit(ctx, editJob, original.EntryIDs[0], EntryWrite{
		Path: "docs/history.md", Section: "Rule", BlockIdx: 0, Text: "Edited body.",
		Scope: "project:p1", ProjectID: "p1", Version: 1,
	}, "regression setup")
	if err != nil {
		t.Fatal(err)
	}

	upsertJob := jobs.Job{ID: "upsert-historical", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryUpsert, ProjectID: "p1"}
	for attempt := 0; attempt < 2; attempt++ {
		_, err := service.HandleEntryUpsert(ctx, upsertJob, EntryWrite{
			Path: "docs/history.md", Section: "Rule", BlockIdx: 0, Text: "Original body.",
			Scope: "project:p1", ProjectID: "p1", Version: 1,
		})
		requireIngestErrorCode(t, err, apierr.CodeConflict)
	}
	var activeCount int
	if err := db.RO().Get(&activeCount, `SELECT COUNT(*) FROM entries WHERE tenant_id='t1' AND path='docs/history.md' AND section='Rule' AND block_idx=0 AND status='active'`); err != nil {
		t.Fatal(err)
	}
	if activeCount != 1 {
		t.Fatalf("active entries on anchor = %d, want 1", activeCount)
	}
	var originalStatus, editedStatus string
	if err := db.RO().QueryRow(`SELECT status FROM entries WHERE tenant_id='t1' AND id=?`, original.EntryIDs[0]).Scan(&originalStatus); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().QueryRow(`SELECT status FROM entries WHERE tenant_id='t1' AND id=?`, edited.EntryIDs[0]).Scan(&editedStatus); err != nil {
		t.Fatal(err)
	}
	if originalStatus != "historical" || editedStatus != "active" {
		t.Fatalf("statuses after rejected upsert = %s/%s, want historical/active", originalStatus, editedStatus)
	}
}

func TestEntryUpsertRecordsSupersededActiveID(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	job := jobs.Job{ID: "upsert-original", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryUpsert, ProjectID: "p1"}
	write := EntryWrite{
		Path: "docs/supersede.md", Section: "Rule", BlockIdx: 0, Text: "Original body.",
		Scope: "project:p1", ProjectID: "p1", Version: 1,
	}
	original, err := service.HandleEntryUpsert(ctx, job, write)
	if err != nil {
		t.Fatal(err)
	}

	job.ID = "upsert-replacement"
	write.Text = "Replacement body."
	replacement, err := service.HandleEntryUpsert(ctx, job, write)
	if err != nil {
		t.Fatal(err)
	}
	if replacement.EntryIDs[0] == original.EntryIDs[0] {
		t.Fatalf("replacement reused entry id %s", original.EntryIDs[0])
	}
	var originalStatus, supersedesID string
	if err := db.RO().QueryRow(`SELECT status FROM entries WHERE tenant_id='t1' AND id=?`, original.EntryIDs[0]).Scan(&originalStatus); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().QueryRow(`SELECT supersedes_id FROM entries WHERE tenant_id='t1' AND id=?`, replacement.EntryIDs[0]).Scan(&supersedesID); err != nil {
		t.Fatal(err)
	}
	if originalStatus != "historical" || supersedesID != original.EntryIDs[0] {
		t.Fatalf("old status=%q new supersedes_id=%q, want historical/%s", originalStatus, supersedesID, original.EntryIDs[0])
	}
	if len(replacement.Superseded) != 1 || replacement.Superseded[0] != original.EntryIDs[0] {
		t.Fatalf("superseded result = %v, want [%s]", replacement.Superseded, original.EntryIDs[0])
	}
}

func TestEntryEditInheritsAndReplacesGovernanceRelations(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	baseJob := jobs.Job{ID: "upsert-target-a", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryUpsert, ProjectID: "p1"}
	targetA, err := service.HandleEntryUpsert(ctx, baseJob, EntryWrite{
		Path: "docs/target-a.md", Section: "Target", Text: "Target A.", Scope: "project:p1", ProjectID: "p1", Version: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	baseJob.ID = "upsert-target-b"
	targetB, err := service.HandleEntryUpsert(ctx, baseJob, EntryWrite{
		Path: "docs/target-b.md", Section: "Target", Text: "Target B.", Scope: "project:p1", ProjectID: "p1", Version: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	baseJob.ID = "upsert-source"
	source, err := service.HandleEntryUpsert(ctx, baseJob, EntryWrite{
		Path: "docs/source.md", Section: "Source", Text: "Source body.", Scope: "project:p1", ProjectID: "p1", Version: 1,
		AliasOf: targetA.EntryIDs[0], ConflictWith: []string{targetA.EntryIDs[0]},
	})
	if err != nil {
		t.Fatal(err)
	}

	editJob := jobs.Job{ID: "edit-inherit", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryEdit, ProjectID: "p1"}
	inherited, err := service.HandleEntryEdit(ctx, editJob, source.EntryIDs[0], EntryWrite{
		Path: "docs/source.md", Section: "Source", Text: "Inherited governance body.", Scope: "project:p1", ProjectID: "p1", Version: 1,
	}, "inherit governance")
	if err != nil {
		t.Fatal(err)
	}
	requireEntryRelations(t, db, inherited.EntryIDs[0], targetA.EntryIDs[0], []string{targetA.EntryIDs[0]})

	editJob.ID = "edit-replace"
	replaced, err := service.HandleEntryEdit(ctx, editJob, inherited.EntryIDs[0], EntryWrite{
		Path: "docs/source.md", Section: "Source", Text: "Replaced governance body.", Scope: "project:p1", ProjectID: "p1", Version: 2,
		AliasOf: targetB.EntryIDs[0], ConflictWith: []string{targetB.EntryIDs[0]},
	}, "replace governance")
	if err != nil {
		t.Fatal(err)
	}
	requireEntryRelations(t, db, replaced.EntryIDs[0], targetB.EntryIDs[0], []string{targetB.EntryIDs[0]})

	editJob.ID = "edit-empty-conflicts-inherits"
	inheritedAgain, err := service.HandleEntryEdit(ctx, editJob, replaced.EntryIDs[0], EntryWrite{
		Path: "docs/source.md", Section: "Source", Text: "Empty conflict body.", Scope: "project:p1", ProjectID: "p1", Version: 3,
		ConflictWith: nil,
	}, "empty conflicts inherit")
	if err != nil {
		t.Fatal(err)
	}
	requireEntryRelations(t, db, inheritedAgain.EntryIDs[0], targetB.EntryIDs[0], []string{targetB.EntryIDs[0]})
}

func TestEntryWritesAllocateVersionsFromDocumentMaximum(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	job := jobs.Job{ID: "version-original", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryUpsert, ProjectID: "p1"}
	write := EntryWrite{
		Path: "docs/versions.md", Section: "Rule", BlockIdx: 0, Text: "Original body.",
		Scope: "project:p1", ProjectID: "p1", Version: 1,
	}
	original, err := service.HandleEntryUpsert(ctx, job, write)
	if err != nil {
		t.Fatal(err)
	}
	job.ID = "version-replacement"
	write.Text = "Replacement body."
	replacement, err := service.HandleEntryUpsert(ctx, job, write)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RW().Exec(`UPDATE entries SET version=40 WHERE tenant_id='t1' AND id=?`, original.EntryIDs[0]); err != nil {
		t.Fatal(err)
	}

	job.ID = "version-new-anchor"
	write.Section = "Additional"
	write.BlockIdx = 1
	write.Text = "Additional body."
	additional, err := service.HandleEntryUpsert(ctx, job, write)
	if err != nil {
		t.Fatal(err)
	}
	if version := entryVersion(t, db, additional.EntryIDs[0]); version != 41 {
		t.Fatalf("new anchor version = %d, want document max+1 = 41", version)
	}

	job.ID = "version-edit"
	job.JobType = jobs.JobTypeEntryEdit
	edited, err := service.HandleEntryEdit(ctx, job, replacement.EntryIDs[0], EntryWrite{
		Path: "docs/versions.md", Section: "Rule", BlockIdx: 0, Text: "Edited replacement body.",
		Scope: "project:p1", ProjectID: "p1", Version: 2,
	}, "document max version")
	if err != nil {
		t.Fatal(err)
	}
	if version := entryVersion(t, db, edited.EntryIDs[0]); version != 42 {
		t.Fatalf("edited version = %d, want max(old=2, document=41)+1 = 42", version)
	}
}

func TestHandleIngestExpectedEntryVersionUsesDocumentMaximum(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	submit := func(content string, expected *int64) (Result, error) {
		job := jobs.Job{ID: "ingest-max-version", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1", ExpectedEntryVersion: expected}
		job.Payload = reviewIngestPayload(t, "docs/partial-version.md", content)
		return service.HandleIngest(ctx, job)
	}

	first, err := submit("# A\n\nA one.\n\n# B\n\nB one.", nil)
	if err != nil {
		t.Fatal(err)
	}
	expectedV1 := int64(1)
	second, err := submit("# A\n\nA two.\n\n# B\n\nB one.", &expectedV1)
	if err != nil {
		t.Fatal(err)
	}
	if second.EntryIDs[1] != first.EntryIDs[1] || entryVersion(t, db, second.EntryIDs[1]) != 1 {
		t.Fatalf("unchanged block was versioned or replaced: first=%v second=%v", first.EntryIDs, second.EntryIDs)
	}

	stale := int64(1)
	if _, err := submit("# A\n\nA three.\n\n# B\n\nB one.", &stale); err == nil {
		t.Fatal("stale document maximum was accepted")
	} else {
		requireIngestErrorCode(t, err, apierr.CodeVersionConflict)
	}
	expectedV2 := int64(2)
	third, err := submit("# A\n\nA three.\n\n# B\n\nB one.", &expectedV2)
	if err != nil {
		t.Fatal(err)
	}
	if third.EntryIDs[1] != first.EntryIDs[1] || entryVersion(t, db, third.EntryIDs[1]) != 1 {
		t.Fatalf("partial update changed unchanged block: %v", third.EntryIDs)
	}
	if version := entryVersion(t, db, third.EntryIDs[0]); version != 3 {
		t.Fatalf("updated block version = %d, want 3", version)
	}
	var eventCount int
	if err := db.RO().Get(&eventCount, `SELECT COUNT(*) FROM events WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if eventCount != 3 {
		t.Fatalf("events = %d, want 3", eventCount)
	}
}

func TestHandleIngestExpectedEntryVersionRequiresCurrentDocument(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	job := jobs.Job{ID: "ingest-no-active", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	job.Payload = reviewIngestPayload(t, "docs/historical-only.md", "---\nstatus: historical\n---\n# Rule\n\nArchived body.")
	if _, err := service.HandleIngest(ctx, job); err != nil {
		t.Fatal(err)
	}
	expected := int64(1)
	job.ExpectedEntryVersion = &expected
	_, err := service.HandleIngest(ctx, job)
	requireIngestErrorCode(t, err, apierr.CodeVersionConflict)
	var eventCount int
	if err := db.RO().Get(&eventCount, `SELECT COUNT(*) FROM events WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if eventCount != 1 {
		t.Fatalf("events without active document = %d, want 1", eventCount)
	}
}

func reviewIngestPayload(t *testing.T, path, content string) []byte {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"schema_version": "ingest-v1", "path": path, "format": "md",
		"scope": "project:p1", "project_id": "p1", "content": content,
	})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func entryVersion(t *testing.T, db *store.DB, entryID string) int64 {
	t.Helper()
	var version int64
	if err := db.RO().Get(&version, `SELECT version FROM entries WHERE tenant_id='t1' AND id=?`, entryID); err != nil {
		t.Fatal(err)
	}
	return version
}

func requireEntryRelations(t *testing.T, db *store.DB, entryID, wantAlias string, wantConflicts []string) {
	t.Helper()
	var alias string
	if err := db.RO().Get(&alias, `SELECT COALESCE((SELECT to_id FROM relations WHERE tenant_id='t1' AND from_id=? AND relation='alias' LIMIT 1), '')`, entryID); err != nil {
		t.Fatal(err)
	}
	var conflicts []string
	if err := db.RO().Select(&conflicts, `SELECT to_id FROM relations WHERE tenant_id='t1' AND from_id=? AND relation='conflict' ORDER BY to_id`, entryID); err != nil {
		t.Fatal(err)
	}
	if alias != wantAlias || !sameStringSet(conflicts, wantConflicts) {
		t.Fatalf("relations for %s = alias:%q conflicts:%v, want alias:%q conflicts:%v", entryID, alias, conflicts, wantAlias, wantConflicts)
	}
}
