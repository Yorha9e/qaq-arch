package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestActiveSnapshotSetGetListAndUpdate(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	first := SnapshotManifest{
		TenantID: "tenant-a", IndexVersion: "index-v1", FactSeq: 1,
		SchemaVersion: "1", Checksum: "checksum-v1", ArtifactURI: "/snapshots/v1.json",
		CreatedAt: time.Now().UTC(), EmbeddingModel: "model-v1", Dimension: 4,
	}
	second := first
	second.IndexVersion = "index-v2"
	second.FactSeq = 2
	second.Checksum = "checksum-v2"
	second.ArtifactURI = "/snapshots/v2.json"
	for _, manifest := range []SnapshotManifest{first, second} {
		if err := SaveSnapshotManifest(ctx, db, manifest); err != nil {
			t.Fatal(err)
		}
	}
	if err := SetActiveSnapshot(ctx, db, first); err != nil {
		t.Fatal(err)
	}
	if err := SetActiveSnapshot(ctx, db, second); err != nil {
		t.Fatal(err)
	}
	got, err := GetActiveSnapshot(ctx, db, "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	if !sameSnapshotManifest(got, second) {
		t.Fatalf("active = %+v, want %+v", got, second)
	}
	list, err := ListActiveSnapshots(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].IndexVersion != "index-v2" {
		t.Fatalf("active list = %+v", list)
	}
}

func TestActiveSnapshotReadersRejectPointerManifestDivergence(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	manifest := SnapshotManifest{
		TenantID: "tenant-a", IndexVersion: "index-v1", FactSeq: 1,
		SchemaVersion: "1", Checksum: "checksum", ArtifactURI: "tenant-a/v1.json",
		CreatedAt: time.Now().UTC(), EmbeddingModel: "model", Dimension: 4,
	}
	if err := SaveSnapshotManifest(ctx, db, manifest); err != nil {
		t.Fatal(err)
	}
	if err := SetActiveSnapshot(ctx, db, manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RW().Exec(`UPDATE active_snapshots SET artifact_uri='tenant-a/other.json' WHERE tenant_id='tenant-a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := GetActiveSnapshot(ctx, db, "tenant-a"); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("GetActiveSnapshot divergence error = %v", err)
	}
	if _, err := ListActiveSnapshots(ctx, db); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("ListActiveSnapshots divergence error = %v", err)
	}
}

func TestListActiveSnapshotsFailsClosedOnOrphanPointer(t *testing.T) {
	db := newTestDB(t)
	if _, err := db.RW().Exec(`INSERT INTO active_snapshots
		(tenant_id,index_version,fact_seq,checksum,artifact_uri,activated_at)
		VALUES('tenant-a','missing',1,'checksum','missing.json',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := ListActiveSnapshots(context.Background(), db); err == nil || !strings.Contains(err.Error(), "tenant-a") || !strings.Contains(err.Error(), "has no snapshot manifest") {
		t.Fatalf("orphan active pointer error = %v", err)
	}
}

func TestActiveSnapshotRejectsMissingOrMismatchedManifest(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	manifest := SnapshotManifest{
		TenantID: "tenant-a", IndexVersion: "missing", FactSeq: 1,
		SchemaVersion: "1", Checksum: "checksum", ArtifactURI: "/snapshots/missing.json",
		CreatedAt: time.Now().UTC(), EmbeddingModel: "model", Dimension: 4,
	}
	if err := SetActiveSnapshot(ctx, db, manifest); err == nil {
		t.Fatal("missing manifest was accepted")
	}
	if err := SaveSnapshotManifest(ctx, db, manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Checksum = "different"
	if err := SetActiveSnapshot(ctx, db, manifest); err == nil {
		t.Fatal("mismatched manifest was accepted")
	}
	_, err := GetActiveSnapshot(ctx, db, "tenant-b")
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetActiveSnapshot missing tenant error = %v", err)
	}
}
