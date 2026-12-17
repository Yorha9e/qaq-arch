package kprofile

import "testing"

func TestSnapshotToProtoNil(t *testing.T) {
	var snapshot *Snapshot
	if got := snapshot.ToProto(); got != nil {
		t.Fatalf("nil Snapshot.ToProto() = %v, want nil", got)
	}
}

func TestSnapshotToProtoCopiesCollections(t *testing.T) {
	snapshot := &Snapshot{
		VisibleFields:   []string{"title"},
		HiddenFields:    []string{"chat_confirmed"},
		ProtectedFields: []string{"tenant_id"},
		FieldMappings:   map[string]string{"source_type": "source_type"},
		StatusMapping:   map[string]string{"active": "active"},
		Timeline: TimelineConfig{
			EntityKey:     []string{"project_id"},
			EventTypes:    []string{"document_updated"},
			DistanceBands: []DistanceBand{{Max: 3, Multiplier: 0.75}},
		},
		Liveness: LivenessConfig{
			Priority: []string{"current"},
			Rules:    map[string]string{"current": "confirmed_and_effective"},
		},
	}

	projection := snapshot.ToProto()
	projection.VisibleFields[0] = "repo"
	projection.HiddenFields[0] = "owner"
	projection.ProtectedFields[0] = "project_id"
	projection.FieldMappings["source_type"] = "scope"
	projection.StatusMapping["active"] = "pending"
	projection.Timeline.EntityKey[0] = "tenant_id"
	projection.Timeline.EventTypes[0] = "meeting_decision"
	projection.Timeline.DistanceBands[0].Max = 9
	projection.Timeline.DistanceBands[0].Multiplier = 0.25
	projection.Liveness.Priority[0] = "stable"
	projection.Liveness.Rules["current"] = "changed"

	if snapshot.VisibleFields[0] != "title" ||
		snapshot.HiddenFields[0] != "chat_confirmed" ||
		snapshot.ProtectedFields[0] != "tenant_id" ||
		snapshot.FieldMappings["source_type"] != "source_type" ||
		snapshot.StatusMapping["active"] != "active" ||
		snapshot.Timeline.EntityKey[0] != "project_id" ||
		snapshot.Timeline.EventTypes[0] != "document_updated" ||
		snapshot.Timeline.DistanceBands[0].Max != 3 ||
		snapshot.Timeline.DistanceBands[0].Multiplier != 0.75 ||
		snapshot.Liveness.Priority[0] != "current" ||
		snapshot.Liveness.Rules["current"] != "confirmed_and_effective" {
		t.Fatalf("ToProto() collections alias the source snapshot: %+v", snapshot)
	}
}
