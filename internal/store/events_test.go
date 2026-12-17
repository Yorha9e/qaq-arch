package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/jmoiron/sqlx"
)

func TestEventChainIsPerTenant(t *testing.T) {
	db := newTestDB(t)
	a1 := appendTestEvent(t, db, "tenant-a", "actor-a", "a1")
	b1 := appendTestEvent(t, db, "tenant-b", "actor-b", "b1")
	a2 := appendTestEvent(t, db, "tenant-a", "actor-a", "a2")
	b2 := appendTestEvent(t, db, "tenant-b", "actor-b", "b2")

	if a1.Seq != 1 || b1.Seq != 1 || a2.Seq != 2 || b2.Seq != 2 {
		t.Fatalf("per-tenant seqs = %d,%d,%d,%d, want 1,1,2,2", a1.Seq, b1.Seq, a2.Seq, b2.Seq)
	}
	if a1.PrevHash != "" || b1.PrevHash != "" {
		t.Fatalf("genesis prev hashes = %q,%q, want empty", a1.PrevHash, b1.PrevHash)
	}
	if a2.PrevHash != a1.Hash || b2.PrevHash != b1.Hash {
		t.Fatalf("chain links crossed tenants: a2.prev=%q a1.hash=%q b2.prev=%q b1.hash=%q", a2.PrevHash, a1.Hash, b2.PrevHash, b1.Hash)
	}
	if want := hashEvent([]byte("a1"), ""); a1.Hash != want {
		t.Fatalf("a1 hash = %q, want %q", a1.Hash, want)
	}
	if err := VerifyChain(context.Background(), db, "tenant-a"); err != nil {
		t.Fatalf("VerifyChain tenant-a: %v", err)
	}
	if err := VerifyChain(context.Background(), db, "tenant-b"); err != nil {
		t.Fatalf("VerifyChain tenant-b: %v", err)
	}
}

func TestVerifyChainDetectsTampering(t *testing.T) {
	db := newTestDB(t)
	appendTestEvent(t, db, "tenant-a", "actor-a", "one")
	appendTestEvent(t, db, "tenant-a", "actor-a", "two")
	if _, err := db.RW().Exec(`UPDATE events SET payload=? WHERE tenant_id=? AND seq=?`, []byte("tampered"), "tenant-a", 2); err != nil {
		t.Fatal(err)
	}
	if err := VerifyChain(context.Background(), db, "tenant-a"); err == nil {
		t.Fatal("VerifyChain accepted tampered payload")
	}
}

func TestVerifyChainRejectsCrossTenantLink(t *testing.T) {
	db := newTestDB(t)
	a1 := appendTestEvent(t, db, "tenant-a", "actor-a", "a1")
	b1 := appendTestEvent(t, db, "tenant-b", "actor-b", "b1")
	appendTestEvent(t, db, "tenant-b", "actor-b", "b2")
	if _, err := db.RW().Exec(`UPDATE events SET prev_hash=?, hash=? WHERE tenant_id=? AND seq=?`,
		a1.Hash, hashEvent([]byte("b2"), a1.Hash), "tenant-b", 2); err != nil {
		t.Fatal(err)
	}
	if b1.Hash == a1.Hash {
		t.Fatal("test setup produced identical hashes")
	}
	if err := VerifyChain(context.Background(), db, "tenant-b"); err == nil {
		t.Fatal("VerifyChain accepted a cross-tenant prev_hash link")
	}
}

func TestMigrateLegacyInternalEventsPreservesHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy, err := sqlx.Open("sqlite", sqliteDSN(path, false, 5000))
	if err != nil {
		t.Fatalf("open legacy: %v", err)
	}
	if _, err := legacy.Exec(`CREATE TABLE events(
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		wall_ts INTEGER NOT NULL,
		actor TEXT NOT NULL,
		payload TEXT NOT NULL,
		prev_hash TEXT NOT NULL,
		hash TEXT NOT NULL
	)`); err != nil {
		t.Fatalf("create legacy events: %v", err)
	}
	payload := []byte("legacy-payload")
	prevHash := ""
	hash := hashEvent(payload, prevHash)
	if _, err := legacy.Exec(`INSERT INTO events(seq, wall_ts, actor, payload, prev_hash, hash) VALUES(?,?,?,?,?,?)`,
		1, 1234, "legacy-actor", payload, prevHash, hash); err != nil {
		t.Fatalf("insert legacy event: %v", err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := OpenRW(path, 5000)
	if err != nil {
		t.Fatalf("OpenRW legacy: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate legacy: %v", err)
	}
	var tenantID, storedPrev, storedHash string
	var seq int64
	var storedPayload []byte
	if err := db.RO().QueryRow(`SELECT tenant_id, seq, payload, prev_hash, hash FROM events`).Scan(
		&tenantID, &seq, &storedPayload, &storedPrev, &storedHash); err != nil {
		t.Fatalf("read migrated event: %v", err)
	}
	if tenantID != "internal" || seq != 1 || string(storedPayload) != string(payload) || storedPrev != prevHash || storedHash != hash {
		t.Fatalf("legacy event changed: tenant=%q seq=%d payload=%q prev=%q hash=%q", tenantID, seq, storedPayload, storedPrev, storedHash)
	}
	if err := VerifyChain(context.Background(), db, "internal"); err != nil {
		t.Fatalf("VerifyChain internal: %v", err)
	}
	newTenantEvent := appendTestEvent(t, db, "tenant-b", "actor-b", "b1")
	if newTenantEvent.Seq != 1 {
		t.Fatalf("new tenant seq = %d, want 1", newTenantEvent.Seq)
	}
	if err := VerifyChain(context.Background(), db, "tenant-b"); err != nil {
		t.Fatalf("VerifyChain tenant-b: %v", err)
	}
}
