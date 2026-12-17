package worker

import (
	"context"
	"strings"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc"
)

func TestSnapshotActivationPointerFailureDoesNotComplete(t *testing.T) {
	activateCalls := 0
	service, db := newTestService(t, func(_ context.Context, request *indexv1.ActivateSnapshotRequest, _ ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		activateCalls++
		return activeActivationResponse(request.GetManifest()), nil
	})
	if _, err := db.RW().Exec(`CREATE TRIGGER reject_active_pointer BEFORE INSERT ON active_snapshots
		BEGIN SELECT RAISE(ABORT, 'active pointer unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
	_, err := service.RebuildIndex(adminCtx, &workerv1.RebuildIndexRequest{
		Context:       testRequestContext(),
		IndexVersion:  "snapshot-pointer-failure",
		SchemaVersion: serviceSchemaVersion,
	})
	if err == nil || !strings.Contains(err.Error(), "persist active snapshot pointer") {
		t.Fatalf("RebuildIndex error = %v", err)
	}
	if activateCalls != 1 {
		t.Fatalf("activate calls = %d, want 1", activateCalls)
	}
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM active_snapshots`); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("active pointer rows = %d, want 0", count)
	}
	events := readSnapshotOpsEvents(t, db)
	last := events[len(events)-1]
	if last.Event != "snapshot.activation_failed" || last.Details["phase"] != "active_pointer" {
		t.Fatalf("last audit = %+v", last)
	}
	if _, err := db.RW().Exec(`DROP TRIGGER reject_active_pointer`); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RebuildIndex(adminCtx, &workerv1.RebuildIndexRequest{
		Context:       testRequestContext(),
		IndexVersion:  "snapshot-pointer-failure",
		SchemaVersion: serviceSchemaVersion,
	}); err != nil {
		t.Fatalf("RebuildIndex retry: %v", err)
	}
	active, err := store.GetActiveSnapshot(context.Background(), db, "tenant-1")
	if err != nil {
		t.Fatal(err)
	}
	if active.IndexVersion != "snapshot-pointer-failure" {
		t.Fatalf("active pointer = %+v", active)
	}
}
