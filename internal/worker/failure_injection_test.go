package worker

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/ingest"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

type failingEmbedder struct{}

func (failingEmbedder) Embed(context.Context, string) ([]float32, error) {
	return nil, errors.New("embedding provider unavailable")
}
func (failingEmbedder) EmbedBatch(context.Context, []string) ([][]float32, error) {
	return nil, errors.New("embedding provider unavailable")
}
func (failingEmbedder) Model() string  { return "failing-model" }
func (failingEmbedder) Dimension() int { return 4 }

func TestEmbeddingFailureDoesNotPublishSnapshot(t *testing.T) {
	db, err := store.OpenRW(filepath.Join(t.TempDir(), "qaq.db"), 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(db, nil, ingest.NewService(db, failingEmbedder{}, ""), nil,
		filepath.Join(t.TempDir(), "snapshots"), "failing-model", 4)
	if err != nil {
		t.Fatal(err)
	}
	service.maxAttempts = 1
	response, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_INGEST,
		IdempotencyKey: "embedding-failure",
		Payload:        testIngestPayload(),
		SchemaVersion:  serviceSchemaVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	job := processSubmittedTestJob(t, service, response.GetJobId())
	if job.Status != jobs.JobStateFailed {
		t.Fatalf("job = %+v, want failed", job)
	}
	var count int
	if err := db.RO().Get(&count, `SELECT COUNT(*) FROM active_snapshots`); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("active snapshot count = %d, want 0", count)
	}
}

func TestExpiredJobLeaseCanBeReclaimed(t *testing.T) {
	service, _ := newTestService(t, nil)
	response, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_INGEST,
		IdempotencyKey: "lease-recovery",
		Payload:        testIngestPayload(),
		SchemaVersion:  serviceSchemaVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	first, ok, err := service.jobStore.ClaimJobWithLease(context.Background(), "worker-1", time.Now(), time.Millisecond)
	if err != nil || !ok || first.ID != response.GetJobId() {
		t.Fatalf("first claim = %+v ok=%v err=%v", first, ok, err)
	}
	time.Sleep(5 * time.Millisecond)
	second, ok, err := service.jobStore.ClaimJobWithLease(context.Background(), "worker-2", time.Now(), time.Second)
	if err != nil || !ok || second.ID != response.GetJobId() {
		t.Fatalf("second claim = %+v ok=%v err=%v", second, ok, err)
	}
	if second.LeaseOwner != "worker-2" {
		t.Fatalf("lease owner = %q, want worker-2", second.LeaseOwner)
	}
}
