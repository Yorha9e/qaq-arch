package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/backup"
	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestBackupCreateVerifyRestoreCLI(t *testing.T) {
	databasePath, database := newTestDatabase(t)
	appendTestEvent(t, database, "tenant-a", "actor-a", "backup-event")
	configPath := writeTestConfig(t, databasePath, "127.0.0.1:1", "127.0.0.1:1")
	deployment, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(deployment.Snapshot.Root, "tenant-a"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deployment.Snapshot.Root, "tenant-a", "v1.json"), []byte("snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deployment.Upload.Root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deployment.Upload.Root, "upload.bin"), []byte("upload"), 0o600); err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(t.TempDir(), "backup")
	created, err := execute([]string{"--config", configPath, "backup", "create", "--output", backupDir, "--mode", "online"})
	if err != nil {
		t.Fatalf("backup create: %v", err)
	}
	createdReport, ok := created.(backup.Report)
	if !ok || createdReport.SchemaVersion == "" || createdReport.DatabaseSHA256 == "" {
		t.Fatalf("backup create report = %#v", created)
	}
	verified, err := execute([]string{"backup", "verify", "--backup", backupDir})
	if err != nil {
		t.Fatalf("backup verify: %v", err)
	}
	if verified == nil {
		t.Fatal("backup verify returned nil")
	}
	restoreRoot := t.TempDir()
	restoredDB := filepath.Join(restoreRoot, "qaq.db")
	restoredSnapshots := filepath.Join(restoreRoot, "snapshots")
	restoredUploads := filepath.Join(restoreRoot, "uploads")
	restored, err := execute([]string{
		"backup", "restore",
		"--backup", backupDir,
		"--database", restoredDB,
		"--snapshot-root", restoredSnapshots,
		"--upload-root", restoredUploads,
	})
	if err != nil {
		t.Fatalf("backup restore: %v", err)
	}
	if restored == nil {
		t.Fatal("backup restore returned nil")
	}
	if _, err := os.Stat(restoredDB); err != nil {
		t.Fatal(err)
	}
	restoredDatabase, err := store.OpenRO(restoredDB, 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restoredDatabase.Close() }()
	var eventCount int
	if err := restoredDatabase.RO().QueryRow(`SELECT COUNT(*) FROM events WHERE tenant_id='tenant-a'`).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	if eventCount != 1 {
		t.Fatalf("restored event count = %d, want 1", eventCount)
	}
	if _, err := os.Stat(filepath.Join(restoredSnapshots, "tenant-a", "v1.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(restoredUploads, "upload.bin")); err != nil {
		t.Fatal(err)
	}
}

func TestBackupOfflineRequiresConfirmation(t *testing.T) {
	_, err := execute([]string{"backup", "create", "--output", t.TempDir(), "--mode", "offline"})
	var apiErr *apierr.Error
	if !errors.As(err, &apiErr) || apiErr.Code != apierr.CodeBadRequest {
		t.Fatalf("offline backup without confirmation error = %v", err)
	}
}

func TestBackupRestoreRejectsOverwriteByDefault(t *testing.T) {
	databasePath, _ := newTestDatabase(t)
	configPath := writeTestConfig(t, databasePath, "127.0.0.1:1", "127.0.0.1:1")
	deployment, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deployment.Snapshot.Root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deployment.Upload.Root, 0o700); err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := execute([]string{"--config", configPath, "backup", "create", "--output", backupDir}); err != nil {
		t.Fatal(err)
	}
	restoreRoot := t.TempDir()
	restoredDB := filepath.Join(restoreRoot, "qaq.db")
	if err := os.WriteFile(restoredDB, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = execute([]string{
		"backup", "restore",
		"--backup", backupDir,
		"--database", restoredDB,
		"--snapshot-root", filepath.Join(restoreRoot, "snapshots"),
		"--upload-root", filepath.Join(restoreRoot, "uploads"),
	})
	var apiErr *apierr.Error
	if !errors.As(err, &apiErr) || apiErr.Code != apierr.CodeConflict {
		t.Fatalf("restore overwrite error = %v, want conflict", err)
	}
	content, err := os.ReadFile(restoredDB)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "existing" {
		t.Fatalf("existing database changed: %q", content)
	}
	_, err = execute([]string{
		"backup", "restore",
		"--backup", backupDir,
		"--database", restoredDB,
		"--snapshot-root", filepath.Join(restoreRoot, "snapshots"),
		"--upload-root", filepath.Join(restoreRoot, "uploads"),
		"--force",
	})
	if !errors.As(err, &apiErr) || apiErr.Code != apierr.CodeBadRequest {
		t.Fatalf("force restore without confirmation error = %v, want bad request", err)
	}
	if _, err := execute([]string{
		"backup", "restore",
		"--backup", backupDir,
		"--database", restoredDB,
		"--snapshot-root", filepath.Join(restoreRoot, "snapshots"),
		"--upload-root", filepath.Join(restoreRoot, "uploads"),
		"--force", "--confirm-stopped",
	}); err != nil {
		t.Fatalf("force restore with confirmation: %v", err)
	}
}
