package migrationflag

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateFileSetsProjectModeAtomically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `schema_version = "1"
[migration]
default_mode = "legacy"
tenant_modes = { internal = "dual" }
project_modes = {} # rollout table
scope_modes = {}

[legacy_sync]
enabled = true
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateFile(path, "internal", "project-example", "", ModeNew); err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(updated)
	if !strings.Contains(text, `project_modes = { "internal/project-example" = "new" }`) {
		t.Fatalf("project mode not updated: %s", text)
	}
	if !strings.Contains(text, "[legacy_sync]\nenabled = true") {
		t.Fatalf("unrelated section changed: %s", text)
	}
	if err := ClearFile(path, "internal", "project-example", ""); err != nil {
		t.Fatal(err)
	}
	cleared, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cleared), "internal/project-example") {
		t.Fatalf("project override not cleared: %s", cleared)
	}
}

func TestUpdateFileRejectsMissingSection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("schema_version = \"1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateFile(path, "internal", "", "", ModeNew); err == nil {
		t.Fatal("missing migration section was accepted")
	}
}
