package ingest

import (
	"context"
	"fmt"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/index"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
)

func TestIngestDeletedBlockBecomesHistorical(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "idx-delete")
	job := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	job.Payload = []byte(`{"path":"docs/delete.md","format":"md","scope":"project:p1","project_id":"p1","content":"# Keep\n\nKeep me.\n\n# Remove\n\nRemove me."}`)
	first, err := service.HandleIngest(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	job.Payload = []byte(`{"path":"docs/delete.md","format":"md","scope":"project:p1","project_id":"p1","content":"# Keep\n\nKeep me."}`)
	second, err := service.HandleIngest(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	if second.Idempotent {
		t.Fatal("block deletion was treated as an idempotent replay")
	}
	var removedID string
	if err := db.RO().QueryRow(`SELECT id FROM entries WHERE tenant_id='t1' AND path='docs/delete.md' AND section='Remove'`).Scan(&removedID); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := db.RO().QueryRow(`SELECT status FROM entries WHERE id=?`, removedID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "historical" {
		t.Fatalf("removed block status = %q, want historical", status)
	}
	manifest, artifact, err := index.BuildArtifact(context.Background(), db, "t1", "idx-delete-artifact", "artifact.json", "model-1", 4, second.FactSeq)
	if err != nil {
		t.Fatal(err)
	}
	backend := index.NewMemoryBackend()
	if err := backend.Activate(context.Background(), manifest, artifact); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, doc := range backend.Active().Documents {
		if doc.Path == "docs/delete.md" {
			found = true
			if doc.Text != "Keep me." {
				t.Fatalf("current document = %q, want Keep me. only", doc.Text)
			}
		}
	}
	if !found {
		t.Fatal("current document is missing")
	}
	if first.FactSeq == second.FactSeq {
		t.Fatal("block deletion did not append a new fact event")
	}
}

func TestIngestDocumentPreservesSourceBlockOrder(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "idx-order")
	job := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	job.Payload = []byte(`{"path":"docs/order.md","format":"md","scope":"project:p1","project_id":"p1","content":"# Zebra\n\nFirst paragraph.\n\n# Apple\n\nSecond paragraph.\n\n# Mango\n\nThird paragraph."}`)
	result, err := service.HandleIngest(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	manifest, artifact, err := index.BuildArtifact(context.Background(), db, "t1", "idx-order-artifact", "artifact.json", "model-1", 4, result.FactSeq)
	if err != nil {
		t.Fatal(err)
	}
	backend := index.NewMemoryBackend()
	if err := backend.Activate(context.Background(), manifest, artifact); err != nil {
		t.Fatal(err)
	}
	for _, doc := range backend.Active().Documents {
		if doc.Path == "docs/order.md" && doc.Text != "First paragraph.\n\nSecond paragraph.\n\nThird paragraph." {
			t.Fatalf("document order = %q", doc.Text)
		}
	}
}

func TestIngestPartialEditBuildsConsistentCurrentDocument(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "idx-partial")
	ctx := context.Background()
	job := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	job.Payload = []byte(`{"path":"docs/partial.md","format":"md","scope":"project:p1","project_id":"p1","content":"# A\n\nBlock A v1.\n\n# B\n\nBlock B v1."}`)
	if _, err := service.HandleIngest(ctx, job); err != nil {
		t.Fatal(err)
	}
	job.Payload = []byte(`{"path":"docs/partial.md","format":"md","scope":"project:p1","project_id":"p1","content":"# A\n\nBlock A v2.\n\n# B\n\nBlock B v1."}`)
	second, err := service.HandleIngest(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	manifest, artifact, err := index.BuildArtifact(ctx, db, "t1", "idx-partial-artifact", "artifact.json", "model-1", 4, second.FactSeq)
	if err != nil {
		t.Fatal(err)
	}
	backend := index.NewMemoryBackend()
	if err := backend.Activate(ctx, manifest, artifact); err != nil {
		t.Fatal(err)
	}
	var current, currentDocID string
	for _, doc := range backend.Active().Documents {
		if doc.Path == "docs/partial.md" && doc.Version == 2 {
			current = doc.Text
			currentDocID = doc.DocID
		}
	}
	if current != "Block A v2.\n\nBlock B v1." {
		t.Fatalf("current document = %q", current)
	}
	for _, item := range backend.Active().Items {
		if item.Text == "Block B v1." && (item.DocumentID != currentDocID || item.CurrentDocumentVersion != 2) {
			t.Fatalf("current evidence document pointer = %q/v%d, want %q/v2", item.DocumentID, item.CurrentDocumentVersion, currentDocID)
		}
	}
}

func TestIngestDeprecatedStatusIsNotIdempotentNoOp(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "idx-deprecate")
	job := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	job.Payload = []byte(`{"path":"docs/deprecated.md","format":"md","scope":"project:p1","project_id":"p1","content":"# Rule\n\nStill present."}`)
	first, err := service.HandleIngest(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	job.Payload = []byte(`{"path":"docs/deprecated.md","format":"md","scope":"project:p1","project_id":"p1","content":"---\nstatus: deprecated\n---\n# Rule\n\nStill present."}`)
	second, err := service.HandleIngest(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	if second.Idempotent {
		t.Fatal("status change was treated as an idempotent replay")
	}
	var status string
	if err := db.RO().QueryRow(`SELECT status FROM entries WHERE id=?`, first.EntryIDs[0]).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "deprecated" {
		t.Fatalf("status = %q, want deprecated", status)
	}
	manifest, artifact, err := index.BuildArtifact(context.Background(), db, "t1", "idx-deprecate-artifact", "artifact.json", "model-1", 4, second.FactSeq)
	if err != nil {
		t.Fatal(err)
	}
	backend := index.NewMemoryBackend()
	if err := backend.Activate(context.Background(), manifest, artifact); err != nil {
		t.Fatal(err)
	}
	for _, item := range backend.Active().Items {
		if item.EntryID == first.EntryIDs[0] {
			t.Fatal("deprecated entry remained in searchable artifact")
		}
	}
}

func TestIngestSamePathAcrossScopesDoesNotSupersede(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "idx-scopes")
	ctx := context.Background()
	projectJob := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	projectJob.Payload = []byte(`{"path":"docs/scoped.md","format":"md","scope":"project:p1","project_id":"p1","content":"# Scoped\n\nProject rule."}`)
	entry, err := service.HandleIngest(ctx, projectJob)
	if err != nil {
		t.Fatal(err)
	}
	orgJob := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1"}
	orgJob.Payload = []byte(`{"path":"docs/scoped.md","format":"md","scope":"org:o1","project_id":"p1","content":"# Scoped\n\nOrg rule."}`)
	if _, err := service.HandleIngest(ctx, orgJob); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := db.RO().QueryRow(`SELECT status FROM entries WHERE id=?`, entry.EntryIDs[0]).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "active" {
		t.Fatalf("project-scope entry status = %q after org-scope ingest", status)
	}
}

func TestIngestSamePathAcrossProjectsDoesNotSupersede(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "idx-projects")
	ctx := context.Background()
	jobA := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "pa"}
	jobA.Payload = []byte(`{"path":"docs/shared.md","format":"md","scope":"project:pa","project_id":"pa","content":"# Shared\n\nProject A rule."}`)
	entryA, err := service.HandleIngest(ctx, jobA)
	if err != nil {
		t.Fatal(err)
	}
	jobB := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "pb"}
	jobB.Payload = []byte(fmt.Sprintf(`{"path":"docs/shared.md","format":"md","scope":"project:pb","project_id":"pb","content":"# Shared\n\nProject B rule."}`))
	if _, err := service.HandleIngest(ctx, jobB); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := db.RO().QueryRow(`SELECT status FROM entries WHERE id=?`, entryA.EntryIDs[0]).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "active" {
		t.Fatalf("project A entry status = %q after project B ingest", status)
	}
	manifest, artifact, err := index.BuildArtifact(ctx, db, "t1", "idx-projects-artifact", "artifact.json", "model-1", 4, 2)
	if err != nil {
		t.Fatal(err)
	}
	backend := index.NewMemoryBackend()
	if err := backend.Activate(ctx, manifest, artifact); err != nil {
		t.Fatal(err)
	}
	for _, item := range backend.Active().Items {
		if item.EntryID == entryA.EntryIDs[0] && item.AnchorState != "resolved" {
			t.Fatalf("project A anchor = %q, want resolved", item.AnchorState)
		}
	}
}
