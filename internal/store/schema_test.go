package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/jmoiron/sqlx"
)

func TestMigrateAddsQuoteFingerprintsAndRelationSeqIdempotently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy, err := sqlx.Open("sqlite", sqliteDSN(path, false, 5000))
	if err != nil {
		t.Fatalf("open legacy: %v", err)
	}
	_, err = legacy.Exec(`
CREATE TABLE entries(
  id TEXT PRIMARY KEY,
  tenant_id TEXT NOT NULL,
  content_hash TEXT NOT NULL,
  path TEXT NOT NULL,
  section TEXT NOT NULL DEFAULT '',
  block_idx INTEGER NOT NULL DEFAULT 0,
  text TEXT NOT NULL,
  scope TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  source_type TEXT NOT NULL DEFAULT '',
  source_file_hash TEXT NOT NULL DEFAULT '',
  version INTEGER NOT NULL DEFAULT 1,
  supersedes_id TEXT NOT NULL DEFAULT '',
  source_ref TEXT NOT NULL,
  created_seq INTEGER NOT NULL DEFAULT 0,
  updated_seq INTEGER NOT NULL DEFAULT 0,
  UNIQUE(tenant_id, content_hash)
);
CREATE TABLE relations(
  tenant_id TEXT NOT NULL,
  from_id TEXT NOT NULL,
  relation TEXT NOT NULL,
  to_id TEXT NOT NULL,
  PRIMARY KEY(tenant_id, from_id, relation, to_id)
);`)
	if err != nil {
		_ = legacy.Close()
		t.Fatalf("create legacy schema: %v", err)
	}
	if _, err := legacy.Exec(`INSERT INTO entries
		(id, tenant_id, content_hash, path, text, scope, status, source_ref)
		VALUES('e_old', 't1', 'hash-old', 'old.md', 'legacy text', 'global', 'active', 'old.md#~0')`); err != nil {
		_ = legacy.Close()
		t.Fatalf("insert legacy entry: %v", err)
	}
	if _, err := legacy.Exec(`INSERT INTO relations(tenant_id, from_id, relation, to_id)
		VALUES('t1', 'e_old', 'alias', 'e_canonical')`); err != nil {
		_ = legacy.Close()
		t.Fatalf("insert legacy relation: %v", err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy: %v", err)
	}

	db, err := OpenRW(path, 5000)
	if err != nil {
		t.Fatalf("OpenRW: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for i := 0; i < 2; i++ {
		if err := db.Migrate(context.Background()); err != nil {
			t.Fatalf("Migrate run %d: %v", i+1, err)
		}
	}

	var text, quotePrefix, quoteSuffix string
	if err := db.RO().QueryRow(`SELECT text, quote_prefix, quote_suffix FROM entries WHERE id='e_old'`).
		Scan(&text, &quotePrefix, &quoteSuffix); err != nil {
		t.Fatalf("read migrated entry: %v", err)
	}
	if text != "legacy text" || quotePrefix != "" || quoteSuffix != "" {
		t.Fatalf("migrated entry = text:%q prefix:%q suffix:%q", text, quotePrefix, quoteSuffix)
	}
	var createdSeq int64
	if err := db.RO().Get(&createdSeq, `SELECT created_seq FROM relations WHERE from_id='e_old'`); err != nil {
		t.Fatalf("read migrated relation: %v", err)
	}
	if createdSeq != 0 {
		t.Fatalf("legacy relation created_seq = %d, want 0", createdSeq)
	}
	var userVersion int
	if err := db.RO().Get(&userVersion, `PRAGMA user_version`); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if userVersion != 8 {
		t.Fatalf("user_version = %d, want 8", userVersion)
	}
	for _, table := range []string{"vectors", "upload_files"} {
		var count int
		if err := db.RO().Get(&count, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name='tenant_id'`, table); err != nil {
			t.Fatalf("inspect %s tenant_id: %v", table, err)
		}
		if count != 1 {
			t.Fatalf("%s tenant_id column count = %d, want 1", table, count)
		}
	}
	for _, table := range []string{"gov_manifest", "feedback_idempotency", "migration_state", "active_snapshots"} {
		var count int
		if err := db.RO().Get(&count, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table); err != nil {
			t.Fatalf("inspect table %s: %v", table, err)
		}
		if count != 1 {
			t.Fatalf("table %s count = %d, want 1", table, count)
		}
	}
}
