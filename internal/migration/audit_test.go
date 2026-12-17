package migration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestMigrationAuditChainPreservesInternalHistory(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{
		SourcePath:    sourcePath,
		TargetPath:    targetPath,
		TenantID:      "internal",
		Actor:         "migration-operator",
		BatchSize:     2,
		BusyTimeoutMS: 5000,
	}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if _, err := Backfill(ctx, options); err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	internalBefore := readMigrationInternalEvents(t, targetPath)
	if _, err := Verify(ctx, options); err != nil {
		t.Fatalf("Verify: %v", err)
	}

	events := readMigrationOpsEvents(t, targetPath)
	wantEvents := []string{
		"migration.expand_started",
		"migration.expand_completed",
		"migration.backfill_started",
		"migration.backfill_completed",
		"migration.verify_started",
		"migration.verify_completed",
	}
	if len(events) != len(wantEvents) {
		t.Fatalf("ops events = %+v, want %v", events, wantEvents)
	}
	for index, event := range events {
		if event.Event != wantEvents[index] {
			t.Fatalf("ops event %d = %q, want %q", index, event.Event, wantEvents[index])
		}
		if event.SchemaVersion != store.OpsAuditSchemaVersion || event.Actor != options.Actor || event.RequestID != "" {
			t.Fatalf("ops event identity = %+v", event)
		}
		stage, _, _ := strings.Cut(strings.TrimPrefix(event.Event, "migration."), "_")
		if event.Details["stage"] != stage {
			t.Fatalf("ops event stage = %+v, want %q", event.Details, stage)
		}
		if event.Details["tenant_id"] != "internal" || event.Details["target_path"] != targetPath {
			t.Fatalf("ops event target = %+v", event.Details)
		}
	}
	if err := store.VerifyChain(ctx, openMigrationTarget(t, targetPath), store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
	assertMigrationInternalEventsEqual(t, targetPath, internalBefore)
	if len(internalBefore) != 2 {
		t.Fatalf("internal event count = %d, want 2", len(internalBefore))
	}

	beforeStatus := readMigrationOpsEvents(t, targetPath)
	status, err := Status(ctx, Options{TargetPath: targetPath, TenantID: "internal", BusyTimeoutMS: 5000})
	if err != nil {
		t.Fatalf("Status without actor: %v", err)
	}
	if !status.OK {
		t.Fatalf("Status report = %+v", status)
	}
	afterStatus := readMigrationOpsEvents(t, targetPath)
	if len(afterStatus) != len(beforeStatus) {
		t.Fatalf("Status appended ops events: before=%d after=%d", len(beforeStatus), len(afterStatus))
	}
}

func TestMigrationAuditRecordsFailedStages(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "operator", BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatal(err)
	}
	if _, err := Backfill(ctx, options); err != nil {
		t.Fatal(err)
	}
	target, err := store.OpenRW(targetPath, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.RW().Exec(`UPDATE entries SET text='tampered' WHERE id='e_legacy_alpha'`); err != nil {
		_ = target.Close()
		t.Fatal(err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(ctx, options); err == nil {
		t.Fatal("Verify succeeded with tampered target")
	}
	events := readMigrationOpsEvents(t, targetPath)
	if len(events) < 2 || events[len(events)-2].Event != "migration.verify_started" || events[len(events)-1].Event != "migration.verify_failed" {
		t.Fatalf("verify audit tail = %+v", events)
	}
	if !strings.Contains(events[len(events)-1].Details["error"].(string), "source/target mismatch") {
		t.Fatalf("verify failure details = %+v", events[len(events)-1].Details)
	}
	if err := store.VerifyChain(ctx, openMigrationTarget(t, targetPath), store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
}

func TestMigrationAuditFailureFailsClosed(t *testing.T) {
	ctx := context.Background()
	t.Run("expand start", func(t *testing.T) {
		targetPath := filepath.Join(t.TempDir(), "target.db")
		database, err := store.OpenRW(targetPath, 5000)
		if err != nil {
			t.Fatal(err)
		}
		if err := database.Migrate(ctx); err != nil {
			_ = database.Close()
			t.Fatal(err)
		}
		rejectMigrationOpsAudit(t, targetPath)
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := Expand(ctx, Options{TargetPath: targetPath, TenantID: "internal", Actor: "operator", BusyTimeoutMS: 5000}); err == nil {
			t.Fatal("Expand succeeded without a start audit event")
		}
		var count int
		if err := openMigrationTarget(t, targetPath).RO().Get(&count, `SELECT COUNT(*) FROM migration_state WHERE stage='expand'`); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatal("Expand recorded state after start audit failure")
		}
	})

	t.Run("backfill and verify start", func(t *testing.T) {
		sourcePath := newLegacyDatabase(t, legacyOptions{})
		targetPath := filepath.Join(t.TempDir(), "target.db")
		options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "operator", BusyTimeoutMS: 5000}
		if _, err := Expand(ctx, options); err != nil {
			t.Fatal(err)
		}
		internalBefore := readMigrationInternalEvents(t, targetPath)
		rejectMigrationOpsAudit(t, targetPath)
		if _, err := Backfill(ctx, options); err == nil {
			t.Fatal("Backfill succeeded without a start audit event")
		}
		if _, err := Verify(ctx, options); err == nil {
			t.Fatal("Verify succeeded without a start audit event")
		}
		target := openMigrationTarget(t, targetPath)
		var count int
		if err := target.RO().Get(&count, `SELECT COUNT(*) FROM entries WHERE tenant_id='internal'`); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatal("Backfill copied rows after start audit failure")
		}
		if err := target.RO().Get(&count, `SELECT COUNT(*) FROM migration_state WHERE stage IN ('backfill','verify')`); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatal("migration state was written after start audit failure")
		}
		assertMigrationInternalEventsEqual(t, targetPath, internalBefore)
	})
}

func TestMigrationCompletedAuditFailureRecordsFailedEvent(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "operator", BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatal(err)
	}
	database, err := store.OpenRW(targetPath, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.RW().Exec(`CREATE TRIGGER reject_backfill_completed BEFORE INSERT ON events
		WHEN NEW.tenant_id='qaq-ops' AND json_extract(NEW.payload, '$.event')='migration.backfill_completed'
		BEGIN SELECT RAISE(ABORT, 'completed audit unavailable'); END`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Backfill(ctx, options); err == nil {
		t.Fatal("Backfill succeeded without a completed audit event")
	}
	events := readMigrationOpsEvents(t, targetPath)
	if len(events) < 2 || events[len(events)-2].Event != "migration.backfill_started" || events[len(events)-1].Event != "migration.backfill_failed" {
		t.Fatalf("backfill audit tail = %+v", events)
	}
	if !strings.Contains(events[len(events)-1].Details["error"].(string), "completed audit unavailable") {
		t.Fatalf("backfill failure details = %+v", events[len(events)-1].Details)
	}
	if err := store.VerifyChain(ctx, openMigrationTarget(t, targetPath), store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
}

func TestMigrationAuditedOperationsRequireActor(t *testing.T) {
	ctx := context.Background()
	targetPath := filepath.Join(t.TempDir(), "not-created.db")
	if _, err := Expand(ctx, Options{TargetPath: targetPath, TenantID: "internal", BusyTimeoutMS: 5000}); err == nil || !strings.Contains(err.Error(), "actor is required") {
		t.Fatalf("Expand without actor error = %v", err)
	}
	if _, err := os.Stat(targetPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Expand without actor created target: %v", err)
	}
}

func openMigrationTarget(t *testing.T, path string) *store.DB {
	t.Helper()
	database, err := store.OpenRO(path, 5000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func readMigrationOpsEvents(t *testing.T, path string) []store.OpsAuditEvent {
	t.Helper()
	database := openMigrationTarget(t, path)
	rows, err := database.RO().Query(`SELECT actor, payload FROM events WHERE tenant_id=? ORDER BY seq`, store.OpsTenantID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []store.OpsAuditEvent
	for rows.Next() {
		var actor string
		var payload []byte
		if err := rows.Scan(&actor, &payload); err != nil {
			t.Fatal(err)
		}
		var event store.OpsAuditEvent
		if err := json.Unmarshal(payload, &event); err != nil {
			t.Fatal(err)
		}
		if actor != event.Actor {
			t.Fatalf("actor column = %q, payload actor = %q", actor, event.Actor)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func readMigrationInternalEvents(t *testing.T, path string) []store.Event {
	t.Helper()
	database := openMigrationTarget(t, path)
	rows, err := database.RO().Query(`SELECT tenant_id, seq, wall_ts, actor, payload, prev_hash, hash FROM events WHERE tenant_id='internal' ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []store.Event
	for rows.Next() {
		var event store.Event
		if err := rows.Scan(&event.TenantID, &event.Seq, &event.WallTS, &event.Actor, &event.Payload, &event.PrevHash, &event.Hash); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func assertMigrationInternalEventsEqual(t *testing.T, path string, want []store.Event) {
	t.Helper()
	got := readMigrationInternalEvents(t, path)
	if len(got) != len(want) {
		t.Fatalf("internal event count = %d, want %d", len(got), len(want))
	}
	for index := range want {
		if got[index].Seq != want[index].Seq || got[index].WallTS != want[index].WallTS ||
			got[index].Actor != want[index].Actor || string(got[index].Payload) != string(want[index].Payload) ||
			got[index].PrevHash != want[index].PrevHash || got[index].Hash != want[index].Hash {
			t.Fatalf("internal event %d changed: got=%+v want=%+v", index, got[index], want[index])
		}
	}
	if err := store.VerifyChain(context.Background(), openMigrationTarget(t, path), "internal"); err != nil {
		t.Fatalf("VerifyChain internal: %v", err)
	}
}

func rejectMigrationOpsAudit(t *testing.T, path string) {
	t.Helper()
	database, err := store.OpenRW(path, 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	if _, err := database.RW().Exec(`CREATE TRIGGER reject_migration_ops_audit BEFORE INSERT ON events
		WHEN NEW.tenant_id='qaq-ops' BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
}
