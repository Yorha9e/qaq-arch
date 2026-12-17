package kprofile

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSnapshotIsIdentity(t *testing.T) {
	var nilSnapshot *Snapshot
	if nilSnapshot.IsIdentity() {
		t.Fatal("nil snapshot is an identity projection")
	}
	engineering := &Snapshot{ProfileID: "engineering_v1"}
	if !engineering.IsIdentity() {
		t.Fatal("unmodified engineering profile is not an identity projection")
	}
	engineering.overlayApplied = true
	if engineering.IsIdentity() {
		t.Fatal("engineering profile with an overlay is an identity projection")
	}
	if (&Snapshot{ProfileID: "product_ops_v1"}).IsIdentity() {
		t.Fatal("non-engineering profile is an identity projection")
	}
}

func TestSnapshotOverlayMarkerIsRuntimeOnly(t *testing.T) {
	snapshot := &Snapshot{SchemaVersion: "1", ProfileID: "engineering_v1"}
	before, err := ConfigHash(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.overlayApplied = true
	after, err := ConfigHash(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatalf("overlay marker changed config hash: %s != %s", before, after)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "overlay") {
		t.Fatalf("runtime overlay marker leaked into JSON: %s", encoded)
	}
	if got := snapshot.ToProto(); got.ProfileId != snapshot.ProfileID {
		t.Fatalf("overlay marker changed protobuf identity: %+v", got)
	}
}
