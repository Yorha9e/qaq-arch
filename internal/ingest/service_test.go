package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestHandleIngestWritesFactsAndEventInOneTransaction(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "idx-test")
	payload, err := json.Marshal(map[string]any{
		"path": "docs/rule.md", "format": "md", "scope": "project:p1", "project_id": "p1",
		"source_type": "formal", "content": "---\nversion: 2\n---\n# 规则\n第一段。\n\n第二段。",
	})
	if err != nil {
		t.Fatal(err)
	}
	job := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1", Payload: payload}
	result, err := service.HandleIngest(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	if result.ChunkCount != 2 || len(result.EntryIDs) != 2 || result.FactSeq != 1 || result.IndexVersion != "idx-test" {
		t.Fatalf("unexpected result: %+v", result)
	}
	var entryCount, chunkCount, vectorCount, eventCount int
	if err := db.RW().Get(&entryCount, `SELECT COUNT(*) FROM entries WHERE tenant_id=?`, "t1"); err != nil {
		t.Fatal(err)
	}
	if err := db.RW().Get(&chunkCount, `SELECT COUNT(*) FROM chunks WHERE tenant_id=?`, "t1"); err != nil {
		t.Fatal(err)
	}
	if err := db.RW().Get(&vectorCount, `SELECT COUNT(*) FROM vectors`); err != nil {
		t.Fatal(err)
	}
	if err := db.RW().Get(&eventCount, `SELECT COUNT(*) FROM events WHERE tenant_id=?`, "t1"); err != nil {
		t.Fatal(err)
	}
	if entryCount != 2 || chunkCount != 2 || vectorCount != 2 || eventCount != 1 {
		t.Fatalf("counts = entries:%d chunks:%d vectors:%d events:%d", entryCount, chunkCount, vectorCount, eventCount)
	}
	var version int64
	var status, sourceType, sourceRef, quotePrefix, quoteSuffix string
	if err := db.RW().QueryRow(`SELECT version,status,source_type,source_ref,quote_prefix,quote_suffix FROM entries WHERE id=?`, result.EntryIDs[0]).Scan(&version, &status, &sourceType, &sourceRef, &quotePrefix, &quoteSuffix); err != nil {
		t.Fatal(err)
	}
	if version != 2 || status != "active" || sourceType != "formal" || sourceRef != "docs/rule.md#规则~0" {
		t.Fatalf("entry metadata = version:%d status:%s source:%s ref:%s", version, status, sourceType, sourceRef)
	}
	if quotePrefix != "第一段。" || quoteSuffix != "第一段。" {
		t.Fatalf("entry fingerprints = %q, %q", quotePrefix, quoteSuffix)
	}
	var dim int
	var blob []byte
	if err := db.RW().QueryRow(`SELECT dim,embedding FROM vectors WHERE chunk_id=?`, ChunkID(result.EntryIDs[0])).Scan(&dim, &blob); err != nil {
		t.Fatal(err)
	}
	if dim != 4 || len(blob) != 16 {
		t.Fatalf("vector dim=%d bytes=%d", dim, len(blob))
	}
	if err := store.VerifyChain(context.Background(), db, "t1"); err != nil {
		t.Fatal(err)
	}
}

func TestHandleIngestDuplicateMarkdownIsIdempotent(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "idx-test")
	payload := []byte(`{"path":"docs/rule.md","format":"md","scope":"project:p1","project_id":"p1","content":"# Rule\n\nKeep facts immutable."}`)
	job := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1", Payload: payload}

	first, err := service.HandleIngest(context.Background(), job)
	if err != nil {
		t.Fatalf("first HandleIngest: %v", err)
	}
	if first.Idempotent || len(first.EntryIDs) != 1 {
		t.Fatalf("first result = %+v, want one new entry", first)
	}
	second, err := service.HandleIngest(context.Background(), job)
	if err != nil {
		t.Fatalf("duplicate HandleIngest returned %v, want idempotent success", err)
	}
	if !second.Idempotent {
		t.Fatalf("duplicate result = %+v, want idempotent=true", second)
	}
	if len(second.EntryIDs) != 1 || second.EntryIDs[0] != first.EntryIDs[0] {
		t.Fatalf("duplicate entry ids = %v, want %v", second.EntryIDs, first.EntryIDs)
	}
	if second.FactSeq != first.FactSeq || second.IndexVersion != first.IndexVersion {
		t.Fatalf("duplicate result changed fact metadata: first=%+v second=%+v", first, second)
	}

	var entryCount, contentHashCount, chunkCount, vectorCount, eventCount int
	if err := db.RO().Get(&entryCount, `SELECT COUNT(*) FROM entries WHERE tenant_id=?`, "t1"); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&contentHashCount, `SELECT COUNT(DISTINCT content_hash) FROM entries WHERE tenant_id=?`, "t1"); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&chunkCount, `SELECT COUNT(*) FROM chunks WHERE tenant_id=?`, "t1"); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&vectorCount, `SELECT COUNT(*) FROM vectors`); err != nil {
		t.Fatal(err)
	}
	if err := db.RO().Get(&eventCount, `SELECT COUNT(*) FROM events WHERE tenant_id=?`, "t1"); err != nil {
		t.Fatal(err)
	}
	if entryCount != 1 || contentHashCount != 1 || chunkCount != 1 || vectorCount != 1 || eventCount != 1 {
		t.Fatalf("duplicate ingest counts: entries=%d hashes=%d chunks=%d vectors=%d events=%d", entryCount, contentHashCount, chunkCount, vectorCount, eventCount)
	}
}

func TestHandleIngestEmbeddingFailureWritesNothing(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, failingEmbedder{}, "")
	payload := []byte(`{"path":"a.md","format":"md","content":"正文"}`)
	job := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, Payload: payload}
	_, err := service.HandleIngest(context.Background(), job)
	if err == nil {
		t.Fatal("expected embedding error")
	}
	var envelope *apierr.Error
	if !errors.As(err, &envelope) || envelope.Code != apierr.CodeEmbeddingUnavailable {
		t.Fatalf("error = %v", err)
	}
	var count int
	if err := db.RW().Get(&count, `SELECT COUNT(*) FROM events`); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("events = %d, want 0", count)
	}
}

func TestHandleIngestRejectsPayloadProjectMismatch(t *testing.T) {
	db := newIngestTestDB(t)
	service := NewService(db, embed.NewDeterministic("model-1", 4), "")
	payload := []byte(`{"path":"a.md","format":"md","project_id":"p2","content":"正文"}`)
	job := jobs.Job{TenantID: "t1", Actor: "worker", JobType: jobs.JobTypeIngest, ProjectID: "p1", Payload: payload}
	_, err := service.HandleIngest(context.Background(), job)
	if err == nil {
		t.Fatal("expected project mismatch error")
	}
	var envelope *apierr.Error
	if !errors.As(err, &envelope) || envelope.Code != apierr.CodeBadRequest {
		t.Fatalf("error = %v", err)
	}
}

func newIngestTestDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.OpenRW(filepath.Join(t.TempDir(), "qaq.db"), 5000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err = db.RW().Exec(`
CREATE TABLE IF NOT EXISTS entries(
  id TEXT PRIMARY KEY,
  tenant_id TEXT NOT NULL,
  content_hash TEXT NOT NULL,
  path TEXT NOT NULL,
  section TEXT NOT NULL DEFAULT '',
  block_idx INTEGER NOT NULL,
  text TEXT NOT NULL,
  scope TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  source_type TEXT NOT NULL,
  version INTEGER NOT NULL,
  source_ref TEXT NOT NULL,
  created_seq INTEGER NOT NULL,
  updated_seq INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS chunks(
  chunk_id TEXT PRIMARY KEY,
  tenant_id TEXT NOT NULL,
  text TEXT NOT NULL,
  entry_ids TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  scope TEXT NOT NULL,
  status TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS vectors(
  chunk_id TEXT PRIMARY KEY,
  embedding BLOB NOT NULL,
  dim INTEGER NOT NULL
);`)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

type failingEmbedder struct{}

func (failingEmbedder) Model() string  { return "bad" }
func (failingEmbedder) Dimension() int { return 4 }
func (failingEmbedder) Embed(context.Context, string) ([]float32, error) {
	return nil, fmt.Errorf("provider unavailable")
}
func (failingEmbedder) EmbedBatch(context.Context, []string) ([][]float32, error) {
	return nil, fmt.Errorf("provider unavailable")
}
