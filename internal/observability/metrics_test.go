package observability

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMetricsNamesBucketsAndLowCardinality(t *testing.T) {
	telemetry, err := New(Config{TraceJSONL: filepath.Join(t.TempDir(), "traces.jsonl"), ServiceName: "qaqd"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	telemetry.ObserveHTTP("search", "post", "2xx", 1500*time.Millisecond)
	telemetry.ObserveHTTP("search?token=cardinality-secret", "TRACE?token=cardinality-secret", "200", time.Second)
	telemetry.ObserveGRPC("/qaq.index.v1.IndexService/Search", "OK", 25*time.Millisecond)
	telemetry.ObserveGRPC("/qaq.worker.v1.WorkerCommand/SubmitJob", "OK", 25*time.Millisecond)
	telemetry.ObserveGRPC("/qaq.index.v1.IndexService/cardinality-secret", "not-a-status", time.Second)
	telemetry.ObserveJobStage("embed", "ok", 40*time.Millisecond)
	telemetry.ObserveJobStage("embed?token=cardinality-secret", "500", time.Second)
	telemetry.SetJobsBacklog(3)
	telemetry.SetJobsClaimable(2)
	telemetry.SetWALBytes(4096)
	telemetry.SetStorageBytes("sqlite", 8192)
	telemetry.SetStorageBytes("sqlite?token=cardinality-secret", 1024)
	telemetry.SetRecallEngineCache(2, 3)
	telemetry.SetRecallEngineCache(2, 3)
	telemetry.SetEmbeddingTokens(7, 9)
	telemetry.SetEmbeddingTokens(7, 9)

	metrics := scrapeMetrics(t, telemetry)
	for _, name := range []string{
		"qaq_up", "qaq_build_info", "qaq_trace_spans_total", "qaq_trace_export_errors_total",
		"qaq_http_requests_total", "qaq_http_request_duration_seconds",
		"qaq_grpc_requests_total", "qaq_grpc_request_duration_seconds",
		"qaq_job_stage_duration_seconds", "qaq_jobs_backlog", "qaq_jobs_claimable",
		"qaq_sqlite_wal_bytes", "qaq_storage_bytes", "qaq_recall_engine_cache_hits_total",
		"qaq_recall_engine_cache_misses_total", "qaq_embedding_tokens_total",
		"qaq_process_cpu_seconds_total", "qaq_process_resident_memory_bytes",
	} {
		if !strings.Contains(metrics, name) {
			t.Fatalf("metric %s is missing", name)
		}
	}
	for _, bucket := range []string{`le="0.005"`, `le="2.5"`, `le="1800"`, `le="+Inf"`} {
		if !strings.Contains(metrics, "qaq_http_request_duration_seconds_bucket{") || !strings.Contains(metrics, bucket) {
			t.Fatalf("histogram bucket %s is missing", bucket)
		}
	}
	if !strings.Contains(metrics, `qaq_http_request_duration_seconds_bucket{method="POST",operation="search",service="qaqd",le="2.5"} 1`) {
		t.Fatal("histogram bucket counts are not cumulative")
	}
	if !strings.Contains(metrics, `qaq_http_request_duration_seconds_count{method="POST",operation="search",service="qaqd"} 1`) {
		t.Fatal("histogram count is incorrect")
	}
	for _, label := range []string{
		`operation="other"`, `method="other"`, `status_class="other"`,
		`stage="other"`, `component="other"`, `status_code="other"`,
	} {
		if !strings.Contains(metrics, label) {
			t.Fatalf("unknown label did not collapse to other: %s", label)
		}
	}
	for _, sample := range []string{
		`qaq_jobs_backlog{service="qaqd"} 3`,
		`qaq_jobs_claimable{service="qaqd"} 2`,
		`qaq_sqlite_wal_bytes{service="qaqd"} 4096`,
		`qaq_storage_bytes{component="sqlite",service="qaqd"} 8192`,
		`qaq_grpc_requests_total{method="/qaq.worker.v1.WorkerCommand/SubmitJob",service="qaqd",status_code="OK"} 1`,
		`qaq_recall_engine_cache_hits_total{service="qaqd"} 2`,
		`qaq_recall_engine_cache_misses_total{service="qaqd"} 3`,
		`qaq_embedding_tokens_total{kind="prompt",service="qaqd"} 7`,
		`qaq_embedding_tokens_total{kind="total",service="qaqd"} 9`,
	} {
		if !strings.Contains(metrics, sample) {
			t.Fatalf("metric sample %s is missing", sample)
		}
	}
	if strings.Contains(metrics, "cardinality-secret") {
		t.Fatal("raw label value leaked into metrics")
	}
	for _, line := range strings.Split(metrics, "\n") {
		if strings.HasPrefix(line, "qaq_build_info") || strings.HasPrefix(line, "#") {
			continue
		}
		for _, forbidden := range []string{"request_id=", "trace_id=", "tenant_id=", "project_id=", "query=", "token=", "hash="} {
			if strings.Contains(line, forbidden) {
				t.Fatalf("sensitive label %q found in %s", forbidden, line)
			}
		}
	}
	for _, name := range []string{"qaq_process_cpu_seconds_total", "qaq_process_resident_memory_bytes"} {
		line := metricLine(metrics, name)
		if line == "" {
			t.Fatalf("process metric %s is missing", name)
		}
		value, err := strconv.ParseFloat(strings.Fields(line)[1], 64)
		if err != nil || value < 0 {
			t.Fatalf("process metric %s has invalid value %q", name, line)
		}
	}
}

func TestMetricsRegistryConcurrentAccess(t *testing.T) {
	telemetry, err := New(Config{TraceJSONL: filepath.Join(t.TempDir(), "traces.jsonl"), ServiceName: "qaqd"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	var wait sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wait.Add(1)
		go func(worker int) {
			defer wait.Done()
			for iteration := 0; iteration < 100; iteration++ {
				telemetry.ObserveHTTP(fmt.Sprintf("unknown-%d-%d", worker, iteration), http.MethodGet, "2xx", time.Millisecond)
				telemetry.SetJobsBacklog(float64(iteration))
				if iteration%10 == 0 {
					recorder := httptest.NewRecorder()
					telemetry.MetricsHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
				}
			}
		}(worker)
	}
	wait.Wait()
}

func scrapeMetrics(t *testing.T, telemetry *Telemetry) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	telemetry.MetricsHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("metrics status = %d", recorder.Code)
	}
	return recorder.Body.String()
}

func metricLine(metrics, name string) string {
	for _, line := range strings.Split(metrics, "\n") {
		if strings.HasPrefix(line, name+"{") || strings.HasPrefix(line, name+" ") {
			return line
		}
	}
	return ""
}
