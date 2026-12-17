package observability

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileSize(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "database.db")
	writeStorageFixtureFile(t, path, 37)

	got, err := FileSize(path)
	if err != nil {
		t.Fatalf("FileSize: %v", err)
	}
	if got != 37 {
		t.Fatalf("FileSize = %d, want 37", got)
	}
	got, err = FileSize(filepath.Join(root, "missing.db"))
	if err != nil || got != 0 {
		t.Fatalf("missing FileSize = %d, %v; want 0, nil", got, err)
	}
	if _, err := FileSize(root); err == nil {
		t.Fatal("FileSize accepted a directory")
	}
	if _, err := FileSize("bad\x00path"); err == nil {
		t.Fatal("FileSize did not return an invalid-path error")
	}
}

func TestDirectorySizeRepeatedSamplingAndMissingRoots(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first.bin")
	second := filepath.Join(root, "nested", "second.bin")
	writeStorageFixtureFile(t, first, 11)
	writeStorageFixtureFile(t, second, 17)

	for iteration := 0; iteration < 2; iteration++ {
		got, err := DirectorySize(root)
		if err != nil {
			t.Fatalf("DirectorySize iteration %d: %v", iteration, err)
		}
		if got != 28 {
			t.Fatalf("DirectorySize iteration %d = %d, want 28", iteration, got)
		}
	}
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	got, err := DirectorySize(root)
	if err != nil || got != 17 {
		t.Fatalf("DirectorySize after removal = %d, %v; want 17, nil", got, err)
	}
	got, err = DirectorySize(filepath.Join(root, "missing"))
	if err != nil || got != 0 {
		t.Fatalf("missing DirectorySize = %d, %v; want 0, nil", got, err)
	}
	if _, err := DirectorySize(second); err == nil {
		t.Fatal("DirectorySize accepted a regular file")
	}
}

func TestDirectorySizeDoesNotFollowSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeStorageFixtureFile(t, filepath.Join(root, "kept.bin"), 5)
	writeStorageFixtureFile(t, filepath.Join(outside, "outside.bin"), 1000)

	t.Run("nested symlink", func(t *testing.T) {
		link := filepath.Join(root, "outside-link")
		if err := os.Symlink(outside, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		got, err := DirectorySize(root)
		if err != nil {
			t.Fatal(err)
		}
		if got != 5 {
			t.Fatalf("DirectorySize followed symlink: got %d, want 5", got)
		}
	})

	t.Run("symlink root", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "root-link")
		if err := os.Symlink(root, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		got, err := DirectorySize(link)
		if err != nil || got != 0 {
			t.Fatalf("DirectorySize(symlink root) = %d, %v; want 0, nil", got, err)
		}
	})
}

func TestSampleStorageSetsFixedComponents(t *testing.T) {
	root := t.TempDir()
	databasePath := filepath.Join(root, "database.db")
	snapshotRoot := filepath.Join(root, "snapshots")
	uploadRoot := filepath.Join(root, "uploads")
	writeStorageFixtureFile(t, databasePath, 13)
	writeStorageFixtureFile(t, databasePath+"-wal", 7)
	writeStorageFixtureFile(t, filepath.Join(snapshotRoot, "one.bin"), 17)
	writeStorageFixtureFile(t, filepath.Join(snapshotRoot, "nested", "two.bin"), 19)
	writeStorageFixtureFile(t, filepath.Join(uploadRoot, "upload.bin"), 23)

	telemetry, err := New(Config{TraceJSONL: filepath.Join(root, "traces.jsonl"), ServiceName: "qaqd"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	if err := telemetry.SampleStorage(databasePath, snapshotRoot, uploadRoot); err != nil {
		t.Fatalf("SampleStorage: %v", err)
	}

	metrics := scrapeMetrics(t, telemetry)
	for _, sample := range []string{
		`qaq_storage_bytes{component="sqlite",service="qaqd"} 13`,
		`qaq_storage_bytes{component="wal",service="qaqd"} 7`,
		`qaq_storage_bytes{component="artifacts",service="qaqd"} 36`,
		`qaq_storage_bytes{component="uploads",service="qaqd"} 23`,
		`qaq_sqlite_wal_bytes{service="qaqd"} 7`,
	} {
		if !strings.Contains(metrics, sample) {
			t.Fatalf("metric sample %s is missing", sample)
		}
	}
	if strings.Contains(metrics, databasePath) || strings.Contains(metrics, snapshotRoot) || strings.Contains(metrics, uploadRoot) {
		t.Fatal("storage paths leaked into metrics")
	}
	if got := strings.Count(metrics, "qaq_storage_bytes{"); got != 4 {
		t.Fatalf("storage series count = %d, want 4", got)
	}

	if err := telemetry.SampleStorage(
		filepath.Join(root, "missing.db"),
		filepath.Join(root, "missing-snapshots"),
		filepath.Join(root, "missing-uploads"),
	); err != nil {
		t.Fatalf("SampleStorage missing paths: %v", err)
	}
	metrics = scrapeMetrics(t, telemetry)
	for _, component := range []string{"sqlite", "wal", "artifacts", "uploads"} {
		sample := `qaq_storage_bytes{component="` + component + `",service="qaqd"} 0`
		if !strings.Contains(metrics, sample) {
			t.Fatalf("missing-path gauge %s is missing", sample)
		}
	}
	if !strings.Contains(metrics, `qaq_sqlite_wal_bytes{service="qaqd"} 0`) {
		t.Fatal("missing-path WAL gauge was not reset")
	}
}

func TestSampleStorageReturnsErrorsAndNilTelemetryIsNoop(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "not-a-directory")
	writeStorageFixtureFile(t, file, 1)
	telemetry, err := New(Config{TraceJSONL: filepath.Join(root, "traces.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	if err := telemetry.SampleStorage(filepath.Join(root, "missing.db"), file, ""); err == nil {
		t.Fatal("SampleStorage did not return directory error")
	}

	var nilTelemetry *Telemetry
	if err := nilTelemetry.SampleStorage("", "", ""); err != nil {
		t.Fatalf("nil telemetry SampleStorage: %v", err)
	}
}

func writeStorageFixtureFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
}
