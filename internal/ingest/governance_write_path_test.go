package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestNormalizeMarkdownGovernanceDefaultsAndSourceTypeConflict(t *testing.T) {
	entries, err := NormalizeMarkdown("docs/default.md", "# Rule\n\nBody.", "project:p1", "p1", "t1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	entry := entries[0]
	if entry.Status != "active" || entry.SourceType != "formal" || entry.Version != 1 || entry.AliasOf != "" || len(entry.ConflictWith) != 0 {
		t.Fatalf("default governance = %+v", entry)
	}

	entries, err = NormalizeMarkdown("docs/source.md", "---\nsource_type: meeting\n---\nBody.", "project:p1", "p1", "t1", "")
	if err != nil {
		t.Fatal(err)
	}
	if entries[0].SourceType != "meeting" {
		t.Fatalf("frontmatter source_type = %q, want meeting", entries[0].SourceType)
	}
	if _, err := NormalizeMarkdown("docs/source.md", "---\nsource_type: meeting\n---\nBody.", "project:p1", "p1", "t1", "formal"); err == nil {
		t.Fatal("expected request/frontmatter source_type conflict")
	}
}

func TestHandleIngestRejectsSourceTypeConflictWithoutWriting(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	job := jobs.Job{ID: "ingest-source-conflict", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	job.Payload = []byte(`{"path":"docs/source.md","scope":"project:p1","project_id":"p1","source_type":"formal","content":"---\nsource_type: meeting\n---\nBody."}`)
	_, err := service.HandleIngest(context.Background(), job)
	requireIngestErrorCode(t, err, apierr.CodeBadRequest)
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM events WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("events = %d, want 0", count)
	}
}

func TestHandleIngestEventAndOutboxCarryFinalGovernance(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "idx-governance")
	ctx := context.Background()
	targetJob := jobs.Job{ID: "ingest-target", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	targetJob.Payload = []byte(`{"path":"docs/target.md","scope":"project:p1","project_id":"p1","content":"# Target\n\nCanonical target."}`)
	target, err := service.HandleIngest(ctx, targetJob)
	if err != nil {
		t.Fatal(err)
	}
	targetID := target.EntryIDs[0]

	job := jobs.Job{ID: "ingest-event", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	job.Payload = []byte(fmt.Sprintf(`{"path":"docs/source.md","scope":"project:p1","project_id":"p1","source_type":"meeting","content":"---\nstatus: pending\nversion: 2\nsource_type: meeting\nalias_of: %s\nconflict_with: [%s]\n---\n# Source\n\nRelated source."}`, targetID, targetID))
	result, err := service.HandleIngest(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	var eventPayload []byte
	if err := db.RO().QueryRow(`SELECT payload FROM events WHERE tenant_id='t1' AND seq=?`, result.FactSeq).Scan(&eventPayload); err != nil {
		t.Fatal(err)
	}
	event := decodeIngestEventPayload(t, eventPayload)
	if event.Status != "pending" || event.Version != 2 || event.SourceType != "meeting" || event.AliasOf != targetID || len(event.ConflictWith) != 1 || event.ConflictWith[0] != targetID {
		t.Fatalf("event governance = %+v", event)
	}
	if len(event.Entries) != 1 || event.Entries[0].EntryID != result.EntryIDs[0] || event.Entries[0].Version != 2 || event.Entries[0].SourceType != "meeting" {
		t.Fatalf("event entries = %+v", event.Entries)
	}
	var outboxPayload []byte
	if err := db.RO().QueryRow(`SELECT payload FROM outbox WHERE tenant_id='t1' AND job_id=? AND topic='ingest'`, job.ID).Scan(&outboxPayload); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(eventPayload, outboxPayload) {
		t.Fatalf("outbox payload = %s, event payload = %s", outboxPayload, eventPayload)
	}
	var status, sourceType string
	var version int64
	if err := db.RO().QueryRow(`SELECT status, source_type, version FROM entries WHERE tenant_id='t1' AND id=?`, result.EntryIDs[0]).Scan(&status, &sourceType, &version); err != nil {
		t.Fatal(err)
	}
	if status != event.Status || sourceType != event.SourceType || version != event.Version {
		t.Fatalf("fact governance = (%s,%s,%d), event = %+v", status, sourceType, version, event)
	}
}

func TestHandleIngestAliasConflictChangesConflictBeforeIdempotency(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	base := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	base.Payload = []byte(`{"path":"docs/target.md","scope":"project:p1","project_id":"p1","content":"# Target\n\nCanonical target."}`)
	target, err := service.HandleIngest(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	targetID := target.EntryIDs[0]
	base.ID = "ingest-related"
	base.Payload = []byte(fmt.Sprintf(`{"path":"docs/related.md","scope":"project:p1","project_id":"p1","content":"---\nversion: 1\nalias_of: %s\nconflict_with: [%s]\n---\n# Related\n\nRelated body."}`, targetID, targetID))
	first, err := service.HandleIngest(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := service.HandleIngest(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if !duplicate.Idempotent || duplicate.EntryIDs[0] != first.EntryIDs[0] {
		t.Fatalf("duplicate = %+v, first = %+v", duplicate, first)
	}

	base.Payload = []byte(`{"path":"docs/related.md","scope":"project:p1","project_id":"p1","content":"---\nversion: 1\n---\n# Related\n\nRelated body."}`)
	_, err = service.HandleIngest(ctx, base)
	requireIngestErrorCode(t, err, apierr.CodeConflict)
	var eventCount, aliasCount, conflictCount int
	if err := db.RO().Get(&eventCount, `SELECT COUNT(*) FROM events WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&aliasCount, `SELECT COUNT(*) FROM relations WHERE tenant_id='t1' AND from_id=? AND relation='alias'`, first.EntryIDs[0]); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&conflictCount, `SELECT COUNT(*) FROM relations WHERE tenant_id='t1' AND from_id=? AND relation='conflict'`, first.EntryIDs[0]); err != nil {
		t.Fatal(err)
	}
	if eventCount != 2 || aliasCount != 1 || conflictCount != 1 {
		t.Fatalf("events=%d alias=%d conflict=%d, want 2/1/1", eventCount, aliasCount, conflictCount)
	}
}

func TestHandleIngestVersionPreconditionsAndSupersede(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	job := jobs.Job{ID: "ingest-version", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	job.Payload = []byte(`{"path":"docs/version.md","scope":"project:p1","project_id":"p1","content":"---\nversion: 3\n---\n# Rule\n\nOld body."}`)
	first, err := service.HandleIngest(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	var version int64
	if err := db.RO().Get(&version, `SELECT version FROM entries WHERE tenant_id='t1' AND id=?`, first.EntryIDs[0]); err != nil {
		t.Fatal(err)
	}
	if version != 3 {
		t.Fatalf("initial version = %d, want 3", version)
	}

	wrongExpected := int64(2)
	job.ExpectedEntryVersion = &wrongExpected
	_, err = service.HandleIngest(ctx, job)
	requireIngestErrorCode(t, err, apierr.CodeVersionConflict)
	job.ExpectedEntryVersion = nil
	job.Payload = []byte(`{"path":"docs/version.md","scope":"project:p1","project_id":"p1","content":"---\nversion: 1\n---\n# Rule\n\nOld body."}`)
	duplicate, err := service.HandleIngest(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	if !duplicate.Idempotent || duplicate.EntryIDs[0] != first.EntryIDs[0] {
		t.Fatalf("frontmatter version replay = %+v, want idempotent %s", duplicate, first.EntryIDs[0])
	}
	if err := db.RO().Get(&version, `SELECT version FROM entries WHERE tenant_id='t1' AND id=?`, first.EntryIDs[0]); err != nil {
		t.Fatal(err)
	}
	if version != 3 {
		t.Fatalf("frontmatter replay overwrote version to %d", version)
	}

	correctExpected := int64(3)
	job.ExpectedEntryVersion = &correctExpected
	job.Payload = []byte(`{"path":"docs/version.md","scope":"project:p1","project_id":"p1","content":"---\nversion: 99\n---\n# Rule\n\nNew body."}`)
	second, err := service.HandleIngest(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&version, `SELECT version FROM entries WHERE tenant_id='t1' AND id=?`, second.EntryIDs[0]); err != nil {
		t.Fatal(err)
	}
	if version != 4 || first.EntryIDs[0] == second.EntryIDs[0] {
		t.Fatalf("superseded version = %d, ids = %s/%s", version, first.EntryIDs[0], second.EntryIDs[0])
	}
	job.Payload = []byte(`{"path":"docs/version.md","scope":"project:p1","project_id":"p1","content":"---\nversion: 1\n---\n# Rule\n\nNewer body."}`)
	_, err = service.HandleIngest(ctx, job)
	requireIngestErrorCode(t, err, apierr.CodeVersionConflict)
	job.ExpectedEntryVersion = nil
	if _, err := service.HandleIngest(ctx, job); err != nil {
		t.Fatal(err)
	}
}

func TestHandleIngestSourceTypeUpdateWritesAuditEvent(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	job := jobs.Job{ID: "ingest-source-update", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	job.Payload = []byte(`{"path":"docs/source-update.md","scope":"project:p1","project_id":"p1","source_type":"formal","content":"---\nversion: 1\n---\nBody."}`)
	first, err := service.HandleIngest(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	job.Payload = []byte(`{"path":"docs/source-update.md","scope":"project:p1","project_id":"p1","source_type":"meeting","content":"---\nversion: 1\n---\nBody."}`)
	second, err := service.HandleIngest(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	if second.Idempotent || second.EntryIDs[0] != first.EntryIDs[0] || second.FactSeq == first.FactSeq {
		t.Fatalf("source update result = %+v, first = %+v", second, first)
	}
	var sourceType string
	var version int64
	if err := db.RO().QueryRow(`SELECT source_type, version FROM entries WHERE tenant_id='t1' AND id=?`, first.EntryIDs[0]).Scan(&sourceType, &version); err != nil {
		t.Fatal(err)
	}
	if sourceType != "meeting" || version != 1 {
		t.Fatalf("fact source_type=%q version=%d", sourceType, version)
	}
	var eventPayload []byte
	if err := db.RO().QueryRow(`SELECT payload FROM events WHERE tenant_id='t1' AND seq=?`, second.FactSeq).Scan(&eventPayload); err != nil {
		t.Fatal(err)
	}
	event := decodeIngestEventPayload(t, eventPayload)
	if event.SourceType != sourceType {
		t.Fatalf("event source_type = %q, fact = %q", event.SourceType, sourceType)
	}
	var outboxCount int
	if err := db.RO().Get(&outboxCount, `SELECT COUNT(*) FROM outbox WHERE tenant_id='t1' AND job_id=? AND topic='ingest'`, job.ID); err != nil {
		t.Fatal(err)
	}
	if outboxCount != 2 {
		t.Fatalf("outbox count = %d, want 2", outboxCount)
	}
}

func TestHandleIngestRejectsCrossTenantRelation(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	targetJob := jobs.Job{ID: "cross-tenant-target", TenantID: "t2", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	targetJob.Payload = []byte(`{"path":"docs/target.md","scope":"project:p1","project_id":"p1","content":"# Target\n\nOther tenant."}`)
	target, err := service.HandleIngest(ctx, targetJob)
	if err != nil {
		t.Fatal(err)
	}
	job := jobs.Job{ID: "cross-tenant-source", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	job.Payload = []byte(fmt.Sprintf(`{"path":"docs/source.md","scope":"project:p1","project_id":"p1","content":"---\nalias_of: %s\n---\nBody."}`, target.EntryIDs[0]))
	_, err = service.HandleIngest(ctx, job)
	requireIngestErrorCode(t, err, apierr.CodeBadRequest)
	var entryCount, eventCount int
	if err := db.RO().Get(&entryCount, `SELECT COUNT(*) FROM entries WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&eventCount, `SELECT COUNT(*) FROM events WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if entryCount != 0 || eventCount != 0 {
		t.Fatalf("cross-tenant write entries=%d events=%d, want 0/0", entryCount, eventCount)
	}
}

func TestEntryWriteDefaultsDeclaredVersionAndPreconditions(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	job := jobs.Job{ID: "entry-default", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryUpsert, ProjectID: "p1"}
	write := EntryWrite{Path: "docs/default.md", Section: "Rule", Text: "Default body.", Scope: "project:p1", ProjectID: "p1"}
	created, err := service.HandleEntryUpsert(ctx, job, write)
	if err != nil {
		t.Fatal(err)
	}
	var status, sourceType string
	var version int64
	if err := db.RO().QueryRow(`SELECT status, source_type, version FROM entries WHERE tenant_id='t1' AND id=?`, created.EntryIDs[0]).Scan(&status, &sourceType, &version); err != nil {
		t.Fatal(err)
	}
	if status != "active" || sourceType != "formal" || version != 1 {
		t.Fatalf("default entry = (%s,%s,%d)", status, sourceType, version)
	}

	write.Version = 1
	duplicate, err := service.HandleEntryUpsert(ctx, job, write)
	if err != nil {
		t.Fatal(err)
	}
	if !duplicate.Idempotent {
		t.Fatalf("duplicate = %+v, want idempotent", duplicate)
	}
	write.Version = 2
	_, err = service.HandleEntryUpsert(ctx, job, write)
	requireIngestErrorCode(t, err, apierr.CodeVersionConflict)
	write.Version = 1
	wrongExpected := int64(2)
	job.ExpectedEntryVersion = &wrongExpected
	_, err = service.HandleEntryUpsert(ctx, job, write)
	requireIngestErrorCode(t, err, apierr.CodeVersionConflict)
	job.ExpectedEntryVersion = nil

	job.ID = "entry-declared-version"
	write.Path = "docs/declared.md"
	write.Version = 7
	declared, err := service.HandleEntryUpsert(ctx, job, write)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&version, `SELECT version FROM entries WHERE tenant_id='t1' AND id=?`, declared.EntryIDs[0]); err != nil {
		t.Fatal(err)
	}
	if version != 7 {
		t.Fatalf("declared version = %d, want 7", version)
	}

	job.ID = "entry-edit-version"
	job.JobType = jobs.JobTypeEntryEdit
	write.Path = "docs/default.md"
	write.Version = 1
	write.Text = "Edited body."
	edited, err := service.HandleEntryEdit(ctx, job, created.EntryIDs[0], write, "version test")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&version, `SELECT version FROM entries WHERE tenant_id='t1' AND id=?`, edited.EntryIDs[0]); err != nil {
		t.Fatal(err)
	}
	if version != 2 {
		t.Fatalf("edited version = %d, want 2", version)
	}
	job.ID = "entry-edit-stale"
	write.Version = 1
	_, err = service.HandleEntryEdit(ctx, job, edited.EntryIDs[0], write, "stale")
	requireIngestErrorCode(t, err, apierr.CodeVersionConflict)
}

func TestEntryWriteAliasConflictImmutableAndSourceTypeUpdate(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	base := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryUpsert, ProjectID: "p1"}
	base.ID = "entry-target"
	targetWrite := EntryWrite{Path: "docs/target.md", Section: "Target", Text: "Canonical target.", Scope: "project:p1", ProjectID: "p1", Version: 1}
	target, err := service.HandleEntryUpsert(ctx, base, targetWrite)
	if err != nil {
		t.Fatal(err)
	}
	base.ID = "entry-related"
	write := EntryWrite{Path: "docs/related.md", Section: "Related", Text: "Related body.", Scope: "project:p1", ProjectID: "p1", Version: 1, AliasOf: target.EntryIDs[0], ConflictWith: []string{target.EntryIDs[0]}}
	first, err := service.HandleEntryUpsert(ctx, base, write)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := service.HandleEntryUpsert(ctx, base, write)
	if err != nil {
		t.Fatal(err)
	}
	if !duplicate.Idempotent {
		t.Fatalf("duplicate = %+v, want idempotent", duplicate)
	}
	write.AliasOf = ""
	write.ConflictWith = nil
	_, err = service.HandleEntryUpsert(ctx, base, write)
	requireIngestErrorCode(t, err, apierr.CodeConflict)

	write.AliasOf = target.EntryIDs[0]
	write.ConflictWith = []string{target.EntryIDs[0]}
	write.SourceType = "meeting"
	base.ID = "entry-source-update"
	updated, err := service.HandleEntryUpsert(ctx, base, write)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Idempotent || updated.EntryIDs[0] != first.EntryIDs[0] {
		t.Fatalf("source update = %+v, first = %+v", updated, first)
	}
	var sourceType string
	if err := db.RO().Get(&sourceType, `SELECT source_type FROM entries WHERE tenant_id='t1' AND id=?`, first.EntryIDs[0]); err != nil {
		t.Fatal(err)
	}
	if sourceType != "meeting" {
		t.Fatalf("source_type = %q, want meeting", sourceType)
	}
	var eventPayload []byte
	if err := db.RO().QueryRow(`SELECT payload FROM events WHERE tenant_id='t1' AND seq=?`, updated.FactSeq).Scan(&eventPayload); err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := json.Unmarshal(eventPayload, &event); err != nil {
		t.Fatal(err)
	}
	if event["source_type"] != sourceType {
		t.Fatalf("event source_type = %#v, fact = %q", event["source_type"], sourceType)
	}
	var relationCount int
	if err := db.RO().Get(&relationCount, `SELECT COUNT(*) FROM relations WHERE tenant_id='t1' AND from_id=? AND relation IN ('alias','conflict')`, first.EntryIDs[0]); err != nil {
		t.Fatal(err)
	}
	if relationCount != 2 {
		t.Fatalf("relation count = %d, want 2", relationCount)
	}
}

func TestEntryWriteRejectsCrossTenantRelation(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	ctx := context.Background()
	targetJob := jobs.Job{ID: "entry-cross-target", TenantID: "t2", Actor: "worker", JobType: jobs.JobTypeEntryUpsert, ProjectID: "p1"}
	targetWrite := EntryWrite{Path: "docs/target.md", Section: "Target", Text: "Other tenant.", Scope: "project:p1", ProjectID: "p1", Version: 1}
	target, err := service.HandleEntryUpsert(ctx, targetJob, targetWrite)
	if err != nil {
		t.Fatal(err)
	}
	job := jobs.Job{ID: "entry-cross-source", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryUpsert, ProjectID: "p1"}
	write := EntryWrite{Path: "docs/source.md", Section: "Source", Text: "Body.", Scope: "project:p1", ProjectID: "p1", Version: 1, AliasOf: target.EntryIDs[0]}
	_, err = service.HandleEntryUpsert(ctx, job, write)
	requireIngestErrorCode(t, err, apierr.CodeBadRequest)
	var entryCount, eventCount int
	if err := db.RO().Get(&entryCount, `SELECT COUNT(*) FROM entries WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&eventCount, `SELECT COUNT(*) FROM events WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if entryCount != 0 || eventCount != 0 {
		t.Fatalf("cross-tenant entry write entries=%d events=%d, want 0/0", entryCount, eventCount)
	}
}

func TestEntryGovernancePersistsAcrossReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "reopen.db")
	db, err := store.OpenRW(path, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	targetJob := jobs.Job{ID: "reopen-target", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryUpsert, ProjectID: "p1"}
	targetWrite := EntryWrite{Path: "docs/target.md", Section: "Target", Text: "Canonical target.", Scope: "project:p1", ProjectID: "p1", Version: 1}
	target, err := service.HandleEntryUpsert(ctx, targetJob, targetWrite)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	job := jobs.Job{ID: "reopen-source", TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryUpsert, ProjectID: "p1"}
	write := EntryWrite{Path: "docs/source.md", Section: "Source", Text: "Related body.", Scope: "project:p1", ProjectID: "p1", Version: 1, AliasOf: target.EntryIDs[0], ConflictWith: []string{target.EntryIDs[0]}}
	source, err := service.HandleEntryUpsert(ctx, job, write)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := store.OpenRW(path, 5000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	service = NewService(reopened, embed.NewDeterministic("model-1", 4), "")
	duplicate, err := service.HandleEntryUpsert(ctx, job, write)
	if err != nil {
		t.Fatal(err)
	}
	if !duplicate.Idempotent || duplicate.EntryIDs[0] != source.EntryIDs[0] {
		t.Fatalf("reopened duplicate = %+v, original = %+v", duplicate, source)
	}
	var relationCount, eventCount, outboxCount int
	if err := reopened.RO().Get(&relationCount, `SELECT COUNT(*) FROM relations WHERE tenant_id='t1' AND from_id=? AND relation IN ('alias','conflict')`, source.EntryIDs[0]); err != nil {
		t.Fatal(err)
	}
	if err := reopened.RO().Get(&eventCount, `SELECT COUNT(*) FROM events WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if err := reopened.RO().Get(&outboxCount, `SELECT COUNT(*) FROM outbox WHERE tenant_id='t1' AND job_id=?`, job.ID); err != nil {
		t.Fatal(err)
	}
	if relationCount != 2 || eventCount != 2 || outboxCount != 1 {
		t.Fatalf("reopened relations=%d events=%d outbox=%d, want 2/2/1", relationCount, eventCount, outboxCount)
	}
}

func TestConcurrentEntryUpsertDoesNotDuplicateFacts(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	write := EntryWrite{Path: "docs/concurrent.md", Section: "Rule", Text: "Concurrent body.", Scope: "project:p1", ProjectID: "p1", Version: 1}
	type outcome struct {
		result EntryWriteResult
		err    error
	}
	start := make(chan struct{})
	results := make(chan outcome, 2)
	var waitGroup sync.WaitGroup
	for _, jobID := range []string{"concurrent-a", "concurrent-b"} {
		waitGroup.Add(1)
		go func(id string) {
			defer waitGroup.Done()
			<-start
			result, err := service.HandleEntryUpsert(context.Background(), jobs.Job{ID: id, TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeEntryUpsert, ProjectID: "p1"}, write)
			results <- outcome{result: result, err: err}
		}(jobID)
	}
	close(start)
	waitGroup.Wait()
	close(results)
	for outcome := range results {
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
	}
	var entryCount, eventCount, outboxCount int
	if err := db.RO().Get(&entryCount, `SELECT COUNT(*) FROM entries WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&eventCount, `SELECT COUNT(*) FROM events WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&outboxCount, `SELECT COUNT(*) FROM outbox WHERE tenant_id='t1'`); err != nil {
		t.Fatal(err)
	}
	if entryCount != 1 || eventCount != 1 || outboxCount != 1 {
		t.Fatalf("concurrent entries=%d events=%d outbox=%d, want 1/1/1", entryCount, eventCount, outboxCount)
	}
}

func requireIngestErrorCode(t *testing.T, err error, code apierr.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s error", code)
	}
	var envelope *apierr.Error
	if !errors.As(err, &envelope) || envelope.Code != code {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}

func decodeIngestEventPayload(t *testing.T, payload []byte) ingestEvent {
	t.Helper()
	var event ingestEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		t.Fatal(err)
	}
	return event
}
