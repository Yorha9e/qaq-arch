package store

import (
	"context"
	"testing"
	"time"
)

func TestSnapshotManifestSaveGetListAndIdempotency(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	createdAt := time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)
	manifest := SnapshotManifest{
		TenantID:       "tenant-a",
		IndexVersion:   "index-v1",
		FactSeq:        42,
		SchemaVersion:  "1",
		Checksum:       "checksum-v1",
		ArtifactURI:    "file:///tmp/index-v1.tar",
		CreatedAt:      createdAt,
		EmbeddingModel: "model-v1",
		Dimension:      768,
	}
	if err := SaveSnapshotManifest(ctx, db, manifest); err != nil {
		t.Fatalf("SaveSnapshotManifest: %v", err)
	}
	if err := SaveSnapshotManifest(ctx, db, manifest); err != nil {
		t.Fatalf("idempotent SaveSnapshotManifest: %v", err)
	}
	retry := manifest
	retry.CreatedAt = time.Time{}
	if err := SaveSnapshotManifest(ctx, db, retry); err != nil {
		t.Fatalf("idempotent SaveSnapshotManifest without created_at: %v", err)
	}
	got, err := GetSnapshotManifest(ctx, db, "tenant-a", "index-v1")
	if err != nil {
		t.Fatalf("GetSnapshotManifest: %v", err)
	}
	if !sameSnapshotManifest(got, manifest) {
		t.Fatalf("manifest = %+v, want %+v", got, manifest)
	}

	conflict := manifest
	conflict.Checksum = "different"
	if err := SaveSnapshotManifest(ctx, db, conflict); err == nil {
		t.Fatal("conflicting manifest save succeeded")
	}
	otherTenant := manifest
	otherTenant.TenantID = "tenant-b"
	if err := SaveSnapshotManifest(ctx, db, otherTenant); err != nil {
		t.Fatalf("SaveSnapshotManifest tenant-b: %v", err)
	}
	list, err := ListSnapshotManifests(ctx, db, "tenant-a")
	if err != nil {
		t.Fatalf("ListSnapshotManifests: %v", err)
	}
	if len(list) != 1 || list[0].IndexVersion != "index-v1" {
		t.Fatalf("tenant-a manifests = %+v", list)
	}
}
