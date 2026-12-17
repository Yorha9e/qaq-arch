package worker

import (
	"context"
	"errors"
	"testing"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"google.golang.org/protobuf/proto"
)

func TestSubmitJobCopiesKnowledgeProfileIdentityIntoRequestHash(t *testing.T) {
	service, _ := newTestService(t, nil)
	capturing := &capturingJobStore{JobStore: service.jobStore}
	service.jobStore = capturing

	request := &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_FEEDBACK,
		IdempotencyKey: "profile-identity-key",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "feedback-v1",
			TypedPayload:  &workerv1.JobPayload_Feedback{Feedback: &workerv1.FeedbackPayload{Type: "up"}},
		},
		SchemaVersion: serviceSchemaVersion,
	}
	request.Context.KnowledgeProfileId = "engineering_v1"
	request.Context.KnowledgeProfileVersion = "1.0.0"
	request.Context.KnowledgeConfigHash = "profile-config-1"
	if _, err := service.SubmitJob(context.Background(), request); err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	if capturing.job.KnowledgeProfileID != "engineering_v1" ||
		capturing.job.KnowledgeProfileVersion != "1.0.0" ||
		capturing.job.KnowledgeConfigHash != "profile-config-1" {
		t.Fatalf("submitted job knowledge profile identity = %+v", capturing.job)
	}

	conflictRequest := proto.Clone(request).(*workerv1.SubmitJobRequest)
	conflictContext := proto.Clone(request.Context).(*commonv1.RequestContext)
	conflictContext.KnowledgeConfigHash = "profile-config-2"
	conflictRequest.Context = conflictContext
	if _, err := service.SubmitJob(context.Background(), conflictRequest); err == nil {
		t.Fatal("different knowledge profile config hash with the same idempotency key succeeded")
	} else {
		var known *apierr.Error
		if !errors.As(err, &known) || known.Code != apierr.CodeIdempotencyConflict {
			t.Fatalf("conflict error = %v, want %q", err, apierr.CodeIdempotencyConflict)
		}
	}
}

type capturingJobStore struct {
	store.JobStore
	job jobs.Job
}

func (s *capturingJobStore) SubmitJob(ctx context.Context, job jobs.Job) (jobs.Job, bool, error) {
	s.job = job
	return s.JobStore.SubmitJob(ctx, job)
}
