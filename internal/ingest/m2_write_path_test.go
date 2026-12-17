package ingest

import (
	"context"
	"fmt"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/index"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
)

func TestIngestSupersedesHistoryAndWritesRelations(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "idx-m2")
	ctx := context.Background()
	baseJob := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}

	targetPayload := []byte(`{"path":"docs/target.md","format":"md","scope":"project:p1","project_id":"p1","source_type":"formal","content":"# Target\n\nCanonical target text."}`)
	baseJob.Payload = targetPayload
	target, err := service.HandleIngest(ctx, baseJob)
	if err != nil {
		t.Fatal(err)
	}
	targetID := target.EntryIDs[0]

	relationPayload := []byte(fmt.Sprintf(`{"path":"docs/related.md","format":"md","scope":"project:p1","project_id":"p1","source_type":"meeting","content":"---\nalias_of: %s\nconflict_with: [%s]\n---\n# Related\n\nRelated text."}`, targetID, targetID))
	baseJob.Payload = relationPayload
	if _, err := service.HandleIngest(ctx, baseJob); err != nil {
		t.Fatal(err)
	}
	var aliasCount, conflictCount int
	if err := db.RO().Get(&aliasCount, `SELECT COUNT(*) FROM relations WHERE tenant_id='t1' AND relation='alias' AND to_id=?`, targetID); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&conflictCount, `SELECT COUNT(*) FROM relations WHERE tenant_id='t1' AND relation='conflict' AND to_id=?`, targetID); err != nil {
		t.Fatal(err)
	}
	if aliasCount != 1 || conflictCount != 1 {
		t.Fatalf("relation counts alias=%d conflict=%d", aliasCount, conflictCount)
	}

	baseJob.Payload = []byte(`{"path":"docs/versioned.md","format":"md","scope":"project:p1","project_id":"p1","source_type":"formal","content":"# Rule\n\nOld rule text."}`)
	first, err := service.HandleIngest(ctx, baseJob)
	if err != nil {
		t.Fatal(err)
	}
	baseJob.Payload = []byte(`{"path":"docs/versioned.md","format":"md","scope":"project:p1","project_id":"p1","source_type":"formal","content":"# Rule\n\nNew rule text."}`)
	second, err := service.HandleIngest(ctx, baseJob)
	if err != nil {
		t.Fatal(err)
	}
	if first.EntryIDs[0] == second.EntryIDs[0] {
		t.Fatalf("changed content reused entry id: %s", first.EntryIDs[0])
	}
	var oldStatus, oldSupersedes string
	var oldVersion, newVersion int64
	if err := db.RO().QueryRow(`SELECT status,version,supersedes_id FROM entries WHERE id=?`, first.EntryIDs[0]).Scan(&oldStatus, &oldVersion, &oldSupersedes); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().QueryRow(`SELECT version FROM entries WHERE id=?`, second.EntryIDs[0]).Scan(&newVersion); err != nil {
		t.Fatal(err)
	}
	if oldStatus != "historical" || oldVersion != 1 || newVersion != 2 {
		t.Fatalf("version history old=(%s,v%d) new=v%d", oldStatus, oldVersion, newVersion)
	}
	var newSupersedes string
	if err := db.RO().QueryRow(`SELECT supersedes_id FROM entries WHERE id=?`, second.EntryIDs[0]).Scan(&newSupersedes); err != nil {
		t.Fatal(err)
	}
	if newSupersedes != first.EntryIDs[0] {
		t.Fatalf("new supersedes = %q, want %q", newSupersedes, first.EntryIDs[0])
	}

	manifest, artifact, err := index.BuildArtifact(ctx, db, "t1", "idx-m2-artifact", "artifact.json", "model-1", 4, second.FactSeq)
	if err != nil {
		t.Fatal(err)
	}
	backend := index.NewMemoryBackend()
	if err := backend.Activate(ctx, manifest, artifact); err != nil {
		t.Fatal(err)
	}
	snapshot := backend.Active()
	if snapshot == nil {
		t.Fatal("snapshot is nil")
	}
	var versionedDoc string
	for _, doc := range snapshot.Documents {
		if doc.Path == "docs/versioned.md" && doc.Version == 2 {
			versionedDoc = doc.Text
		}
	}
	if versionedDoc != "New rule text." {
		t.Fatalf("versioned document = %q, want only new text", versionedDoc)
	}
	oldAnchor := ""
	for _, item := range snapshot.Items {
		if item.EntryID == first.EntryIDs[0] {
			oldAnchor = item.AnchorState
		}
	}
	if oldAnchor != "drifted" {
		t.Fatalf("old anchor = %q, want drifted", oldAnchor)
	}
}
