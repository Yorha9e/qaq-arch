package indexserver

import (
	"context"
	"os"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/index"
)

func TestRestoreActiveSnapshotsLoadsAllTenants(t *testing.T) {
	root := t.TempDir()
	backend := index.NewMemoryBackend()
	service, err := New(Config{SnapshotRoot: root}, backend)
	if err != nil {
		t.Fatal(err)
	}
	firstProto, _ := writeTenantTestSnapshot(t, root, "t1/v1.json", "t1", "v1", []index.Item{testItem()})
	secondItem := testItem()
	secondItem.TenantID = "t2"
	secondProto, _ := writeTenantTestSnapshot(t, root, "t2/v1.json", "t2", "v1", []index.Item{secondItem})
	first, err := manifestFromProto(firstProto)
	if err != nil {
		t.Fatal(err)
	}
	second, err := manifestFromProto(secondProto)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RestoreActiveSnapshots(context.Background(), []index.SnapshotManifest{first, second}); err != nil {
		t.Fatalf("RestoreActiveSnapshots: %v", err)
	}
	if active := backend.ActiveForTenant("t1"); active == nil || active.Manifest.IndexVersion != "v1" {
		t.Fatalf("t1 active = %+v", active)
	}
	if active := backend.ActiveForTenant("t2"); active == nil || active.Manifest.IndexVersion != "v1" {
		t.Fatalf("t2 active = %+v", active)
	}
}

func TestRestoreActiveSnapshotsFailsClosedOnChecksumAndMissingArtifact(t *testing.T) {
	t.Run("checksum", func(t *testing.T) {
		root := t.TempDir()
		service, err := New(Config{SnapshotRoot: root}, index.NewMemoryBackend())
		if err != nil {
			t.Fatal(err)
		}
		proto, path := writeTestSnapshot(t, root, "t1/v1.json", "v1", []index.Item{testItem()})
		if err := os.WriteFile(path, []byte("tampered"), 0o600); err != nil {
			t.Fatal(err)
		}
		manifest, err := manifestFromProto(proto)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.RestoreActiveSnapshots(context.Background(), []index.SnapshotManifest{manifest}); err == nil {
			t.Fatal("checksum mismatch was accepted")
		}
	})
	t.Run("missing", func(t *testing.T) {
		root := t.TempDir()
		service, err := New(Config{SnapshotRoot: root}, index.NewMemoryBackend())
		if err != nil {
			t.Fatal(err)
		}
		proto, _ := writeTestSnapshot(t, root, "t1/v1.json", "v1", []index.Item{testItem()})
		manifest, err := manifestFromProto(proto)
		if err != nil {
			t.Fatal(err)
		}
		manifest.ArtifactURI = "t1/missing.json"
		if err := service.RestoreActiveSnapshots(context.Background(), []index.SnapshotManifest{manifest}); err == nil {
			t.Fatal("missing artifact was accepted")
		}
	})
}
