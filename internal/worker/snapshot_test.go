package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc"
)

func TestSnapshotAdminAuditTracksRequestsAndActivationFailure(t *testing.T) {
	failActivation := false
	var db *store.DB
	service, db := newTestService(t, func(ctx context.Context, request *indexv1.ActivateSnapshotRequest, opts ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		events := readSnapshotOpsEvents(t, db)
		if len(events) == 0 {
			t.Fatal("index activation was called before the admin request was audited")
		}
		last := events[len(events)-1]
		if last.Event != "snapshot.activation_requested" {
			t.Fatalf("last audit event before activation = %q", last.Event)
		}
		if failActivation {
			return nil, errors.New("index unavailable")
		}
		return activeActivationResponse(request.GetManifest()), nil
	})
	adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
	internal := appendSnapshotTestEvent(t, db, "internal", "legacy-actor", "internal-payload")

	response, err := service.RebuildIndex(adminCtx, &workerv1.RebuildIndexRequest{
		Context:       testRequestContext(),
		IndexVersion:  "snapshot-1",
		SchemaVersion: serviceSchemaVersion,
		FactSeq:       0,
	})
	if err != nil {
		t.Fatalf("RebuildIndex: %v", err)
	}
	if response.GetIndexVersion() != "snapshot-1" {
		t.Fatalf("RebuildIndex response = %+v", response)
	}

	failActivation = true
	expectedActive := "snapshot-0"
	_, err = service.RollbackSnapshot(adminCtx, &workerv1.RollbackSnapshotRequest{
		Context:                    testRequestContext(),
		TargetIndexVersion:         "snapshot-1",
		ExpectedActiveIndexVersion: &expectedActive,
		SchemaVersion:              serviceSchemaVersion,
	})
	if err == nil || !strings.Contains(err.Error(), "index unavailable") {
		t.Fatalf("RollbackSnapshot error = %v", err)
	}

	events := readSnapshotOpsEvents(t, db)
	if len(events) != 6 {
		t.Fatalf("ops events = %+v, want rebuild request, activation request, activation completed, rollback request, activation request, activation failure", events)
	}
	if events[0].Event != "snapshot.rebuild_requested" ||
		events[1].Event != "snapshot.activation_requested" ||
		events[2].Event != "snapshot.activation_completed" ||
		events[3].Event != "snapshot.rollback_requested" ||
		events[4].Event != "snapshot.activation_requested" ||
		events[5].Event != "snapshot.activation_failed" {
		t.Fatalf("ops event sequence = %q, %q, %q, %q, %q, %q", events[0].Event, events[1].Event, events[2].Event, events[3].Event, events[4].Event, events[5].Event)
	}
	for _, event := range events {
		if event.SchemaVersion != store.OpsAuditSchemaVersion || event.Actor != "actor-1" || event.RequestID != "request-1" {
			t.Fatalf("audit identity = %+v", event)
		}
	}
	if got := events[0].Details["index_version"]; got != "snapshot-1" {
		t.Fatalf("rebuild details = %+v", events[0].Details)
	}
	if got := events[1].Details["index_version"]; got != "snapshot-1" {
		t.Fatalf("rebuild activation details = %+v", events[1].Details)
	}
	if got := events[2].Details["active_index_version"]; got != "snapshot-1" {
		t.Fatalf("activation completion details = %+v", events[2].Details)
	}
	if got := events[3].Details["target_index_version"]; got != "snapshot-1" {
		t.Fatalf("rollback details = %+v", events[3].Details)
	}
	if got := events[4].Details["expected_active_index_version"]; got != "snapshot-0" {
		t.Fatalf("rollback activation details = %+v", events[4].Details)
	}
	if got := events[5].Details["error"]; got == nil || !strings.Contains(got.(string), "index unavailable") {
		t.Fatalf("activation failure details = %+v", events[5].Details)
	}
	if err := store.VerifyChain(context.Background(), db, store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
	assertSnapshotInternalEventUnchanged(t, db, internal)
}

func TestSnapshotRebuildActivationFailureIsAudited(t *testing.T) {
	service, db := newTestService(t, func(context.Context, *indexv1.ActivateSnapshotRequest, ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		return nil, errors.New("index unavailable")
	})
	adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
	if _, err := service.RebuildIndex(adminCtx, &workerv1.RebuildIndexRequest{
		Context:       testRequestContext(),
		IndexVersion:  "snapshot-failed",
		SchemaVersion: serviceSchemaVersion,
	}); err == nil {
		t.Fatal("RebuildIndex succeeded despite index failure")
	}
	events := readSnapshotOpsEvents(t, db)
	if len(events) != 3 || events[0].Event != "snapshot.rebuild_requested" || events[1].Event != "snapshot.activation_requested" || events[2].Event != "snapshot.activation_failed" {
		t.Fatalf("ops events = %+v", events)
	}
	if err := store.VerifyChain(context.Background(), db, store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
}

func TestSnapshotAuditFailurePreventsActivation(t *testing.T) {
	t.Run("rebuild", func(t *testing.T) {
		activated := false
		service, db := newTestService(t, func(ctx context.Context, request *indexv1.ActivateSnapshotRequest, opts ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
			activated = true
			return activeActivationResponse(request.GetManifest()), nil
		})
		rejectSnapshotOpsAudit(t, db)
		adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
		if _, err := service.RebuildIndex(adminCtx, &workerv1.RebuildIndexRequest{
			Context:       testRequestContext(),
			IndexVersion:  "snapshot-no-audit",
			SchemaVersion: serviceSchemaVersion,
		}); err == nil {
			t.Fatal("RebuildIndex succeeded without a requested audit event")
		}
		if activated {
			t.Fatal("index activation was called after requested audit failure")
		}
		var manifests int
		if err := db.RO().Get(&manifests, `SELECT COUNT(*) FROM snapshot_manifests`); err != nil {
			t.Fatal(err)
		}
		if manifests != 0 {
			t.Fatal("rebuild persisted a manifest after requested audit failure")
		}
	})

	t.Run("rollback", func(t *testing.T) {
		activated := false
		service, db := newTestService(t, func(ctx context.Context, request *indexv1.ActivateSnapshotRequest, opts ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
			activated = true
			return activeActivationResponse(request.GetManifest()), nil
		})
		adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
		if _, err := service.RebuildIndex(adminCtx, &workerv1.RebuildIndexRequest{
			Context:       testRequestContext(),
			IndexVersion:  "snapshot-existing",
			SchemaVersion: serviceSchemaVersion,
		}); err != nil {
			t.Fatalf("prepare snapshot: %v", err)
		}
		rejectSnapshotOpsAudit(t, db)
		activated = false
		if _, err := service.RollbackSnapshot(adminCtx, &workerv1.RollbackSnapshotRequest{
			Context:            testRequestContext(),
			TargetIndexVersion: "snapshot-existing",
			SchemaVersion:      serviceSchemaVersion,
		}); err == nil {
			t.Fatal("RollbackSnapshot succeeded without a requested audit event")
		}
		if activated {
			t.Fatal("index activation was called after requested audit failure")
		}
	})
}

func TestSnapshotActivationFailureAuditFailureSurfaces(t *testing.T) {
	service, db := newTestService(t, func(context.Context, *indexv1.ActivateSnapshotRequest, ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		return nil, errors.New("index unavailable")
	})
	if _, err := db.RW().Exec(`CREATE TRIGGER reject_snapshot_failure_audit BEFORE INSERT ON events
		WHEN NEW.tenant_id='qaq-ops' AND json_extract(NEW.payload, '$.event')='snapshot.activation_failed'
		BEGIN SELECT RAISE(ABORT, 'failure audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
	_, err := service.RebuildIndex(adminCtx, &workerv1.RebuildIndexRequest{
		Context:       testRequestContext(),
		IndexVersion:  "snapshot-audit-failed",
		SchemaVersion: serviceSchemaVersion,
	})
	if err == nil || !strings.Contains(err.Error(), "record activation failure audit") {
		t.Fatalf("RebuildIndex error = %v, want failure audit error", err)
	}
	events := readSnapshotOpsEvents(t, db)
	if len(events) != 2 || events[0].Event != "snapshot.rebuild_requested" || events[1].Event != "snapshot.activation_requested" {
		t.Fatalf("ops events = %+v", events)
	}
	if err := store.VerifyChain(context.Background(), db, store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
}

func TestProductionSnapshotActivationIsAuditedBeforeIndexCall(t *testing.T) {
	var db *store.DB
	service, db := newTestService(t, func(_ context.Context, request *indexv1.ActivateSnapshotRequest, _ ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		events := readSnapshotOpsEvents(t, db)
		if len(events) != 1 || events[0].Event != "snapshot.activation_requested" {
			t.Fatalf("audit events before production activation = %+v", events)
		}
		if events[0].Details["tenant_id"] != request.GetManifest().GetTenantId() ||
			events[0].Details["index_version"] != request.GetManifest().GetIndexVersion() {
			t.Fatalf("production activation audit = %+v", events[0])
		}
		return activeActivationResponse(request.GetManifest()), nil
	})
	submitted := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_INGEST, testIngestPayload(), "ingest-audited-activation")
	job := processSubmittedTestJob(t, service, submitted.GetJobId())
	if job.Status != "succeeded" {
		t.Fatalf("ingest status = %q error=%s:%s", job.Status, job.LastErrorCode, job.LastErrorMessage)
	}
	events := readSnapshotOpsEvents(t, db)
	if len(events) != 2 || events[0].Event != "snapshot.activation_requested" || events[1].Event != "snapshot.activation_completed" {
		t.Fatalf("production ops events = %+v", events)
	}
	if err := store.VerifyChain(context.Background(), db, store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
}

func TestSnapshotActivationRequestedAuditFailurePreventsActivation(t *testing.T) {
	t.Run("rebuild", func(t *testing.T) {
		activated := false
		service, db := newTestService(t, func(_ context.Context, request *indexv1.ActivateSnapshotRequest, _ ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
			activated = true
			return activeActivationResponse(request.GetManifest()), nil
		})
		rejectSnapshotOpsEventAudit(t, db, "snapshot.activation_requested")
		adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
		if _, err := service.RebuildIndex(adminCtx, &workerv1.RebuildIndexRequest{
			Context:       testRequestContext(),
			IndexVersion:  "snapshot-activation-audit-failed",
			SchemaVersion: serviceSchemaVersion,
		}); err == nil {
			t.Fatal("RebuildIndex succeeded without activation_requested audit")
		}
		if activated {
			t.Fatal("index activation was called after activation audit failure")
		}
		events := readSnapshotOpsEvents(t, db)
		if len(events) != 2 || events[0].Event != "snapshot.rebuild_requested" || events[1].Event != "snapshot.activation_failed" {
			t.Fatalf("ops events = %+v", events)
		}
	})

	t.Run("rollback", func(t *testing.T) {
		activated := false
		service, db := newTestService(t, func(_ context.Context, request *indexv1.ActivateSnapshotRequest, _ ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
			activated = true
			return activeActivationResponse(request.GetManifest()), nil
		})
		adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
		if _, err := service.RebuildIndex(adminCtx, &workerv1.RebuildIndexRequest{
			Context:       testRequestContext(),
			IndexVersion:  "snapshot-rollback-audit-existing",
			SchemaVersion: serviceSchemaVersion,
		}); err != nil {
			t.Fatalf("prepare snapshot: %v", err)
		}
		rejectSnapshotOpsEventAudit(t, db, "snapshot.activation_requested")
		activated = false
		if _, err := service.RollbackSnapshot(adminCtx, &workerv1.RollbackSnapshotRequest{
			Context:            testRequestContext(),
			TargetIndexVersion: "snapshot-rollback-audit-existing",
			SchemaVersion:      serviceSchemaVersion,
		}); err == nil {
			t.Fatal("RollbackSnapshot succeeded without activation_requested audit")
		}
		if activated {
			t.Fatal("index activation was called after activation audit failure")
		}
		events := readSnapshotOpsEvents(t, db)
		if len(events) != 5 || events[3].Event != "snapshot.rollback_requested" || events[4].Event != "snapshot.activation_failed" {
			t.Fatalf("ops events = %+v", events)
		}
	})

	t.Run("production", func(t *testing.T) {
		activated := false
		service, db := newTestService(t, func(_ context.Context, request *indexv1.ActivateSnapshotRequest, _ ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
			activated = true
			return activeActivationResponse(request.GetManifest()), nil
		})
		service.maxAttempts = 1
		rejectSnapshotOpsEventAudit(t, db, "snapshot.activation_requested")
		submitted := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_INGEST, testIngestPayload(), "ingest-activation-audit-failed")
		job := processSubmittedTestJob(t, service, submitted.GetJobId())
		if activated {
			t.Fatal("index activation was called after production activation audit failure")
		}
		if job.Status != "failed" {
			t.Fatalf("ingest status = %q, want failed", job.Status)
		}
		events := readSnapshotOpsEvents(t, db)
		if len(events) != 1 || events[0].Event != "snapshot.activation_failed" || events[0].Details["phase"] != "requested_audit" {
			t.Fatalf("failed activation audit events = %+v", events)
		}
	})
}

func TestSnapshotRebuildPreactivationFailuresAreAudited(t *testing.T) {
	tests := []struct {
		name  string
		phase string
		setup func(*testing.T, *Service, *store.DB)
	}{
		{
			name:  "build",
			phase: "build",
			setup: func(t *testing.T, _ *Service, db *store.DB) {
				if _, err := db.RW().Exec(`INSERT INTO entries(
					id, tenant_id, content_hash, path, text, scope, status, source_ref, created_seq, updated_seq)
					VALUES(?,?,?,?,?,?,?,?,?,?)`,
					"e_000000000000000000000001", "tenant-1", strings.Repeat("a", 64), "docs/rebuild.md",
					"Rebuild", "project:p1", "active", "docs/rebuild.md#section~0", 1, 1); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:  "write artifact",
			phase: "write_artifact",
			setup: func(t *testing.T, service *Service, _ *store.DB) {
				if err := os.WriteFile(service.snapshotRoot, []byte("not a directory"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:  "save manifest",
			phase: "save_manifest",
			setup: func(t *testing.T, _ *Service, db *store.DB) {
				if _, err := db.RW().Exec(`CREATE TRIGGER reject_snapshot_manifest BEFORE INSERT ON snapshot_manifests
					BEGIN SELECT RAISE(ABORT, 'manifest unavailable'); END`); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			activated := false
			service, db := newTestService(t, func(_ context.Context, request *indexv1.ActivateSnapshotRequest, _ ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
				activated = true
				return activeActivationResponse(request.GetManifest()), nil
			})
			test.setup(t, service, db)
			adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
			if _, err := service.RebuildIndex(adminCtx, &workerv1.RebuildIndexRequest{
				Context:       testRequestContext(),
				IndexVersion:  "snapshot-rebuild-failed",
				SchemaVersion: serviceSchemaVersion,
			}); err == nil {
				t.Fatal("RebuildIndex succeeded despite pre-activation failure")
			}
			if activated {
				t.Fatal("index activation was called after rebuild failure")
			}
			events := readSnapshotOpsEvents(t, db)
			if len(events) != 2 || events[0].Event != "snapshot.rebuild_requested" || events[1].Event != "snapshot.rebuild_failed" {
				t.Fatalf("ops events = %+v", events)
			}
			if events[1].Details["phase"] != test.phase || events[1].Details["error"] == nil {
				t.Fatalf("rebuild failure details = %+v", events[1].Details)
			}
			if err := store.VerifyChain(context.Background(), db, store.OpsTenantID); err != nil {
				t.Fatalf("VerifyChain ops: %v", err)
			}
		})
	}
}

func TestWorkerRejectsOpsTenantAsBusinessTenant(t *testing.T) {
	service, db := newTestService(t, nil)
	requestContext := testRequestContext()
	requestContext.TenantId = store.OpsTenantID
	_, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
		Context:        requestContext,
		JobType:        workerv1.JobType_JOB_TYPE_INGEST,
		IdempotencyKey: "reserved-tenant",
		Payload:        testIngestPayload(),
		SchemaVersion:  serviceSchemaVersion,
	})
	if err == nil || !strings.Contains(err.Error(), "reserved for operational audit") {
		t.Fatalf("SubmitJob error = %v", err)
	}
	var jobs int
	if err := db.RO().Get(&jobs, `SELECT COUNT(*) FROM jobs`); err != nil {
		t.Fatal(err)
	}
	var opsEvents int
	if err := db.RO().Get(&opsEvents, `SELECT COUNT(*) FROM events WHERE tenant_id=?`, store.OpsTenantID); err != nil {
		t.Fatal(err)
	}
	if jobs != 0 || opsEvents != 0 {
		t.Fatalf("reserved tenant created jobs=%d ops_events=%d", jobs, opsEvents)
	}
}

func appendSnapshotTestEvent(t *testing.T, db *store.DB, tenantID, actor, payload string) store.Event {
	t.Helper()
	tx, err := db.WriteTx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	event, err := store.AppendEventTx(context.Background(), tx, tenantID, actor, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return event
}

func readSnapshotOpsEvents(t *testing.T, db *store.DB) []store.OpsAuditEvent {
	t.Helper()
	rows, err := db.RO().Query(`SELECT actor, payload FROM events WHERE tenant_id=? ORDER BY seq`, store.OpsTenantID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []store.OpsAuditEvent
	for rows.Next() {
		var actor string
		var payload []byte
		if err := rows.Scan(&actor, &payload); err != nil {
			t.Fatal(err)
		}
		var event store.OpsAuditEvent
		if err := json.Unmarshal(payload, &event); err != nil {
			t.Fatalf("decode ops event: %v", err)
		}
		if actor != event.Actor {
			t.Fatalf("event actor column = %q, payload actor = %q", actor, event.Actor)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func assertSnapshotInternalEventUnchanged(t *testing.T, db *store.DB, want store.Event) {
	t.Helper()
	var got store.Event
	if err := db.RO().QueryRow(`SELECT tenant_id, seq, wall_ts, actor, payload, prev_hash, hash FROM events WHERE tenant_id='internal' AND seq=?`, want.Seq).Scan(
		&got.TenantID, &got.Seq, &got.WallTS, &got.Actor, &got.Payload, &got.PrevHash, &got.Hash); err != nil {
		t.Fatal(err)
	}
	if got.Hash != want.Hash || got.PrevHash != want.PrevHash || string(got.Payload) != string(want.Payload) {
		t.Fatalf("internal event changed: got=%+v want=%+v", got, want)
	}
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM events WHERE tenant_id='internal'`); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("internal event count = %d, want 1", count)
	}
	if err := store.VerifyChain(context.Background(), db, "internal"); err != nil {
		t.Fatalf("VerifyChain internal: %v", err)
	}
}

func rejectSnapshotOpsAudit(t *testing.T, db *store.DB) {
	t.Helper()
	rejectSnapshotOpsEventAudit(t, db, "")
}

func rejectSnapshotOpsEventAudit(t *testing.T, db *store.DB, event string) {
	t.Helper()
	condition := ""
	if event != "" {
		condition = ` AND json_extract(NEW.payload, '$.event')='` + event + `'`
	}
	trigger := `CREATE TRIGGER reject_snapshot_ops_audit BEFORE INSERT ON events
		WHEN NEW.tenant_id='qaq-ops'` + condition + ` BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`
	if _, err := db.RW().Exec(trigger); err != nil {
		t.Fatal(err)
	}
}
