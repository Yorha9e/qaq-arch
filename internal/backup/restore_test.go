package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestRestoreProtectsExistingTargetsAndForcePreservesUnrelatedFiles(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, created := createTestBundle(t, fixture, modeOnline)
	targetRoot := t.TempDir()
	databasePath := filepath.Join(targetRoot, "restored", "qaq.db")
	snapshotRoot := filepath.Join(targetRoot, "snapshots")
	uploadRoot := filepath.Join(targetRoot, "uploads")
	writeTestFile(t, databasePath, []byte("old database"))
	writeTestFile(t, filepath.Join(snapshotRoot, "keep.txt"), []byte("snapshot keep"))
	writeTestFile(t, filepath.Join(snapshotRoot, "tenant-a", "index-v1.json"), []byte("old snapshot"))
	writeTestFile(t, filepath.Join(uploadRoot, "keep.txt"), []byte("upload keep"))
	writeTestFile(t, databasePath+"-wal", []byte("stale wal"))
	writeTestFile(t, databasePath+"-shm", []byte("stale shm"))

	opts := RestoreOptions{
		BackupDir:    bundleDir,
		DatabasePath: databasePath,
		SnapshotRoot: snapshotRoot,
		UploadRoot:   uploadRoot,
	}
	if _, err := Restore(context.Background(), opts); err == nil {
		t.Fatal("Restore overwrote existing targets without Force")
	}
	assertTestFile(t, databasePath, []byte("old database"))
	assertTestFile(t, filepath.Join(snapshotRoot, "keep.txt"), []byte("snapshot keep"))
	assertTestFile(t, filepath.Join(uploadRoot, "keep.txt"), []byte("upload keep"))

	opts.Force = true
	if _, err := Restore(context.Background(), opts); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("restore over existing database without confirmation error = %v", err)
	}
	assertTestFile(t, databasePath+"-wal", []byte("stale wal"))
	assertTestFile(t, databasePath+"-shm", []byte("stale shm"))
	opts.ConfirmStopped = true
	report, err := Restore(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.DatabaseSHA256 != created.DatabaseSHA256 || report.FileCount != created.FileCount ||
		report.ActiveSnapshots != created.ActiveSnapshots {
		t.Fatalf("restore report = %+v, created = %+v", report, created)
	}
	assertTestFile(t, filepath.Join(snapshotRoot, "tenant-a", "index-v1.json"), fixture.snapshotBytes)
	assertTestFile(t, filepath.Join(uploadRoot, "tenant-a", "upload-1", filepath.Base(fixture.uploadPath)), fixture.uploadBytes)
	assertTestFile(t, filepath.Join(snapshotRoot, "keep.txt"), []byte("snapshot keep"))
	assertTestFile(t, filepath.Join(uploadRoot, "keep.txt"), []byte("upload keep"))
	assertTestPathAbsent(t, databasePath+"-wal")
	assertTestPathAbsent(t, databasePath+"-shm")

	db, err := store.OpenRO(databasePath, 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	active, err := store.GetActiveSnapshot(context.Background(), db, "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	if active.IndexVersion != fixture.snapshot.IndexVersion || active.FactSeq != fixture.snapshot.FactSeq {
		t.Fatalf("restored active snapshot = %+v", active)
	}
}

func TestRestoreToEmptyTargetsMakesActivePointerReadable(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, _ := createTestBundle(t, fixture, modeOnline)
	targetRoot := t.TempDir()
	databasePath := filepath.Join(targetRoot, "db", "qaq.db")
	snapshotRoot := filepath.Join(targetRoot, "snapshots")
	uploadRoot := filepath.Join(targetRoot, "uploads")
	report, err := Restore(context.Background(), RestoreOptions{
		BackupDir:    bundleDir,
		DatabasePath: databasePath,
		SnapshotRoot: snapshotRoot,
		UploadRoot:   uploadRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.OutputDir != bundleDir || report.ActiveSnapshots != 1 {
		t.Fatalf("report = %+v", report)
	}
	assertTestFile(t, filepath.Join(snapshotRoot, "tenant-a", "index-v1.json"), fixture.snapshotBytes)
	assertTestFile(t, filepath.Join(uploadRoot, "tenant-a", "upload-1", filepath.Base(fixture.uploadPath)), fixture.uploadBytes)

	db, err := store.OpenRO(databasePath, 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var journalMode string
	if err := db.RO().Get(&journalMode, `PRAGMA journal_mode`); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("restored journal_mode = %q, want wal", journalMode)
	}
	active, err := store.GetActiveSnapshot(context.Background(), db, fixture.snapshot.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	if active.IndexVersion != fixture.snapshot.IndexVersion || active.Checksum != fixture.snapshot.Checksum {
		t.Fatalf("active = %+v, want %+v", active, fixture.snapshot)
	}
	list, err := store.ListActiveSnapshots(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("active list = %+v", list)
	}
	if _, err := Verify(context.Background(), bundleDir); err != nil {
		t.Fatalf("restore modified source bundle: %v", err)
	}
}

func TestRestoreRefusesNonEmptyRootWithoutDatabase(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, _ := createTestBundle(t, fixture, modeOnline)
	targetRoot := t.TempDir()
	snapshotRoot := filepath.Join(targetRoot, "snapshots")
	uploadRoot := filepath.Join(targetRoot, "uploads")
	keep := filepath.Join(snapshotRoot, "keep.txt")
	writeTestFile(t, keep, []byte("keep"))
	databasePath := filepath.Join(targetRoot, "qaq.db")
	if _, err := Restore(context.Background(), RestoreOptions{
		BackupDir:    bundleDir,
		DatabasePath: databasePath,
		SnapshotRoot: snapshotRoot,
		UploadRoot:   uploadRoot,
	}); err == nil {
		t.Fatal("Restore accepted a non-empty snapshot root without Force")
	}
	assertTestFile(t, keep, []byte("keep"))
	assertTestPathAbsent(t, databasePath)
}

func TestRestoreRejectsSymlinkTargetEscape(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, _ := createTestBundle(t, fixture, modeOnline)
	targetRoot := t.TempDir()
	snapshotRoot := filepath.Join(targetRoot, "snapshots")
	outside := t.TempDir()
	if err := os.MkdirAll(snapshotRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(snapshotRoot, "tenant-a")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err := Restore(context.Background(), RestoreOptions{
		BackupDir:    bundleDir,
		DatabasePath: filepath.Join(targetRoot, "qaq.db"),
		SnapshotRoot: snapshotRoot,
		UploadRoot:   filepath.Join(targetRoot, "uploads"),
		Force:        true,
	})
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("Restore with symlink target error = %v", err)
	}
	assertTestPathAbsent(t, filepath.Join(outside, "index-v1.json"))
}
