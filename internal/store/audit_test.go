package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
)

func TestAppendOpsEventTxUsesDedicatedChainAndTransaction(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	internal := appendTestEvent(t, db, "internal", "legacy-actor", "internal-payload")

	tx, err := db.WriteTx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	details := map[string]any{"stage": "expand", "attempt": float64(1)}
	first, err := AppendOpsEventTx(ctx, tx, "migration.expand_started", "operator", "request-1", details)
	if err != nil {
		t.Fatal(err)
	}
	if first.TenantID != OpsTenantID || first.Seq != 1 || first.Actor != "operator" {
		t.Fatalf("ops event = %+v", first)
	}
	second, err := AppendOpsEventTx(ctx, tx, "migration.expand_completed", "operator", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.Seq != 2 || second.PrevHash != first.Hash {
		t.Fatalf("ops chain link = %+v, want seq=2 prev=%q", second, first.Hash)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	var stored OpsAuditEvent
	if err := json.Unmarshal(first.Payload, &stored); err != nil {
		t.Fatalf("decode ops payload: %v", err)
	}
	want := OpsAuditEvent{
		SchemaVersion: OpsAuditSchemaVersion,
		Event:         "migration.expand_started",
		Actor:         "operator",
		RequestID:     "request-1",
		Details:       details,
	}
	if !reflect.DeepEqual(stored, want) {
		t.Fatalf("ops payload = %+v, want %+v", stored, want)
	}
	var completed OpsAuditEvent
	if err := json.Unmarshal(second.Payload, &completed); err != nil {
		t.Fatal(err)
	}
	if completed.RequestID != "" || completed.Details == nil || len(completed.Details) != 0 {
		t.Fatalf("optional request_id/default details = %+v", completed)
	}
	if err := VerifyChain(ctx, db, OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
	if err := VerifyChain(ctx, db, "internal"); err != nil {
		t.Fatalf("VerifyChain internal: %v", err)
	}
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM events WHERE tenant_id='internal'`); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("internal event count = %d, want 1", count)
	}
	var persisted Event
	if err := db.RO().QueryRow(`SELECT tenant_id, seq, wall_ts, actor, payload, prev_hash, hash FROM events WHERE tenant_id='internal' AND seq=1`).Scan(
		&persisted.TenantID, &persisted.Seq, &persisted.WallTS, &persisted.Actor, &persisted.Payload, &persisted.PrevHash, &persisted.Hash); err != nil {
		t.Fatal(err)
	}
	if persisted.Hash != internal.Hash || string(persisted.Payload) != "internal-payload" {
		t.Fatalf("internal event changed: %+v", persisted)
	}
}

func TestAppendOpsEventTxRollsBackOnAuditFailure(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	appendTestEvent(t, db, "internal", "legacy-actor", "internal-payload")
	if _, err := db.RW().Exec(`CREATE TRIGGER reject_ops_audit BEFORE INSERT ON events
		WHEN NEW.tenant_id='qaq-ops' BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}

	tx, err := db.WriteTx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := AppendOpsEventTx(ctx, tx, "snapshot.rebuild_requested", "operator", "", nil); err == nil {
		t.Fatal("AppendOpsEventTx succeeded despite audit trigger")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO projects(id, tenant_id) VALUES('must-rollback', 'internal')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM events WHERE tenant_id=?`, OpsTenantID); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("ops event count after rollback = %d, want 0", count)
	}
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM projects WHERE id='must-rollback'`); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("caller transaction was not rolled back")
	}
	if err := VerifyChain(ctx, db, "internal"); err != nil {
		t.Fatalf("internal chain changed: %v", err)
	}
}

func TestAppendOpsEventTxRejectsInvalidInputBeforeAppend(t *testing.T) {
	db := newTestDB(t)
	tx, err := db.WriteTx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := AppendOpsEventTx(context.Background(), tx, "", "actor", "", nil); err == nil {
		t.Fatal("empty event was accepted")
	}
	if _, err := AppendOpsEventTx(context.Background(), tx, "event", " ", "", nil); err == nil {
		t.Fatal("blank actor was accepted")
	}
	if _, err := AppendOpsEventTx(context.Background(), tx, "event", "actor", "", map[string]any{"bad": func() {}}); err == nil {
		t.Fatalf("unserializable details error = %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM events WHERE tenant_id=?`, OpsTenantID); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("invalid input appended %d ops events", count)
	}
}

func TestOpsAuditChainSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "audit.db")
	database, err := OpenRW(path, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(ctx); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	tx, err := database.WriteTx(ctx)
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	first, err := AppendOpsEventTx(ctx, tx, "config.migration_change_requested", "operator", "request-1", map[string]any{"action": "switch"})
	if err != nil {
		_ = tx.Rollback()
		_ = database.Close()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenRW(path, 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if err := VerifyChain(ctx, reopened, OpsTenantID); err != nil {
		t.Fatalf("VerifyChain after reopen: %v", err)
	}
	tx, err = reopened.WriteTx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	second, err := AppendOpsEventTx(ctx, tx, "config.migration_change_applied", "operator", "request-1", map[string]any{"action": "switch"})
	if err != nil {
		t.Fatal(err)
	}
	if second.Seq != 2 || second.PrevHash != first.Hash {
		t.Fatalf("reopened chain link = %+v, want seq=2 prev=%q", second, first.Hash)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := VerifyChain(ctx, reopened, OpsTenantID); err != nil {
		t.Fatalf("VerifyChain after append: %v", err)
	}
}
