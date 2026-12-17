package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/migrationflag"
)

func copyMigrationConfig(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "deploy", "config.example.toml"))
	if err != nil {
		t.Fatal(err)
	}
	databasePath, _ := newTestDatabase(t)
	t.Setenv("QAQ_ACTOR", "migration-test")
	content := strings.Replace(string(data), `path = "./var/qaq.db"`, `path = "`+filepath.ToSlash(databasePath)+`"`, 1)
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMigrationModeSwitchAndRollback(t *testing.T) {
	path := copyMigrationConfig(t)
	response, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--project", "project-example", "--mode", "new"})
	if err != nil {
		t.Fatal(err)
	}
	if !response.OK || response.Mode != "new" {
		t.Fatalf("response = %+v", response)
	}
	deployment, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := deployment.Migration.Resolve("internal", "project-example", ""); got != migrationflag.ModeNew {
		t.Fatalf("mode = %q, want new", got)
	}
	if _, err := runMigrationModeRollback(path, []string{"--tenant", "internal", "--project", "project-example", "--mode", "dual"}); err != nil {
		t.Fatal(err)
	}
	deployment, err = config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := deployment.Migration.Resolve("internal", "project-example", ""); got != migrationflag.ModeDual {
		t.Fatalf("mode = %q, want dual", got)
	}
}

func TestMigrationSwitchCommandDispatch(t *testing.T) {
	path := copyMigrationConfig(t)
	result, err := execute([]string{"--config", path, "migration", "switch", "--tenant", "internal", "--mode", "new"})
	if err != nil {
		t.Fatal(err)
	}
	response, ok := result.(migrationModeResponse)
	if !ok || !response.OK || response.Mode != "new" {
		t.Fatalf("response = %#v", result)
	}
}

func TestMigrationSwitchRejectsShadowedMode(t *testing.T) {
	path := copyMigrationConfig(t)
	if err := migrationflag.UpdateFile(path, "internal", "project-example", "project:project-example", migrationflag.ModeLegacy); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--project", "project-example", "--mode", "new"}); err == nil {
		t.Fatal("switch succeeded despite a more specific legacy override")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("failed switch modified the config file")
	}
}

func TestMigrationSwitchIgnoresUnrelatedScopeOverride(t *testing.T) {
	path := copyMigrationConfig(t)
	if err := migrationflag.UpdateFile(path, "internal", "project-other", "project:project-other", migrationflag.ModeLegacy); err != nil {
		t.Fatal(err)
	}
	if _, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--project", "project-example", "--mode", "new"}); err != nil {
		t.Fatalf("unrelated scope blocked project switch: %v", err)
	}
}

func TestMigrationScopeCannotDowngradeProjectMode(t *testing.T) {
	path := copyMigrationConfig(t)
	if _, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--project", "project-example", "--mode", "new"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--scope", "project:project-example", "--mode", "legacy"}); err == nil {
		t.Fatal("scope switch downgraded a new project")
	}
}

func TestMigrationClearRemovesOverride(t *testing.T) {
	path := copyMigrationConfig(t)
	if err := migrationflag.UpdateFile(path, "internal", "project-example", "", migrationflag.ModeNew); err != nil {
		t.Fatal(err)
	}
	response, err := runMigrationModeClear(path, []string{"--tenant", "internal", "--project", "project-example"})
	if err != nil {
		t.Fatal(err)
	}
	if !response.OK || response.Action != "clear" {
		t.Fatalf("response = %+v", response)
	}
	deployment, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := deployment.Migration.Resolve("internal", "project-example", ""); got != migrationflag.ModeDual {
		t.Fatalf("mode after clear = %q, want tenant default dual", got)
	}
}

func TestMigrationSwitchMissingStorageDatabaseDoesNotCreateFile(t *testing.T) {
	path := copyMigrationConfig(t)
	missingPath := filepath.Join(t.TempDir(), "missing.db")
	setMigrationConfigStoragePath(t, path, missingPath)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = runMigrationModeSwitch(path, []string{"--tenant", "internal", "--mode", "new"})
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("switch error = %v, want missing database error", err)
	}
	if _, statErr := os.Stat(missingPath); !os.IsNotExist(statErr) {
		t.Fatalf("switch created missing storage database: %v", statErr)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("failed switch modified the config file")
	}
}

func TestMigrationSwitchEmptyStorageDatabaseFailsWithoutInitializingIt(t *testing.T) {
	path := copyMigrationConfig(t)
	emptyPath := filepath.Join(t.TempDir(), "empty.db")
	if err := os.WriteFile(emptyPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	setMigrationConfigStoragePath(t, path, emptyPath)
	_, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--mode", "new"})
	if err == nil || !strings.Contains(err.Error(), "no events table") {
		t.Fatalf("switch error = %v, want missing events table error", err)
	}
	info, err := os.Stat(emptyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 0 {
		t.Fatalf("empty storage database was initialized: size=%d", info.Size())
	}
}

func setMigrationConfigStoragePath(t *testing.T, path, storagePath string) {
	t.Helper()
	deployment, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.ToSlash(deployment.Storage.Path)
	if !strings.Contains(string(data), oldPath) {
		t.Fatalf("config does not contain storage path %q", oldPath)
	}
	content := strings.Replace(string(data), oldPath, filepath.ToSlash(storagePath), 1)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationContractPlanRequiresNewMode(t *testing.T) {
	path := copyMigrationConfig(t)
	if _, err := runMigrationContractPlan(path, []string{"--tenant", "internal"}); err == nil {
		t.Fatal("contract plan accepted non-new mode")
	}
	if _, err := runMigrationModeSwitch(path, []string{"--tenant", "internal", "--mode", "new"}); err != nil {
		t.Fatal(err)
	}
	plan, err := runMigrationContractPlan(path, []string{"--tenant", "internal"})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.RequiresApproval || len(plan.Steps) == 0 {
		t.Fatalf("plan = %+v", plan)
	}
}
