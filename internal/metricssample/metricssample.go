// Package metricssample periodically refreshes filesystem and process metrics.
package metricssample

import (
	"context"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/observability"
)

const (
	jobInterval     = 5 * time.Second
	storageInterval = 30 * time.Second
)

// JobStore provides read-only job counts for the worker metrics sampler.
type JobStore interface {
	CountJobBacklog(context.Context) (int64, error)
	CountClaimableJobs(context.Context) (int64, error)
}

// Config identifies the storage paths and optional metric sources to sample.
type Config struct {
	DatabasePath  string
	SnapshotRoot  string
	UploadRoot    string
	JobStore      JobStore
	UsageReporter embed.UsageReporter
}

// Run samples immediately, then refreshes job/WAL/token metrics every five
// seconds and storage-directory metrics every thirty seconds until ctx is done.
// Individual sampling failures are logged and do not stop future samples.
func Run(ctx context.Context, telemetry *observability.Telemetry, config Config) {
	run(ctx, telemetry, config, jobInterval, storageInterval)
}

func run(ctx context.Context, telemetry *observability.Telemetry, config Config, jobPeriod, storagePeriod time.Duration) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}

	logger := telemetry.Logger()
	logSampleError := func(operation string, err error) {
		if err != nil {
			logger.Error("metric sample failed", "operation", operation, "error", err)
		}
	}

	sampleWAL := func() {
		if config.DatabasePath == "" {
			telemetry.SetWALBytes(0)
			return
		}
		size, err := observability.FileSize(config.DatabasePath + "-wal")
		logSampleError("wal", err)
		if err == nil {
			telemetry.SetWALBytes(float64(size))
		}
	}
	sampleJobs := func() {
		if config.JobStore == nil {
			return
		}
		backlog, err := config.JobStore.CountJobBacklog(ctx)
		logSampleError("jobs_backlog", err)
		if err == nil {
			telemetry.SetJobsBacklog(float64(backlog))
		}
		claimable, err := config.JobStore.CountClaimableJobs(ctx)
		logSampleError("jobs_claimable", err)
		if err == nil {
			telemetry.SetJobsClaimable(float64(claimable))
		}
	}
	sampleTokens := func() {
		if config.UsageReporter == nil {
			return
		}
		usage := config.UsageReporter.Usage()
		telemetry.SetEmbeddingTokens(usage.PromptTokens, usage.TotalTokens)
	}
	sampleStorage := func() {
		logSampleError("storage", telemetry.SampleStorage(config.DatabasePath, config.SnapshotRoot, config.UploadRoot))
	}

	sampleWAL()
	sampleJobs()
	sampleTokens()
	sampleStorage()

	jobTicker := time.NewTicker(jobPeriod)
	defer jobTicker.Stop()
	storageTicker := time.NewTicker(storagePeriod)
	defer storageTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-jobTicker.C:
			sampleWAL()
			sampleJobs()
			sampleTokens()
		case <-storageTicker.C:
			sampleStorage()
		}
	}
}
