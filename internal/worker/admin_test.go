package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
)

func TestRetryJobAllowsAdminServicesAcrossActors(t *testing.T) {
	for _, identity := range []string{transport.ServiceQAQD, "qaq-admin", "qaqctl"} {
		t.Run(identity, func(t *testing.T) {
			service, db := newTestService(t, nil)
			jobID := submitFailedTestJob(t, service, "retry-"+identity)
			requestCtx := testRequestContext()
			requestCtx.ActorOrServiceIdentity = "request-user"
			requestCtx.RequestId = "retry-" + identity
			ctx := transport.WithServiceIdentity(context.Background(), identity)

			response, err := service.RetryJob(ctx, &workerv1.RetryJobRequest{
				Context:       requestCtx,
				JobId:         jobID,
				Reason:        "sensitive retry reason",
				SchemaVersion: serviceSchemaVersion,
			})
			if err != nil {
				t.Fatalf("RetryJob as %q: %v", identity, err)
			}
			if response.GetJob().GetJobId() != jobID || response.GetJob().GetStatus() != workerv1.JobState_JOB_STATE_VALIDATING {
				t.Fatalf("retry response = %+v", response.GetJob())
			}
			if response.GetJob().GetContext().GetActorOrServiceIdentity() != "actor-1" {
				t.Fatalf("job owner = %q, want actor-1", response.GetJob().GetContext().GetActorOrServiceIdentity())
			}

			events := readSnapshotOpsEvents(t, db)
			if len(events) != 2 || events[0].Event != adminJobRetryRequested || events[1].Event != adminJobRetryApplied {
				t.Fatalf("retry audit events = %+v", events)
			}
			for _, event := range events {
				if event.Actor != "request-user" || event.Details["actor"] != "request-user" || event.Details["service_identity"] != identity || event.Details["job_id"] != jobID {
					t.Fatalf("retry audit identity = %+v", event)
				}
			}
			assertOpsAuditExcludesText(t, db, "sensitive retry reason")
			if err := store.VerifyChain(context.Background(), db, store.OpsTenantID); err != nil {
				t.Fatalf("VerifyChain ops: %v", err)
			}
		})
	}
}

func TestRetryJobRejectsUnauthorizedPeers(t *testing.T) {
	service, db := newTestService(t, nil)
	jobID := submitFailedTestJob(t, service, "retry-unauthorized")
	for _, identity := range []string{transport.ServiceQAQWorker, transport.ServiceQAQIndex, "unknown-service"} {
		t.Run(identity, func(t *testing.T) {
			ctx := transport.WithServiceIdentity(context.Background(), identity)
			_, err := service.RetryJob(ctx, &workerv1.RetryJobRequest{
				Context:       testRequestContext(),
				JobId:         jobID,
				Reason:        "not allowed",
				SchemaVersion: serviceSchemaVersion,
			})
			assertWorkerErrorCode(t, err, apierr.CodeForbidden)
			assertTestJobStatus(t, service, jobID, jobs.JobStateFailed)
			if events := readSnapshotOpsEvents(t, db); len(events) != 0 {
				t.Fatalf("unauthorized retry appended ops events: %+v", events)
			}
		})
	}
}

func TestRetryJobRejectsCrossTenant(t *testing.T) {
	service, db := newTestService(t, nil)
	jobID := submitFailedTestJob(t, service, "retry-cross-tenant")
	requestCtx := testRequestContext()
	requestCtx.TenantId = "tenant-2"
	requestCtx.ActorOrServiceIdentity = "request-user"
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)

	_, err := service.RetryJob(ctx, &workerv1.RetryJobRequest{
		Context:       requestCtx,
		JobId:         jobID,
		Reason:        "cross tenant",
		SchemaVersion: serviceSchemaVersion,
	})
	assertWorkerErrorCode(t, err, apierr.CodeNotFound)
	assertTestJobStatus(t, service, jobID, jobs.JobStateFailed)
	if events := readSnapshotOpsEvents(t, db); len(events) != 0 {
		t.Fatalf("cross-tenant retry appended ops events: %+v", events)
	}
}

func TestRetryJobRequestedAuditFailurePreventsMutation(t *testing.T) {
	service, db := newTestService(t, nil)
	jobID := submitFailedTestJob(t, service, "retry-requested-audit-failure")
	rejectSnapshotOpsEventAudit(t, db, adminJobRetryRequested)
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)

	_, err := service.RetryJob(ctx, &workerv1.RetryJobRequest{
		Context:       testRequestContext(),
		JobId:         jobID,
		Reason:        "must not apply",
		SchemaVersion: serviceSchemaVersion,
	})
	assertWorkerErrorCode(t, err, apierr.CodeFactStoreUnavailable)
	assertTestJobStatus(t, service, jobID, jobs.JobStateFailed)
	if events := readSnapshotOpsEvents(t, db); len(events) != 0 {
		t.Fatalf("failed requested audit appended ops events: %+v", events)
	}
}

func TestRetryJobAppliedAuditFailureReportsApplied(t *testing.T) {
	service, db := newTestService(t, nil)
	jobID := submitFailedTestJob(t, service, "retry-applied-audit-failure")
	rejectSnapshotOpsEventAudit(t, db, adminJobRetryApplied)
	requestCtx := testRequestContext()
	requestCtx.ActorOrServiceIdentity = "request-user"
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)

	_, err := service.RetryJob(ctx, &workerv1.RetryJobRequest{
		Context:       requestCtx,
		JobId:         jobID,
		Reason:        "sensitive applied-audit reason",
		SchemaVersion: serviceSchemaVersion,
	})
	assertWorkerErrorCode(t, err, apierr.CodeInternal)
	var envelope *apierr.Error
	if !errors.As(err, &envelope) || envelope.Details["retry_applied"] != true || envelope.Details["error_code"] != adminJobRetryAuditFailedCode {
		t.Fatalf("applied audit error = %#v", envelope)
	}
	assertTestJobStatus(t, service, jobID, jobs.JobStateValidating)
	events := readSnapshotOpsEvents(t, db)
	if len(events) != 2 || events[0].Event != adminJobRetryRequested || events[1].Event != adminJobRetryFailed {
		t.Fatalf("applied audit failure events = %+v", events)
	}
	failed := events[1]
	if failed.Actor != "request-user" || failed.Details["actor"] != "request-user" || failed.Details["service_identity"] != transport.ServiceQAQD || failed.Details["error_code"] != adminJobRetryAuditFailedCode {
		t.Fatalf("failed retry audit = %+v", failed)
	}
	assertOpsAuditExcludesText(t, db, "sensitive applied-audit reason")
	if err := store.VerifyChain(context.Background(), db, store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain ops: %v", err)
	}
}

func TestAdminGetJobAllowsAdminServicesAcrossActors(t *testing.T) {
	service, _ := newTestService(t, nil)
	jobID := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_FEEDBACK, &workerv1.JobPayload{
		SchemaVersion: "feedback-v1",
		TypedPayload:  &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{Type: "down"}},
	}, "admin-get-job").GetJobId()
	for _, identity := range []string{transport.ServiceQAQD, "qaq-admin", "qaqctl"} {
		t.Run(identity, func(t *testing.T) {
			requestCtx := testRequestContext()
			requestCtx.ActorOrServiceIdentity = "request-user"
			ctx := transport.WithServiceIdentity(context.Background(), identity)
			response, err := service.AdminGetJob(ctx, &workerv1.GetJobRequest{
				Context:       requestCtx,
				JobId:         jobID,
				SchemaVersion: serviceSchemaVersion,
			})
			if err != nil {
				t.Fatalf("AdminGetJob as %q: %v", identity, err)
			}
			if response.GetJob().GetJobId() != jobID {
				t.Fatalf("AdminGetJob job = %+v", response.GetJob())
			}
		})
	}
}

func TestAdminGetJobRejectsCrossTenantAndUnauthorizedPeers(t *testing.T) {
	service, _ := newTestService(t, nil)
	jobID := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_FEEDBACK, &workerv1.JobPayload{
		SchemaVersion: "feedback-v1",
		TypedPayload:  &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{Type: "down"}},
	}, "admin-get-job-denied").GetJobId()

	requestCtx := testRequestContext()
	requestCtx.TenantId = "tenant-2"
	requestCtx.ActorOrServiceIdentity = "request-user"
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
	_, err := service.AdminGetJob(ctx, &workerv1.GetJobRequest{
		Context: requestCtx, JobId: jobID, SchemaVersion: serviceSchemaVersion,
	})
	assertWorkerErrorCode(t, err, apierr.CodeNotFound)

	for _, identity := range []string{transport.ServiceQAQWorker, transport.ServiceQAQIndex, "unknown-service"} {
		t.Run(identity, func(t *testing.T) {
			ctx := transport.WithServiceIdentity(context.Background(), identity)
			_, err := service.AdminGetJob(ctx, &workerv1.GetJobRequest{
				Context: testRequestContext(), JobId: jobID, SchemaVersion: serviceSchemaVersion,
			})
			assertWorkerErrorCode(t, err, apierr.CodeForbidden)
		})
	}
}

func TestBusinessGetJobRemainsActorScopedForQAQD(t *testing.T) {
	service, _ := newTestService(t, nil)
	jobID := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_FEEDBACK, &workerv1.JobPayload{
		SchemaVersion: "feedback-v1",
		TypedPayload:  &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{Type: "down"}},
	}, "business-get-job-scope").GetJobId()
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)

	otherActor := testRequestContext()
	otherActor.ActorOrServiceIdentity = "other-actor"
	_, err := service.GetJob(ctx, &workerv1.GetJobRequest{
		Context: otherActor, JobId: jobID, SchemaVersion: serviceSchemaVersion,
	})
	assertWorkerErrorCode(t, err, apierr.CodeNotFound)

	response, err := service.GetJob(ctx, &workerv1.GetJobRequest{
		Context: testRequestContext(), JobId: jobID, SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("GetJob as owner: %v", err)
	}
	if response.GetJob().GetJobId() != jobID {
		t.Fatalf("GetJob job = %+v", response.GetJob())
	}
}

func submitFailedTestJob(t *testing.T, service *Service, key string) string {
	t.Helper()
	jobID := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_FEEDBACK, &workerv1.JobPayload{
		SchemaVersion: "feedback-v1",
		TypedPayload:  &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{Type: "down"}},
	}, key).GetJobId()
	now := time.Now().UTC().UnixNano()
	if _, err := service.db.RW().Exec(`UPDATE jobs SET status=?, stage=?, finished_at=?, revision=revision+1, updated_at=? WHERE id=?`,
		jobs.JobStateFailed, jobs.JobStateFailed, now, now, jobID); err != nil {
		t.Fatalf("mark job failed: %v", err)
	}
	return jobID
}

func assertTestJobStatus(t *testing.T, service *Service, jobID string, want jobs.JobState) {
	t.Helper()
	job, err := service.jobStore.GetJob(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != want {
		t.Fatalf("job status = %q, want %q", job.Status, want)
	}
}

func assertWorkerErrorCode(t *testing.T, err error, want apierr.Code) {
	t.Helper()
	var envelope *apierr.Error
	if !errors.As(err, &envelope) {
		t.Fatalf("error = %T %v, want *apierr.Error", err, err)
	}
	if envelope.Code != want {
		t.Fatalf("error code = %q, want %q", envelope.Code, want)
	}
}

func assertOpsAuditExcludesText(t *testing.T, db *store.DB, text string) {
	t.Helper()
	rows, err := db.RO().Query(`SELECT payload FROM events WHERE tenant_id=?`, store.OpsTenantID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(payload), text) {
			t.Fatalf("ops audit contains forbidden text: %s", payload)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
