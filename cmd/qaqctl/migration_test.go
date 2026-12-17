package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/migration"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestMigrationCLIStageAuditAndStatusReadOnly(t *testing.T) {
	sourcePath := newMigrationCLISource(t)
	targetPath := filepath.Join(t.TempDir(), "target.db")
	sourceBefore, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("QAQ_ACTOR", "env-operator")

	expand := runMigrationCLICommand(t, "expand", "--target", targetPath)
	if !expand.OK {
		t.Fatalf("expand report = %+v", expand)
	}
	backfill := runMigrationCLICommand(t, "backfill", "--target", targetPath, "--source", sourcePath, "--actor", "flag-operator")
	if !backfill.OK {
		t.Fatalf("backfill report = %+v", backfill)
	}
	verify := runMigrationCLICommand(t, "verify", "--target", targetPath, "--source", sourcePath)
	if !verify.OK || verify.EventChain == nil || !verify.EventChain.Verified {
		t.Fatalf("verify report = %+v", verify)
	}
	sourceAfter, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(sourceBefore, sourceAfter) {
		t.Fatal("migration CLI modified the source database")
	}

	events := readMigrationCLIOpsEvents(t, targetPath)
	wantEvents := []string{
		"migration.expand_started",
		"migration.expand_completed",
		"migration.backfill_started",
		"migration.backfill_completed",
		"migration.verify_started",
		"migration.verify_completed",
	}
	wantActors := []string{"env-operator", "env-operator", "flag-operator", "flag-operator", "env-operator", "env-operator"}
	if len(events) != len(wantEvents) {
		t.Fatalf("ops events = %+v, want %v", events, wantEvents)
	}
	for index, event := range events {
		if event.Event != wantEvents[index] || event.Actor != wantActors[index] {
			t.Fatalf("ops event %d = %+v", index, event)
		}
	}

	t.Setenv("QAQ_ACTOR", "")
	status := runMigrationCLICommand(t, "status", "--target", targetPath)
	if !status.OK {
		t.Fatalf("status report = %+v", status)
	}
	if got := readMigrationCLIOpsEvents(t, targetPath); len(got) != len(events) {
		t.Fatalf("status appended ops events: before=%d after=%d", len(events), len(got))
	}
}

func TestMigrationCLIRequiresActorForMutatingStages(t *testing.T) {
	t.Setenv("QAQ_ACTOR", "")
	sourcePath := newMigrationCLISource(t)
	for _, stage := range []string{"expand", "backfill", "verify"} {
		t.Run(stage, func(t *testing.T) {
			targetPath := filepath.Join(t.TempDir(), stage+".db")
			args := []string{"migration", stage, "--target", targetPath}
			if stage != "expand" {
				args = append(args, "--source", sourcePath)
			}
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code == 0 {
				t.Fatalf("%s succeeded without actor: %s", stage, stdout.String())
			}
			if !strings.Contains(stderr.String(), "--actor is required") {
				t.Fatalf("%s error = %s", stage, stderr.String())
			}
			if _, err := os.Stat(targetPath); !os.IsNotExist(err) {
				t.Fatalf("%s created target without actor: %v", stage, err)
			}
		})
	}
}

func runMigrationCLICommand(t *testing.T, stage string, args ...string) migration.Report {
	t.Helper()
	command := append([]string{"migration", stage}, args...)
	var stdout, stderr bytes.Buffer
	if code := run(command, &stdout, &stderr); code != 0 {
		t.Fatalf("qaqctl %v failed: %s", command, stderr.String())
	}
	var report migration.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode qaqctl output: %v (%s)", err, stdout.String())
	}
	return report
}

func newMigrationCLISource(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy.db")
	database, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func readMigrationCLIOpsEvents(t *testing.T, path string) []store.OpsAuditEvent {
	t.Helper()
	database, err := store.OpenRO(path, 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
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
	if err := store.VerifyChain(context.Background(), database, store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
	return events
}
