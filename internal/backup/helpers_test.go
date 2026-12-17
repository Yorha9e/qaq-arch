package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/store"
)

type testFixture struct {
	db            *store.DB
	databasePath  string
	snapshotRoot  string
	uploadRoot    string
	snapshotPath  string
	uploadPath    string
	snapshotBytes []byte
	uploadBytes   []byte
	snapshot      store.SnapshotManifest
}

func newTestFixture(t *testing.T) *testFixture {
	t.Helper()
	root := t.TempDir()
	fixture := &testFixture{
		databasePath: filepath.Join(root, "qaq.db"),
		snapshotRoot: filepath.Join(root, "snapshots"),
		uploadRoot:   filepath.Join(root, "uploads"),
	}
	if err := os.MkdirAll(fixture.snapshotRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fixture.uploadRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenRW(fixture.databasePath, 5000)
	if err != nil {
		t.Fatal(err)
	}
	fixture.db = db
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RW().ExecContext(context.Background(), `INSERT INTO projects(id, tenant_id, name, scope)
		VALUES('project-1', 'tenant-a', 'Backup project', 'project:project-1')`); err != nil {
		t.Fatal(err)
	}

	fixture.snapshotBytes = []byte(`{"schema_version":"1","items":[],"documents":[]}`)
	fixture.snapshotPath = filepath.Join(fixture.snapshotRoot, "tenant-a", "index-v1.json")
	writeTestFile(t, fixture.snapshotPath, fixture.snapshotBytes)
	fixture.uploadBytes = []byte("# uploaded artifact\n")
	fixture.uploadPath = filepath.Join(fixture.uploadRoot, "tenant-a", "upload-1", ".upload-artifact-1")
	writeTestFile(t, fixture.uploadPath, fixture.uploadBytes)
	fixture.snapshot = store.SnapshotManifest{
		TenantID:       "tenant-a",
		IndexVersion:   "index-v1",
		FactSeq:        1,
		SchemaVersion:  "1",
		Checksum:       sha256Hex(fixture.snapshotBytes),
		ArtifactURI:    fixture.snapshotPath,
		CreatedAt:      time.Now().UTC(),
		EmbeddingModel: "test-model",
		Dimension:      4,
	}
	if err := store.SaveSnapshotManifest(context.Background(), db, fixture.snapshot); err != nil {
		t.Fatal(err)
	}
	if err := store.SetActiveSnapshot(context.Background(), db, fixture.snapshot); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func createTestBundle(t *testing.T, fixture *testFixture, mode string) (string, Report) {
	t.Helper()
	output := filepath.Join(filepath.Dir(fixture.databasePath), "bundle-"+mode)
	report, err := Create(context.Background(), CreateOptions{
		DatabasePath:   fixture.databasePath,
		SnapshotRoot:   fixture.snapshotRoot,
		UploadRoot:     fixture.uploadRoot,
		OutputDir:      output,
		Mode:           mode,
		ConfirmStopped: mode == modeOffline,
	})
	if err != nil {
		t.Fatalf("Create(%s): %v", mode, err)
	}
	return output, report
}

func writeTestFile(t *testing.T, filename string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, filename string) []byte {
	t.Helper()
	data, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func loadTestManifest(t *testing.T, bundleDir string) backupManifest {
	t.Helper()
	manifest, err := loadManifest(bundleDir)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func saveTestManifest(t *testing.T, bundleDir string, manifest backupManifest) {
	t.Helper()
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(bundleDir, manifestFileName), append(data, '\n'))
}

func updateTestManifestDatabaseHash(t *testing.T, bundleDir string, manifest backupManifest) backupManifest {
	t.Helper()
	databasePath := filepath.Join(bundleDir, databaseFileName)
	info, err := os.Stat(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	manifest.Database.Size = info.Size()
	manifest.Database.SHA256 = sha256Hex(readTestFile(t, databasePath))
	manifest.TotalBytes = manifest.Database.Size
	for _, file := range manifest.Files {
		manifest.TotalBytes += file.Size
	}
	saveTestManifest(t, bundleDir, manifest)
	return manifest
}

func assertTestFile(t *testing.T, filename string, want []byte) {
	t.Helper()
	got := readTestFile(t, filename)
	if string(got) != string(want) {
		t.Fatalf("%s = %q, want %q", filename, got, want)
	}
}

func assertTestPathAbsent(t *testing.T, filename string) {
	t.Helper()
	if _, err := os.Lstat(filename); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be absent, stat error = %v", filename, err)
	}
}
