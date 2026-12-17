package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestVerifyRejectsArtifactChecksumTampering(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, _ := createTestBundle(t, fixture, modeOnline)
	filename := filepath.Join(bundleDir, "snapshots", "tenant-a", "index-v1.json")
	data := readTestFile(t, filename)
	data[0] ^= 0xff
	writeTestFile(t, filename, data)
	if _, err := Verify(context.Background(), bundleDir); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("Verify with tampered artifact error = %v", err)
	}
}

func TestVerifyRejectsDatabaseChecksumTampering(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, _ := createTestBundle(t, fixture, modeOnline)
	filename := filepath.Join(bundleDir, databaseFileName)
	data := readTestFile(t, filename)
	data[len(data)-1] ^= 0xff
	writeTestFile(t, filename, data)
	if _, err := Verify(context.Background(), bundleDir); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("Verify with tampered database error = %v", err)
	}
}

func TestVerifyRunsSQLiteIntegrityCheck(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, _ := createTestBundle(t, fixture, modeOnline)
	db, err := store.OpenRW(filepath.Join(bundleDir, databaseFileName), 5000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RW().ExecContext(context.Background(), `PRAGMA writable_schema=ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RW().ExecContext(context.Background(), `UPDATE sqlite_master
		SET sql='broken schema' WHERE type='table' AND name='entries'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	manifest := loadTestManifest(t, bundleDir)
	updateTestManifestDatabaseHash(t, bundleDir, manifest)
	if _, err := Verify(context.Background(), bundleDir); err == nil {
		t.Fatal("Verify accepted a corrupt SQLite schema")
	} else if !strings.Contains(err.Error(), "integrity") {
		t.Fatalf("test did not reach SQLite integrity validation: %v", err)
	}
}

func TestVerifyRejectsUnsafeManifestPaths(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*backupManifest)
	}{
		{
			name: "parent traversal",
			mutate: func(manifest *backupManifest) {
				manifest.Files[0].Path = "snapshots/../escape.json"
			},
		},
		{
			name: "absolute path",
			mutate: func(manifest *backupManifest) {
				manifest.Files[0].Path = "/escape.json"
			},
		},
		{
			name: "windows absolute path",
			mutate: func(manifest *backupManifest) {
				manifest.Files[0].Path = `C:\escape.json`
			},
		},
		{
			name: "backslash path",
			mutate: func(manifest *backupManifest) {
				manifest.Files[0].Path = `snapshots\..\escape.json`
			},
		},
		{
			name: "active artifact traversal",
			mutate: func(manifest *backupManifest) {
				manifest.ActiveSnapshots[0].ArtifactPath = "snapshots/../../escape.json"
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTestFixture(t)
			bundleDir, _ := createTestBundle(t, fixture, modeOnline)
			manifest := loadTestManifest(t, bundleDir)
			test.mutate(&manifest)
			saveTestManifest(t, bundleDir, manifest)
			if _, err := Verify(context.Background(), bundleDir); err == nil {
				t.Fatal("Verify accepted an unsafe manifest path")
			}
		})
	}
}

func TestVerifyRejectsSymlinkEscape(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, _ := createTestBundle(t, fixture, modeOnline)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	writeTestFile(t, outside, []byte("outside"))
	if err := os.Symlink(outside, filepath.Join(bundleDir, "snapshots", "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := Verify(context.Background(), bundleDir); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("Verify with bundle symlink error = %v", err)
	}
}

func TestVerifyRejectsActiveSnapshotMismatch(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, _ := createTestBundle(t, fixture, modeOnline)
	db, err := store.OpenRW(filepath.Join(bundleDir, databaseFileName), 5000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RW().ExecContext(context.Background(), `UPDATE active_snapshots SET fact_seq=fact_seq+1`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	manifest := loadTestManifest(t, bundleDir)
	updateTestManifestDatabaseHash(t, bundleDir, manifest)
	if _, err := Verify(context.Background(), bundleDir); err == nil || !strings.Contains(err.Error(), "active snapshot") {
		t.Fatalf("Verify with active pointer mismatch error = %v", err)
	}
}

func TestVerifyRejectsMissingNonActiveSnapshotArtifact(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, _ := createTestBundle(t, fixture, modeOnline)
	db, err := store.OpenRW(filepath.Join(bundleDir, databaseFileName), 5000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RW().ExecContext(context.Background(), `INSERT INTO snapshot_manifests
		(tenant_id,index_version,fact_seq,schema_version,checksum,artifact_uri,created_at,embedding_model,dimension)
		VALUES('tenant-a','missing-v2',2,'1',?,'tenant-a/missing-v2.json',1,'model',4)`, strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	manifest := loadTestManifest(t, bundleDir)
	updateTestManifestDatabaseHash(t, bundleDir, manifest)
	if _, err := Verify(context.Background(), bundleDir); err == nil || !strings.Contains(err.Error(), "was not copied") {
		t.Fatalf("Verify with missing non-active snapshot error = %v", err)
	}
}

func TestVerifyRejectsMissingUploadArtifact(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, _ := createTestBundle(t, fixture, modeOnline)
	db, err := store.OpenRW(filepath.Join(bundleDir, databaseFileName), 5000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RW().ExecContext(context.Background(), `INSERT INTO upload_files
		(upload_id,tenant_id,file_id,path,format,size_bytes,sha256,status,received_bytes,sha256_verified,artifact_uri,created_at,updated_at)
		VALUES('upload-1','tenant-a','file-1','docs/upload.md','md',?,?, 'verified',?,1,'tenant-a/missing-upload.bin',1,1)`,
		len(fixture.uploadBytes), sha256Hex(fixture.uploadBytes), len(fixture.uploadBytes)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	manifest := loadTestManifest(t, bundleDir)
	updateTestManifestDatabaseHash(t, bundleDir, manifest)
	if _, err := Verify(context.Background(), bundleDir); err == nil || !strings.Contains(err.Error(), "upload") || !strings.Contains(err.Error(), "was not copied") {
		t.Fatalf("Verify with missing upload artifact error = %v", err)
	}
}

func TestVerifyRejectsUnsupportedManifestSchema(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, _ := createTestBundle(t, fixture, modeOnline)
	manifest := loadTestManifest(t, bundleDir)
	manifest.SchemaVersion = "2"
	saveTestManifest(t, bundleDir, manifest)
	if _, err := Verify(context.Background(), bundleDir); err == nil || !strings.Contains(err.Error(), "schema_version") {
		t.Fatalf("Verify with unsupported schema error = %v", err)
	}
}

func TestManifestMatchesJSONSchema(t *testing.T) {
	fixture := newTestFixture(t)
	bundleDir, _ := createTestBundle(t, fixture, modeOnline)
	schemaData, err := os.ReadFile(filepath.Join("..", "..", "api", "schemas", "backup.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	decoder := json.NewDecoder(bytes.NewReader(schemaData))
	decoder.UseNumber()
	var schemaDocument any
	if err := decoder.Decode(&schemaDocument); err != nil {
		t.Fatal(err)
	}
	if err := compiler.AddResource("backup.schema.json", schemaDocument); err != nil {
		t.Fatal(err)
	}
	validator, err := compiler.Compile("backup.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	manifestData := readTestFile(t, filepath.Join(bundleDir, manifestFileName))
	decoder = json.NewDecoder(bytes.NewReader(manifestData))
	decoder.UseNumber()
	var manifestValue any
	if err := decoder.Decode(&manifestValue); err != nil {
		t.Fatal(err)
	}
	if err := validator.Validate(manifestValue); err != nil {
		t.Fatalf("manifest does not match backup.schema.json: %v\n%s", err, manifestData)
	}
}
