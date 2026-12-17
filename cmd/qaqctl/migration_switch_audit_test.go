package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/migrationflag"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestMigrationConfigAuditCoversSwitchRollbackAndClear(t *testing.T) {
	path := copyMigrationConfig(t)
	if _, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--mode", "new", "--actor", "switch-admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runMigrationModeRollback(path, []string{"--tenant", "internal", "--mode", "dual", "--actor", "rollback-admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runMigrationModeClear(path, []string{"--tenant", "internal", "--actor", "clear-admin"}); err != nil {
		t.Fatal(err)
	}

	events := readMigrationConfigOpsEvents(t, path)
	wantEvents := []string{
		"config.migration_change_requested",
		"config.migration_change_applied",
		"config.migration_change_requested",
		"config.migration_change_applied",
		"config.migration_change_requested",
		"config.migration_change_applied",
	}
	wantActors := []string{"switch-admin", "switch-admin", "rollback-admin", "rollback-admin", "clear-admin", "clear-admin"}
	wantActions := []string{"switch", "switch", "rollback", "rollback", "clear", "clear"}
	if len(events) != len(wantEvents) {
		t.Fatalf("ops events = %+v, want %v", events, wantEvents)
	}
	for index, event := range events {
		if event.Event != wantEvents[index] || event.Actor != wantActors[index] || event.Details["action"] != wantActions[index] {
			t.Fatalf("ops event %d = %+v", index, event)
		}
		if event.SchemaVersion != store.OpsAuditSchemaVersion || event.Details["tenant_id"] != "internal" {
			t.Fatalf("ops event identity = %+v", event)
		}
		if _, ok := event.Details["storage_path"]; !ok {
			t.Fatalf("ops event missing storage_path: %+v", event.Details)
		}
	}
	if events[0].Details["mode"] != "new" || events[2].Details["mode"] != "dual" {
		t.Fatalf("mode details = %+v, %+v", events[0].Details, events[2].Details)
	}
	if _, ok := events[4].Details["mode"]; ok {
		t.Fatalf("clear unexpectedly recorded a mode: %+v", events[4].Details)
	}
	if err := store.VerifyChain(context.Background(), migrationConfigDatabase(t, path), store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
	var internalCount int
	if err := migrationConfigDatabase(t, path).RO().Get(&internalCount, `SELECT COUNT(*) FROM events WHERE tenant_id='internal'`); err != nil {
		t.Fatal(err)
	}
	if internalCount != 0 {
		t.Fatalf("config audit appended %d internal events", internalCount)
	}
}

func TestMigrationConfigActorFallbackAndRequired(t *testing.T) {
	path := copyMigrationConfig(t)
	t.Setenv("QAQ_ACTOR", "env-admin")
	if _, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--mode", "new"}); err != nil {
		t.Fatalf("switch with QAQ_ACTOR fallback: %v", err)
	}
	events := readMigrationConfigOpsEvents(t, path)
	if len(events) != 2 || events[0].Actor != "env-admin" || events[1].Actor != "env-admin" {
		t.Fatalf("fallback actor events = %+v", events)
	}

	t.Setenv("QAQ_ACTOR", "   ")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--mode", "dual"}); err == nil || !strings.Contains(err.Error(), "--actor is required") {
		t.Fatalf("switch without actor error = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("switch without actor modified the config")
	}
	if got := readMigrationConfigOpsEvents(t, path); len(got) != len(events) {
		t.Fatalf("switch without actor appended audit events: %+v", got)
	}
}

func TestMigrationConfigRequestedAuditFailureDoesNotChangeConfig(t *testing.T) {
	path := copyMigrationConfig(t)
	rejectMigrationConfigOpsAudit(t, path, "")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--mode", "new", "--actor", "operator"}); err == nil {
		t.Fatal("switch succeeded without a requested audit event")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("requested audit failure modified the config")
	}
	if events := readMigrationConfigOpsEvents(t, path); len(events) != 0 {
		t.Fatalf("requested audit failure appended events: %+v", events)
	}
}

func TestMigrationConfigValidationFailureIsAudited(t *testing.T) {
	path := copyMigrationConfig(t)
	if err := migrationflag.UpdateFile(path, "internal", "project-example", "project:project-example", migrationflag.ModeLegacy); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--project", "project-example", "--mode", "new", "--actor", "operator"}); err == nil {
		t.Fatal("shadowed switch succeeded")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("failed switch modified the config")
	}
	events := readMigrationConfigOpsEvents(t, path)
	if len(events) != 2 || events[0].Event != "config.migration_change_requested" || events[1].Event != "config.migration_change_failed" {
		t.Fatalf("failed switch audit = %+v", events)
	}
	if events[1].Details["phase"] != "config_update" || events[1].Details["error"] == nil {
		t.Fatalf("failed switch details = %+v", events[1].Details)
	}
	if err := store.VerifyChain(context.Background(), migrationConfigDatabase(t, path), store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
}

func TestMigrationConfigAppliedAuditFailureRecordsFailed(t *testing.T) {
	path := copyMigrationConfig(t)
	rejectMigrationConfigOpsAudit(t, path, "config.migration_change_applied")
	if _, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--mode", "new", "--actor", "operator"}); err == nil {
		t.Fatal("switch succeeded without an applied audit event")
	}
	deployment, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := deployment.Migration.Resolve("internal", "", ""); got != migrationflag.ModeNew {
		t.Fatalf("mode after applied audit failure = %q, want new", got)
	}
	events := readMigrationConfigOpsEvents(t, path)
	if len(events) != 2 || events[0].Event != "config.migration_change_requested" || events[1].Event != "config.migration_change_failed" {
		t.Fatalf("applied audit failure events = %+v", events)
	}
	if events[1].Details["phase"] != "applied_audit" {
		t.Fatalf("applied audit failure details = %+v", events[1].Details)
	}
	if err := store.VerifyChain(context.Background(), migrationConfigDatabase(t, path), store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
}

func migrationConfigDatabase(t *testing.T, path string) *store.DB {
	t.Helper()
	deployment, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	database, err := store.OpenRO(deployment.Storage.Path, deployment.Storage.BusyTimeoutMS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func readMigrationConfigOpsEvents(t *testing.T, path string) []store.OpsAuditEvent {
	t.Helper()
	database := migrationConfigDatabase(t, path)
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

func rejectMigrationConfigOpsAudit(t *testing.T, path, event string) {
	t.Helper()
	deployment, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	database, err := store.OpenRW(deployment.Storage.Path, deployment.Storage.BusyTimeoutMS)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	condition := ""
	if event != "" {
		condition = ` AND json_extract(NEW.payload, '$.event')='` + event + `'`
	}
	trigger := `CREATE TRIGGER reject_config_ops_audit BEFORE INSERT ON events
		WHEN NEW.tenant_id='qaq-ops'` + condition + ` BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`
	if _, err := database.RW().Exec(trigger); err != nil {
		t.Fatal(err)
	}
}
