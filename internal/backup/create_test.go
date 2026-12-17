package backup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestCreateOnlineAndVerify(t *testing.T) {
	fixture := newTestFixture(t)
	output, report := createTestBundle(t, fixture, modeOnline)

	if report.SchemaVersion != schemaVersion || report.Mode != modeOnline {
		t.Fatalf("report = %+v", report)
	}
	if report.OutputDir != output || report.FileCount != 2 || report.ActiveSnapshots != 1 {
		t.Fatalf("report = %+v", report)
	}
	if report.DatabaseSHA256 == "" || report.TotalBytes <= 0 {
		t.Fatalf("report = %+v", report)
	}
	verified, err := Verify(context.Background(), output)
	if err != nil {
		t.Fatal(err)
	}
	if verified.DatabaseSHA256 != report.DatabaseSHA256 || verified.FileCount != report.FileCount ||
		verified.TotalBytes != report.TotalBytes || verified.ActiveSnapshots != report.ActiveSnapshots {
		t.Fatalf("verified = %+v, created = %+v", verified, report)
	}

	manifest := loadTestManifest(t, output)
	if manifest.Database.Path != databaseFileName || len(manifest.Files) != 2 || len(manifest.ActiveSnapshots) != 1 {
		t.Fatalf("manifest = %+v", manifest)
	}
	if manifest.ActiveSnapshots[0].ArtifactPath != "snapshots/tenant-a/index-v1.json" {
		t.Fatalf("active artifact path = %q", manifest.ActiveSnapshots[0].ArtifactPath)
	}
	assertTestFile(t, filepath.Join(output, "snapshots", "tenant-a", "index-v1.json"), fixture.snapshotBytes)
	assertTestFile(t, filepath.Join(output, "uploads", "tenant-a", "upload-1", filepath.Base(fixture.uploadPath)), fixture.uploadBytes)
	assertTestPathAbsent(t, filepath.Join(output, databaseFileName+"-wal"))

	if _, err := fixture.db.RW().ExecContext(context.Background(), `INSERT INTO projects(id, tenant_id, name, scope)
		VALUES('after-backup', 'tenant-a', 'After backup', 'global')`); err != nil {
		t.Fatalf("source database is not usable after online backup: %v", err)
	}
}

func TestCreateOfflineRequiresConfirmationAndCheckpoints(t *testing.T) {
	fixture := newTestFixture(t)
	output := filepath.Join(filepath.Dir(fixture.databasePath), "offline-bundle")
	_, err := Create(context.Background(), CreateOptions{
		DatabasePath: fixture.databasePath,
		SnapshotRoot: fixture.snapshotRoot,
		UploadRoot:   fixture.uploadRoot,
		OutputDir:    output,
		Mode:         modeOffline,
	})
	if err == nil || !strings.Contains(err.Error(), "ConfirmStopped") {
		t.Fatalf("offline create without confirmation error = %v", err)
	}
	assertTestPathAbsent(t, output)

	if _, err := fixture.db.RW().ExecContext(context.Background(), `INSERT INTO projects(id, tenant_id, name, scope)
		VALUES('offline-row', 'tenant-a', 'Offline row', 'global')`); err != nil {
		t.Fatal(err)
	}
	report, err := Create(context.Background(), CreateOptions{
		DatabasePath:   fixture.databasePath,
		SnapshotRoot:   fixture.snapshotRoot,
		UploadRoot:     fixture.uploadRoot,
		OutputDir:      output,
		Mode:           modeOffline,
		ConfirmStopped: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Mode != modeOffline {
		t.Fatalf("report = %+v", report)
	}
	if _, err := Verify(context.Background(), output); err != nil {
		t.Fatal(err)
	}
	assertTestPathAbsent(t, filepath.Join(output, databaseFileName+"-wal"))

	db, err := store.OpenRO(filepath.Join(output, databaseFileName), 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var count int
	if err := db.RO().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM projects WHERE id='offline-row'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("offline row count = %d, want 1", count)
	}
	if info, err := os.Stat(fixture.databasePath + "-wal"); err == nil && info.Size() != 0 {
		t.Fatalf("source WAL size = %d, want 0 after checkpoint", info.Size())
	}
}

func TestCreateOutputDirectoryRulesAndFailureCleanup(t *testing.T) {
	t.Run("non-empty output is preserved", func(t *testing.T) {
		fixture := newTestFixture(t)
		output := filepath.Join(filepath.Dir(fixture.databasePath), "non-empty")
		if err := os.Mkdir(output, 0o700); err != nil {
			t.Fatal(err)
		}
		keep := filepath.Join(output, "keep.txt")
		writeTestFile(t, keep, []byte("keep"))
		_, err := Create(context.Background(), CreateOptions{
			DatabasePath: fixture.databasePath,
			SnapshotRoot: fixture.snapshotRoot,
			UploadRoot:   fixture.uploadRoot,
			OutputDir:    output,
			Mode:         modeOnline,
		})
		if err == nil {
			t.Fatal("Create accepted non-empty output")
		}
		assertTestFile(t, keep, []byte("keep"))
	})

	t.Run("existing empty output is accepted", func(t *testing.T) {
		fixture := newTestFixture(t)
		output := filepath.Join(filepath.Dir(fixture.databasePath), "empty-output")
		if err := os.Mkdir(output, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := Create(context.Background(), CreateOptions{
			DatabasePath: fixture.databasePath,
			SnapshotRoot: fixture.snapshotRoot,
			UploadRoot:   fixture.uploadRoot,
			OutputDir:    output,
			Mode:         modeOnline,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := Verify(context.Background(), output); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("failure removes staging and keeps empty output", func(t *testing.T) {
		fixture := newTestFixture(t)
		if err := os.Remove(fixture.snapshotPath); err != nil {
			t.Fatal(err)
		}
		output := filepath.Join(filepath.Dir(fixture.databasePath), "failed-output")
		if err := os.Mkdir(output, 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := Create(context.Background(), CreateOptions{
			DatabasePath: fixture.databasePath,
			SnapshotRoot: fixture.snapshotRoot,
			UploadRoot:   fixture.uploadRoot,
			OutputDir:    output,
			Mode:         modeOnline,
		})
		if err == nil {
			t.Fatal("Create succeeded with a missing active artifact")
		}
		entries, err := os.ReadDir(output)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("failed output contains %d entries", len(entries))
		}
		parentEntries, err := os.ReadDir(filepath.Dir(output))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range parentEntries {
			if strings.HasPrefix(entry.Name(), ".failed-output.tmp-") {
				t.Fatalf("staging directory was not cleaned: %s", entry.Name())
			}
		}
	})
}

func TestCreateRejectsSourceSymlinkEscape(t *testing.T) {
	fixture := newTestFixture(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	writeTestFile(t, outside, []byte("outside"))
	link := filepath.Join(fixture.snapshotRoot, "escape.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err := Create(context.Background(), CreateOptions{
		DatabasePath: fixture.databasePath,
		SnapshotRoot: fixture.snapshotRoot,
		UploadRoot:   fixture.uploadRoot,
		OutputDir:    filepath.Join(filepath.Dir(fixture.databasePath), "symlink-bundle"),
		Mode:         modeOnline,
	})
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("Create with source symlink error = %v", err)
	}
}

func TestOnlineCreateWithConcurrentWrites(t *testing.T) {
	fixture := newTestFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ready := make(chan struct{})
	stop := make(chan struct{})
	writerDone := make(chan error, 1)
	go func() {
		first := true
		for index := 0; ; index++ {
			select {
			case <-stop:
				writerDone <- nil
				return
			default:
			}
			_, err := fixture.db.RW().ExecContext(ctx, `INSERT INTO projects(id, tenant_id, name, scope)
				VALUES(?, 'tenant-a', ?, 'global')`, fmt.Sprintf("concurrent-%d", index), fmt.Sprintf("row-%d", index))
			if err != nil {
				writerDone <- err
				return
			}
			if first {
				close(ready)
				first = false
			}
		}
	}()
	select {
	case <-ready:
	case err := <-writerDone:
		t.Fatalf("writer failed before backup: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	output := filepath.Join(filepath.Dir(fixture.databasePath), "concurrent-bundle")
	_, createErr := Create(ctx, CreateOptions{
		DatabasePath: fixture.databasePath,
		SnapshotRoot: fixture.snapshotRoot,
		UploadRoot:   fixture.uploadRoot,
		OutputDir:    output,
		Mode:         modeOnline,
	})
	close(stop)
	writerErr := <-writerDone
	if createErr != nil {
		t.Fatalf("online Create with concurrent writer: %v", createErr)
	}
	if writerErr != nil {
		t.Fatalf("concurrent writer: %v", writerErr)
	}
	if _, err := Verify(context.Background(), output); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenRO(filepath.Join(output, databaseFileName), 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var count int
	if err := db.RO().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM projects`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count < 2 {
		t.Fatalf("backup project count = %d, want at least 2", count)
	}
}

func TestCreateRejectsInvalidMode(t *testing.T) {
	fixture := newTestFixture(t)
	_, err := Create(context.Background(), CreateOptions{
		DatabasePath: fixture.databasePath,
		SnapshotRoot: fixture.snapshotRoot,
		UploadRoot:   fixture.uploadRoot,
		OutputDir:    filepath.Join(filepath.Dir(fixture.databasePath), "invalid-mode"),
		Mode:         "sometimes",
	})
	if err == nil {
		t.Fatal("Create accepted invalid mode")
	}
}
