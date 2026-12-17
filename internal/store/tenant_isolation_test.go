package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/ingest"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestTenantAwareIDsAvoidCrossTenantPrimaryKeyCollision(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenRW(filepath.Join(t.TempDir(), "tenant.db"), 5000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	ids := make(map[string]string)
	for _, tenantID := range []string{"tenant-a", "tenant-b"} {
		entries, err := ingest.NormalizeMarkdown("doc.md", "# S\n\nsame body", "project:p1", "p1", tenantID, "project_doc")
		if err != nil {
			t.Fatal(err)
		}
		entry := entries[0]
		ids[tenantID] = entry.ID
		if _, err := db.RW().ExecContext(ctx, `INSERT INTO entries
			(id, tenant_id, content_hash, path, section, block_idx, text, scope, project_id, status, source_type, version, source_ref)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			entry.ID, tenantID, entry.ContentHash, entry.Path, entry.Section, entry.BlockIdx, entry.Text,
			entry.Scope, entry.ProjectID, entry.Status, entry.SourceType, entry.Version, entry.SourceRef); err != nil {
			t.Fatalf("insert %s entry: %v", tenantID, err)
		}
		chunkID := ingest.ChunkID(entry.ID)
		if _, err := db.RW().ExecContext(ctx, `INSERT INTO chunks(chunk_id, tenant_id, text, entry_ids, project_id, scope, status)
			VALUES(?,?,?,?,?,?,?)`, chunkID, tenantID, entry.Text, `["`+entry.ID+`"]`, entry.ProjectID, entry.Scope, entry.Status); err != nil {
			t.Fatalf("insert %s chunk: %v", tenantID, err)
		}
		if _, err := db.RW().ExecContext(ctx, `INSERT INTO vectors(chunk_id, tenant_id, embedding, dim) VALUES(?,?,?,?)`,
			chunkID, tenantID, []byte{0, 0, 0, 0}, 1); err != nil {
			t.Fatalf("insert %s vector: %v", tenantID, err)
		}
	}
	if ids["tenant-a"] == ids["tenant-b"] {
		t.Fatal("different tenants produced the same entry ID")
	}
	for _, tenantID := range []string{"tenant-a", "tenant-b"} {
		var count int
		if err := db.RO().GetContext(ctx, &count, `SELECT COUNT(*) FROM entries WHERE tenant_id=?`, tenantID); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("%s entries = %d, want 1", tenantID, count)
		}
	}
}
