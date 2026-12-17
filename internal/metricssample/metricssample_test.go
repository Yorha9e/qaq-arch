package metricssample

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/observability"
)

type fakeJobStore struct {
	backlog      atomic.Int64
	claimable    atomic.Int64
	backlogErr   error
	claimableErr error
	calls        atomic.Int64
}

func (f *fakeJobStore) CountJobBacklog(context.Context) (int64, error) {
	f.calls.Add(1)
	return f.backlog.Load(), f.backlogErr
}

func (f *fakeJobStore) CountClaimableJobs(context.Context) (int64, error) {
	f.calls.Add(1)
	return f.claimable.Load(), f.claimableErr
}

type fakeUsageReporter struct {
	prompt atomic.Uint64
	total  atomic.Uint64
}

func (f *fakeUsageReporter) Usage() embed.TokenUsage {
	return embed.TokenUsage{PromptTokens: f.prompt.Load(), TotalTokens: f.total.Load()}
}

func TestRunSamplesImmediatelyAndPeriodically(t *testing.T) {
	root := t.TempDir()
	databasePath := filepath.Join(root, "qaq.db")
	snapshotRoot := filepath.Join(root, "snapshots")
	uploadRoot := filepath.Join(root, "uploads")
	writeFile(t, databasePath, 13)
	writeFile(t, databasePath+"-wal", 7)
	writeFile(t, filepath.Join(snapshotRoot, "one.bin"), 17)
	writeFile(t, filepath.Join(uploadRoot, "upload.bin"), 23)

	telemetry := newTelemetry(t)
	jobs := &fakeJobStore{}
	jobs.backlog.Store(4)
	jobs.claimable.Store(2)
	usage := &fakeUsageReporter{}
	usage.prompt.Store(11)
	usage.total.Store(13)
	config := Config{
		DatabasePath:  databasePath,
		SnapshotRoot:  snapshotRoot,
		UploadRoot:    uploadRoot,
		JobStore:      jobs,
		UsageReporter: usage,
	}
	cancel, done := startSampler(t, telemetry, config, 10*time.Millisecond, 15*time.Millisecond)

	waitForMetric(t, telemetry, `qaq_jobs_backlog{service="qaq-worker"} 4`)
	waitForMetric(t, telemetry, `qaq_jobs_claimable{service="qaq-worker"} 2`)
	waitForMetric(t, telemetry, `qaq_embedding_tokens_total{kind="prompt",service="qaq-worker"} 11`)
	waitForMetric(t, telemetry, `qaq_embedding_tokens_total{kind="total",service="qaq-worker"} 13`)
	waitForMetric(t, telemetry, `qaq_sqlite_wal_bytes{service="qaq-worker"} 7`)
	waitForMetric(t, telemetry, `qaq_storage_bytes{component="sqlite",service="qaq-worker"} 13`)
	waitForMetric(t, telemetry, `qaq_storage_bytes{component="artifacts",service="qaq-worker"} 17`)
	waitForMetric(t, telemetry, `qaq_storage_bytes{component="uploads",service="qaq-worker"} 23`)

	jobs.backlog.Store(6)
	jobs.claimable.Store(3)
	usage.prompt.Store(19)
	usage.total.Store(23)
	writeFile(t, databasePath+"-wal", 9)
	writeFile(t, filepath.Join(snapshotRoot, "two.bin"), 19)
	waitForMetric(t, telemetry, `qaq_jobs_backlog{service="qaq-worker"} 6`)
	waitForMetric(t, telemetry, `qaq_jobs_claimable{service="qaq-worker"} 3`)
	waitForMetric(t, telemetry, `qaq_embedding_tokens_total{kind="total",service="qaq-worker"} 23`)
	waitForMetric(t, telemetry, `qaq_sqlite_wal_bytes{service="qaq-worker"} 9`)
	waitForMetric(t, telemetry, `qaq_storage_bytes{component="artifacts",service="qaq-worker"} 36`)

	cancel()
	waitForDone(t, done)
}

func TestRunContinuesAfterIndividualSampleErrors(t *testing.T) {
	root := t.TempDir()
	notADirectory := filepath.Join(root, "snapshot-file")
	writeFile(t, notADirectory, 5)
	telemetry := newTelemetry(t)
	jobs := &fakeJobStore{backlogErr: errors.New("backlog unavailable")}
	jobs.claimable.Store(3)
	usage := &fakeUsageReporter{}
	usage.prompt.Store(7)
	usage.total.Store(9)
	cancel, done := startSampler(t, telemetry, Config{
		DatabasePath:  filepath.Join(root, "missing.db"),
		SnapshotRoot:  notADirectory,
		JobStore:      jobs,
		UsageReporter: usage,
	}, 10*time.Millisecond, 15*time.Millisecond)

	waitForMetric(t, telemetry, `qaq_jobs_claimable{service="qaq-worker"} 3`)
	waitForMetric(t, telemetry, `qaq_embedding_tokens_total{kind="total",service="qaq-worker"} 9`)
	waitForMetric(t, telemetry, `qaq_sqlite_wal_bytes{service="qaq-worker"} 0`)
	deadline := time.Now().Add(2 * time.Second)
	for jobs.calls.Load() < 4 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if jobs.calls.Load() < 4 {
		t.Fatalf("job sampler stopped after errors: calls = %d", jobs.calls.Load())
	}

	cancel()
	waitForDone(t, done)
}

func TestRunWithCanceledContextDoesNotSample(t *testing.T) {
	telemetry := newTelemetry(t)
	jobs := &fakeJobStore{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		run(ctx, telemetry, Config{JobStore: jobs}, time.Millisecond, time.Millisecond)
		close(done)
	}()
	waitForDone(t, done)
	if jobs.calls.Load() != 0 {
		t.Fatalf("canceled sampler made %d job-store calls", jobs.calls.Load())
	}
}

func newTelemetry(t *testing.T) *observability.Telemetry {
	t.Helper()
	telemetry, err := observability.New(observability.Config{
		TraceJSONL:  filepath.Join(t.TempDir(), "traces.jsonl"),
		ServiceName: "qaq-worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	return telemetry
}

func startSampler(t *testing.T, telemetry *observability.Telemetry, config Config, jobPeriod, storagePeriod time.Duration) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		run(ctx, telemetry, config, jobPeriod, storagePeriod)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		waitForDone(t, done)
	})
	return cancel, done
}

func waitForDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("sampler did not stop after cancellation")
	}
}

func waitForMetric(t *testing.T, telemetry *observability.Telemetry, sample string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(scrapeMetrics(telemetry), sample) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("metric sample %q was not observed; metrics:\n%s", sample, scrapeMetrics(telemetry))
}

func scrapeMetrics(telemetry *observability.Telemetry) string {
	recorder := httptest.NewRecorder()
	telemetry.MetricsHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return recorder.Body.String()
}

func writeFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
}
