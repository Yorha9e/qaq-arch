package worker

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestRecordOpsAuditAppendsAndContinuesChain(t *testing.T) {
	service, db := newTestService(t, nil)
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)

	first, err := service.RecordOpsAudit(ctx, testRecordOpsAuditRequest("knowledge_profile.reload_requested"))
	if err != nil {
		t.Fatalf("first RecordOpsAudit: %v", err)
	}
	second, err := service.RecordOpsAudit(ctx, testRecordOpsAuditRequest("knowledge_profile.migration_change_applied"))
	if err != nil {
		t.Fatalf("second RecordOpsAudit: %v", err)
	}
	if first.GetSchemaVersion() != serviceSchemaVersion || second.GetSchemaVersion() != serviceSchemaVersion {
		t.Fatalf("response schema versions = %q, %q", first.GetSchemaVersion(), second.GetSchemaVersion())
	}

	events := readSnapshotOpsEvents(t, db)
	if len(events) != 2 {
		t.Fatalf("ops events = %+v, want 2", events)
	}
	if events[0].Event != "knowledge_profile.reload_requested" || events[1].Event != "knowledge_profile.migration_change_applied" {
		t.Fatalf("ops event sequence = %+v", events)
	}
	for _, event := range events {
		if event.SchemaVersion != store.OpsAuditSchemaVersion || event.Actor != "actor-1" || event.RequestID != "request-1" {
			t.Fatalf("ops audit identity = %+v", event)
		}
	}

	var firstHash string
	if err := db.RO().QueryRow(`SELECT hash FROM events WHERE tenant_id=? AND seq=1`, store.OpsTenantID).Scan(&firstHash); err != nil {
		t.Fatal(err)
	}
	var secondSeq int64
	var secondPrevHash string
	if err := db.RO().QueryRow(`SELECT seq, prev_hash FROM events WHERE tenant_id=? AND seq=2`, store.OpsTenantID).Scan(&secondSeq, &secondPrevHash); err != nil {
		t.Fatal(err)
	}
	if secondSeq != 2 || secondPrevHash != firstHash {
		t.Fatalf("ops chain link = seq %d prev %q, want seq 2 prev %q", secondSeq, secondPrevHash, firstHash)
	}
	if err := store.VerifyChain(context.Background(), db, store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
}

func TestRecordOpsAuditAllowsAuthorizedServiceIdentities(t *testing.T) {
	for _, identity := range []string{transport.ServiceQAQD} {
		t.Run(identity, func(t *testing.T) {
			service, db := newTestService(t, nil)
			ctx := transport.WithServiceIdentity(context.Background(), identity)
			if _, err := service.RecordOpsAudit(ctx, testRecordOpsAuditRequest("knowledge_profile.identity_check")); err != nil {
				t.Fatalf("RecordOpsAudit as %q: %v", identity, err)
			}
			if events := readSnapshotOpsEvents(t, db); len(events) != 1 {
				t.Fatalf("ops events = %+v, want 1", events)
			} else if events[0].Details["service_identity"] != identity {
				t.Fatalf("service_identity = %#v, want %q", events[0].Details["service_identity"], identity)
			}
		})
	}
}

func TestRecordOpsAuditRejectsUnauthorizedServiceIdentities(t *testing.T) {
	tests := []struct {
		name string
		ctx  context.Context
		want apierr.Code
	}{
		{
			name: "missing",
			ctx:  context.Background(),
			want: apierr.CodeUnauthorized,
		},
		{
			name: "unauthenticated metadata",
			ctx: metadata.NewIncomingContext(context.Background(), metadata.Pairs(
				transport.ServiceIdentityMetadata, transport.ServiceQAQD,
			)),
			want: apierr.CodeUnauthorized,
		},
		{
			name: "worker",
			ctx:  transport.WithServiceIdentity(context.Background(), transport.ServiceQAQWorker),
			want: apierr.CodeForbidden,
		},
		{
			name: "index",
			ctx:  transport.WithServiceIdentity(context.Background(), transport.ServiceQAQIndex),
			want: apierr.CodeForbidden,
		},
		{
			name: "qaq-admin",
			ctx:  transport.WithServiceIdentity(context.Background(), "qaq-admin"),
			want: apierr.CodeForbidden,
		},
		{
			name: "qaqctl",
			ctx:  transport.WithServiceIdentity(context.Background(), "qaqctl"),
			want: apierr.CodeForbidden,
		},
		{
			name: "unknown",
			ctx:  transport.WithServiceIdentity(context.Background(), "other-service"),
			want: apierr.CodeForbidden,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, db := newTestService(t, nil)
			request := testRecordOpsAuditRequest("knowledge_profile.identity_check")
			request.Context.ActorOrServiceIdentity = "qaq-admin"
			_, err := service.RecordOpsAudit(test.ctx, request)
			assertRecordOpsAuditError(t, err, test.want)
			var count int
			if err := db.RO().Get(&count, `SELECT COUNT(*) FROM events WHERE tenant_id=?`, store.OpsTenantID); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("unauthorized request appended %d ops events", count)
			}
		})
	}
}

func TestRecordOpsAuditRejectsInvalidEvents(t *testing.T) {
	service, db := newTestService(t, nil)
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
	for _, event := range []string{
		"",
		"snapshot.rebuild_requested",
		"config.migration_change_applied",
		"admin.job_retry_applied",
		"knowledge_profile.",
		"knowledge_profile..reload",
		"knowledge_profile.Reload",
		"knowledge_profile.reload requested",
		"knowledge_profile.reload/now",
		"knowledge_profile." + strings.Repeat("a", maxOpsAuditEventLength),
	} {
		t.Run(event, func(t *testing.T) {
			_, err := service.RecordOpsAudit(ctx, testRecordOpsAuditRequest(event))
			assertRecordOpsAuditError(t, err, apierr.CodeBadRequest)
		})
	}
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM events WHERE tenant_id=?`, store.OpsTenantID); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("invalid events appended %d ops events", count)
	}
}

func TestRecordOpsAuditRejectsInvalidActors(t *testing.T) {
	tests := []struct {
		name         string
		contextActor string
		actor        string
	}{
		{name: "missing"},
		{name: "blank context actor", contextActor: "   "},
		{name: "blank explicit actor", contextActor: "actor-1", actor: "   "},
		{name: "space in actor", contextActor: "actor one"},
		{name: "path in actor", contextActor: "actor/path"},
		{name: "control in actor", contextActor: "actor\nline"},
		{name: "leading punctuation", contextActor: "-actor"},
		{name: "unsafe explicit actor", contextActor: "actor-1", actor: "actor@example.com"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, db := newTestService(t, nil)
			ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
			request := testRecordOpsAuditRequest("knowledge_profile.actor_check")
			request.Context.ActorOrServiceIdentity = test.contextActor
			request.Actor = test.actor
			_, err := service.RecordOpsAudit(ctx, request)
			assertRecordOpsAuditError(t, err, apierr.CodeBadRequest)
			var count int
			if err := db.RO().Get(&count, `SELECT COUNT(*) FROM events WHERE tenant_id=?`, store.OpsTenantID); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("invalid actor appended %d ops events", count)
			}
		})
	}
}

func TestRecordOpsAuditUsesExplicitActorWhenContextActorIsEmpty(t *testing.T) {
	service, db := newTestService(t, nil)
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
	request := testRecordOpsAuditRequest("knowledge_profile.explicit_actor")
	request.Context.ActorOrServiceIdentity = ""
	request.Actor = "explicit-actor"
	if _, err := service.RecordOpsAudit(ctx, request); err != nil {
		t.Fatalf("RecordOpsAudit: %v", err)
	}
	events := readSnapshotOpsEvents(t, db)
	if len(events) != 1 || events[0].Actor != "explicit-actor" || events[0].Details["service_identity"] != transport.ServiceQAQD {
		t.Fatalf("ops events = %+v, want explicit actor and authenticated service identity", events)
	}
}

func TestRecordOpsAuditDetailsRoundTripJSONTypes(t *testing.T) {
	service, db := newTestService(t, nil)
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
	want := map[string]any{
		"string":           "value",
		"number":           float64(42),
		"fraction":         1.5,
		"bool":             true,
		"null":             nil,
		"object":           map[string]any{"nested": "value", "count": float64(2)},
		"array":            []any{"text", float64(3), false, nil, map[string]any{"ok": true}},
		"unicode":          "文档",
		"large_int":        float64(9007199254740991),
		"service_identity": "spoofed",
	}
	details, err := structpb.NewStruct(want)
	if err != nil {
		t.Fatal(err)
	}
	request := testRecordOpsAuditRequest("knowledge_profile.reload_applied")
	request.Details = details
	if _, err := service.RecordOpsAudit(ctx, request); err != nil {
		t.Fatalf("RecordOpsAudit: %v", err)
	}
	want["service_identity"] = transport.ServiceQAQD
	events := readSnapshotOpsEvents(t, db)
	if len(events) != 1 {
		t.Fatalf("ops events = %+v, want 1", events)
	}
	if !reflect.DeepEqual(events[0].Details, want) {
		t.Fatalf("stored details = %#v, want %#v", events[0].Details, want)
	}
}

func TestRecordOpsAuditConcurrentAppends(t *testing.T) {
	service, db := newTestService(t, nil)
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
	const count = 12
	start := make(chan struct{})
	errs := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			request := testRecordOpsAuditRequest(fmt.Sprintf("knowledge_profile.concurrent_%d", index))
			request.Context.RequestId = fmt.Sprintf("request-%d", index)
			_, err := service.RecordOpsAudit(ctx, request)
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent RecordOpsAudit: %v", err)
		}
	}

	events := readSnapshotOpsEvents(t, db)
	if len(events) != count {
		t.Fatalf("ops events = %d, want %d", len(events), count)
	}
	rows, err := db.RO().Query(`SELECT seq, prev_hash, hash FROM events WHERE tenant_id=? ORDER BY seq`, store.OpsTenantID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var expectedSeq int64 = 1
	prevHash := ""
	for rows.Next() {
		var seq int64
		var storedPrevHash, hash string
		if err := rows.Scan(&seq, &storedPrevHash, &hash); err != nil {
			t.Fatal(err)
		}
		if seq != expectedSeq || storedPrevHash != prevHash {
			t.Fatalf("ops chain link = seq %d prev %q, want seq %d prev %q", seq, storedPrevHash, expectedSeq, prevHash)
		}
		prevHash = hash
		expectedSeq++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if expectedSeq != count+1 {
		t.Fatalf("ops chain length = %d, want %d", expectedSeq-1, count)
	}
	if err := store.VerifyChain(context.Background(), db, store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
}

func TestRecordOpsAuditWritesOnlyOpsChain(t *testing.T) {
	service, db := newTestService(t, nil)
	internal := appendSnapshotTestEvent(t, db, "internal", "legacy-actor", "internal-payload")
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
	if _, err := service.RecordOpsAudit(ctx, testRecordOpsAuditRequest("knowledge_profile.runtime_change")); err != nil {
		t.Fatalf("RecordOpsAudit: %v", err)
	}

	for _, table := range []string{
		"jobs", "outbox", "entries", "chunks", "vectors", "projects", "relations",
		"snapshot_manifests", "feedback_states", "job_effects", "upload_sessions",
		"upload_files", "gov_manifest", "feedback_idempotency", "migration_state",
	} {
		var count int
		if err := db.RO().Get(&count, `SELECT COUNT(*) FROM `+table); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("%s row count = %d, want 0", table, count)
		}
	}
	assertSnapshotInternalEventUnchanged(t, db, internal)
	if events := readSnapshotOpsEvents(t, db); len(events) != 1 {
		t.Fatalf("ops events = %+v, want 1", events)
	}
}

func TestRecordOpsAuditFailureReturnsAPIError(t *testing.T) {
	service, db := newTestService(t, nil)
	rejectSnapshotOpsAudit(t, db)
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
	_, err := service.RecordOpsAudit(ctx, testRecordOpsAuditRequest("knowledge_profile.audit_failure"))
	assertRecordOpsAuditError(t, err, apierr.CodeFactStoreUnavailable)
	var envelope *apierr.Error
	if !errors.As(err, &envelope) || envelope.RequestID != "request-1" || !strings.Contains(envelope.Message, "audit unavailable") {
		t.Fatalf("audit failure error = %#v, want request ID and cause", err)
	}
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM events WHERE tenant_id=?`, store.OpsTenantID); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("failed audit appended %d ops events", count)
	}
}

func testRecordOpsAuditRequest(event string) *workerv1.RecordOpsAuditRequest {
	return &workerv1.RecordOpsAuditRequest{
		Context:       testRequestContext(),
		Event:         event,
		SchemaVersion: serviceSchemaVersion,
	}
}

func assertRecordOpsAuditError(t *testing.T, err error, want apierr.Code) {
	t.Helper()
	var envelope *apierr.Error
	if !errors.As(err, &envelope) {
		t.Fatalf("error = %T %v, want *apierr.Error", err, err)
	}
	if envelope.Code != want {
		t.Fatalf("error code = %q, want %q", envelope.Code, want)
	}
}
