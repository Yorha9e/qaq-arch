package observability

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type metricKind int

const (
	metricCounter metricKind = iota
	metricGauge
	metricHistogram
)

type metricDefinition struct {
	kind metricKind
	help string
}

var metricDefinitions = map[string]metricDefinition{
	"qaq_http_requests_total":              {metricCounter, "Completed HTTP requests."},
	"qaq_http_request_duration_seconds":    {metricHistogram, "HTTP request duration in seconds."},
	"qaq_grpc_requests_total":              {metricCounter, "Completed gRPC requests."},
	"qaq_grpc_request_duration_seconds":    {metricHistogram, "gRPC request duration in seconds."},
	"qaq_job_stage_duration_seconds":       {metricHistogram, "Job stage duration in seconds."},
	"qaq_jobs_backlog":                     {metricGauge, "Current number of queued jobs."},
	"qaq_jobs_claimable":                   {metricGauge, "Current number of claimable jobs."},
	"qaq_sqlite_wal_bytes":                 {metricGauge, "Current SQLite WAL size in bytes."},
	"qaq_storage_bytes":                    {metricGauge, "Current storage usage in bytes."},
	"qaq_recall_engine_cache_hits_total":   {metricCounter, "Recall engine cache hits."},
	"qaq_recall_engine_cache_misses_total": {metricCounter, "Recall engine cache misses."},
	"qaq_embedding_tokens_total":           {metricCounter, "Embedding tokens consumed."},
}

var histogramBuckets = []float64{
	0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10,
	20, 30, 60, 120, 300, 600, 1800,
}

type metricKey struct {
	name   string
	labels string
}

type histogramValue struct {
	count        uint64
	sum          float64
	bucketCounts []uint64
}

type metricValue struct {
	counter   uint64
	gauge     float64
	histogram *histogramValue
}

type metricsRegistry struct {
	mu      sync.RWMutex
	service string
	values  map[metricKey]*metricValue
}

func newMetricsRegistry(service string) *metricsRegistry {
	return &metricsRegistry{service: service, values: make(map[metricKey]*metricValue)}
}

func (r *metricsRegistry) initialize() {
	for _, name := range []string{
		"qaq_jobs_backlog", "qaq_jobs_claimable", "qaq_sqlite_wal_bytes",
	} {
		r.setGauge(name, 0, "service", r.service)
	}
	for _, name := range []string{
		"qaq_recall_engine_cache_hits_total", "qaq_recall_engine_cache_misses_total",
	} {
		r.add(name, 0, "service", r.service)
	}
	r.add("qaq_embedding_tokens_total", 0, "service", r.service, "kind", "prompt")
	r.add("qaq_embedding_tokens_total", 0, "service", r.service, "kind", "total")
}

func (r *metricsRegistry) addCounter(name string, labels ...string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := makeMetricKey(name, labels...)
	value := r.valueLocked(key, name)
	value.counter++
}

func (r *metricsRegistry) setGauge(name string, value float64, labels ...string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := makeMetricKey(name, labels...)
	r.valueLocked(key, name).gauge = nonNegativeFloat(value)
}

func (r *metricsRegistry) observe(name string, duration time.Duration, labels ...string) {
	if r == nil {
		return
	}
	seconds := duration.Seconds()
	if seconds < 0 {
		seconds = 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := makeMetricKey(name, labels...)
	value := r.valueLocked(key, name)
	if value.histogram == nil {
		value.histogram = &histogramValue{bucketCounts: make([]uint64, len(histogramBuckets))}
	}
	value.histogram.count++
	value.histogram.sum += seconds
	for index, bucket := range histogramBuckets {
		if seconds <= bucket {
			value.histogram.bucketCounts[index]++
			break
		}
	}
}

func (r *metricsRegistry) valueLocked(key metricKey, name string) *metricValue {
	if value, ok := r.values[key]; ok {
		return value
	}
	value := &metricValue{}
	if metricDefinitions[name].kind == metricHistogram {
		value.histogram = &histogramValue{bucketCounts: make([]uint64, len(histogramBuckets))}
	}
	r.values[key] = value
	return value
}

type metricSnapshot struct {
	key   metricKey
	value metricValue
}

func (r *metricsRegistry) snapshot() []metricSnapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	keys := make([]metricKey, 0, len(r.values))
	for key := range r.values {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].name == keys[j].name {
			return keys[i].labels < keys[j].labels
		}
		return keys[i].name < keys[j].name
	})
	snapshots := make([]metricSnapshot, 0, len(keys))
	for _, key := range keys {
		value := *r.values[key]
		if value.histogram != nil {
			histogram := *value.histogram
			histogram.bucketCounts = append([]uint64(nil), value.histogram.bucketCounts...)
			value.histogram = &histogram
		}
		snapshots = append(snapshots, metricSnapshot{key: key, value: value})
	}
	return snapshots
}

func (r *metricsRegistry) render(w io.Writer) {
	if r == nil {
		return
	}
	currentName := ""
	for _, snapshot := range r.snapshot() {
		key := snapshot.key
		if key.name != currentName {
			currentName = key.name
			definition := metricDefinitions[currentName]
			_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", currentName, definition.help, currentName, metricKindName(definition.kind))
		}
		value := snapshot.value
		switch metricDefinitions[key.name].kind {
		case metricCounter:
			_, _ = fmt.Fprintf(w, "%s%s %d\n", key.name, renderedLabels(key.labels), value.counter)
		case metricGauge:
			_, _ = fmt.Fprintf(w, "%s%s %s\n", key.name, renderedLabels(key.labels), formatFloat(value.gauge))
		case metricHistogram:
			renderHistogram(w, key, value.histogram)
		}
	}
}

func renderHistogram(w io.Writer, key metricKey, histogram *histogramValue) {
	cumulative := uint64(0)
	for index, bucket := range histogramBuckets {
		cumulative += histogram.bucketCounts[index]
		_, _ = fmt.Fprintf(w, "%s_bucket{%sle=%q} %d\n", key.name, labelsWithSuffix(key.labels), strconv.FormatFloat(bucket, 'g', -1, 64), cumulative)
	}
	_, _ = fmt.Fprintf(w, "%s_bucket{%sle=\"+Inf\"} %d\n", key.name, labelsWithSuffix(key.labels), histogram.count)
	_, _ = fmt.Fprintf(w, "%s_sum%s %s\n", key.name, renderedLabels(key.labels), formatFloat(histogram.sum))
	_, _ = fmt.Fprintf(w, "%s_count%s %d\n", key.name, renderedLabels(key.labels), histogram.count)
}

func metricKindName(kind metricKind) string {
	switch kind {
	case metricCounter:
		return "counter"
	case metricGauge:
		return "gauge"
	default:
		return "histogram"
	}
}

func makeMetricKey(name string, labels ...string) metricKey {
	if len(labels)%2 != 0 {
		labels = labels[:len(labels)-1]
	}
	type labelPair struct{ name, value string }
	pairs := make([]labelPair, 0, len(labels)/2)
	for index := 0; index+1 < len(labels); index += 2 {
		pairs = append(pairs, labelPair{name: labels[index], value: labels[index+1]})
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].name < pairs[j].name })
	var builder strings.Builder
	for index, pair := range pairs {
		if index > 0 {
			builder.WriteByte(',')
		}
		builder.WriteString(pair.name)
		builder.WriteByte('=')
		builder.WriteString(strconv.Quote(pair.value))
	}
	return metricKey{name: name, labels: builder.String()}
}

func renderedLabels(labels string) string {
	if labels == "" {
		return ""
	}
	return "{" + labels + "}"
}

func labelsWithSuffix(labels string) string {
	if labels == "" {
		return ""
	}
	return labels + ","
}

func formatFloat(value float64) string {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return "0"
	}
	return strconv.FormatFloat(value, 'g', -1, 64)
}

func nonNegativeFloat(value float64) float64 {
	if value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return value
}

func (t *Telemetry) renderMetrics(w io.Writer) {
	service := t.metricService
	if service == "" {
		service = "other"
	}
	up := 0
	if t.ready.Load() {
		up = 1
	}
	_, _ = fmt.Fprintf(w, "# HELP qaq_up Whether the telemetry instance is ready.\n# TYPE qaq_up gauge\nqaq_up %d\n", up)
	_, _ = fmt.Fprintf(w, "# HELP qaq_build_info Build information for this service.\n# TYPE qaq_build_info gauge\nqaq_build_info{environment=%q,service=%q,version=%q} 1\n", safeMetadataLabel(t.environment), service, safeMetadataLabel(t.serviceVersion))
	_, _ = fmt.Fprintf(w, "# HELP qaq_trace_spans_total Completed trace spans.\n# TYPE qaq_trace_spans_total counter\nqaq_trace_spans_total{service=%q,status=\"ok\"} %d\n", service, t.spansOK.Load())
	_, _ = fmt.Fprintf(w, "qaq_trace_spans_total{service=%q,status=\"error\"} %d\n", service, t.spansError.Load())
	_, _ = fmt.Fprintf(w, "# HELP qaq_trace_export_errors_total Failed OTLP span exports.\n# TYPE qaq_trace_export_errors_total counter\nqaq_trace_export_errors_total{service=%q} %d\n", service, t.exportErrors.Load())
	if t.metrics != nil {
		t.metrics.render(w)
	}
	stats := readProcessStats()
	_, _ = fmt.Fprintf(w, "# HELP qaq_process_cpu_seconds_total Total process CPU time in seconds.\n# TYPE qaq_process_cpu_seconds_total counter\nqaq_process_cpu_seconds_total{service=%q} %s\n", service, formatFloat(stats.cpuSeconds))
	_, _ = fmt.Fprintf(w, "# HELP qaq_process_resident_memory_bytes Process resident memory in bytes.\n# TYPE qaq_process_resident_memory_bytes gauge\nqaq_process_resident_memory_bytes{service=%q} %s\n", service, formatFloat(stats.residentBytes))
}

func (t *Telemetry) ObserveHTTP(operation, method, statusClass string, duration time.Duration) {
	if t == nil || t.metrics == nil {
		return
	}
	operation = boundedLabel("operation", operation)
	method = boundedLabel("http_method", method)
	statusClass = boundedLabel("http_status_class", statusClass)
	t.metrics.addCounter("qaq_http_requests_total", "service", t.metricService, "operation", operation, "method", method, "status_class", statusClass)
	t.metrics.observe("qaq_http_request_duration_seconds", duration, "service", t.metricService, "operation", operation, "method", method)
}

func (t *Telemetry) ObserveGRPC(method, statusCode string, duration time.Duration) {
	if t == nil || t.metrics == nil {
		return
	}
	method = boundedLabel("grpc_method", method)
	statusCode = boundedLabel("grpc_status_code", statusCode)
	t.metrics.addCounter("qaq_grpc_requests_total", "service", t.metricService, "method", method, "status_code", statusCode)
	t.metrics.observe("qaq_grpc_request_duration_seconds", duration, "service", t.metricService, "method", method)
}

func (t *Telemetry) ObserveJobStage(stage, statusClass string, duration time.Duration) {
	if t == nil || t.metrics == nil {
		return
	}
	stage = boundedLabel("stage", stage)
	statusClass = boundedLabel("job_status_class", statusClass)
	t.metrics.observe("qaq_job_stage_duration_seconds", duration, "service", t.metricService, "stage", stage, "status_class", statusClass)
}

func (t *Telemetry) SetJobsBacklog(value float64) {
	if t == nil || t.metrics == nil {
		return
	}
	t.metrics.setGauge("qaq_jobs_backlog", value, "service", t.metricService)
}

func (t *Telemetry) SetJobsClaimable(value float64) {
	if t == nil || t.metrics == nil {
		return
	}
	t.metrics.setGauge("qaq_jobs_claimable", value, "service", t.metricService)
}

func (t *Telemetry) SetWALBytes(value float64) {
	if t == nil || t.metrics == nil {
		return
	}
	t.metrics.setGauge("qaq_sqlite_wal_bytes", value, "service", t.metricService)
}

func (t *Telemetry) SetStorageBytes(component string, value float64) {
	if t == nil || t.metrics == nil {
		return
	}
	component = boundedLabel("component", component)
	t.metrics.setGauge("qaq_storage_bytes", value, "service", t.metricService, "component", component)
}

func (t *Telemetry) SetRecallEngineCache(hits, misses uint64) {
	if t == nil || t.metrics == nil {
		return
	}
	t.metrics.setCounter("qaq_recall_engine_cache_hits_total", hits, "service", t.metricService)
	t.metrics.setCounter("qaq_recall_engine_cache_misses_total", misses, "service", t.metricService)
}

func (t *Telemetry) SetEmbeddingTokens(prompt, total uint64) {
	if t == nil || t.metrics == nil {
		return
	}
	t.metrics.setCounter("qaq_embedding_tokens_total", prompt, "service", t.metricService, "kind", "prompt")
	t.metrics.setCounter("qaq_embedding_tokens_total", total, "service", t.metricService, "kind", "total")
}

func (r *metricsRegistry) setCounter(name string, value uint64, labels ...string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := makeMetricKey(name, labels...)
	r.valueLocked(key, name).counter = value
}

func (r *metricsRegistry) add(name string, amount uint64, labels ...string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := makeMetricKey(name, labels...)
	r.valueLocked(key, name).counter += amount
}

var labelAllowlists = map[string]map[string]string{
	"operation": {
		"health": "health", "ready": "ready", "metrics": "metrics", "search": "search",
		"retrieve": "retrieve", "resolve": "resolve", "fetch_evidence": "fetch_evidence",
		"fetch_document": "fetch_document", "job_submit": "job_submit", "job_lookup": "job_lookup",
		"job_get": "job_get", "job_cancel": "job_cancel", "upload_create": "upload_create",
		"upload_file": "upload_file", "upload_commit": "upload_commit", "upload_get": "upload_get",
		"ingest": "ingest", "index": "index", "index_search": "index_search", "index_publish": "index_publish",
		"legacy_ingest": "legacy_ingest", "legacy_retrieve": "legacy_retrieve",
		"legacy_feedback": "legacy_feedback", "legacy_regression": "legacy_regression",
		"legacy_rollback": "legacy_rollback", "legacy_entries": "legacy_entries",
		"migration_reload": "migration_reload", "knowledge_profile_reload": "knowledge_profile_reload",
		"config_reload": "config_reload",
		"admin":         "admin", "rpc": "rpc", "other": "other",
	},
	"http_method": {
		"GET": "GET", "POST": "POST", "PUT": "PUT", "PATCH": "PATCH", "DELETE": "DELETE",
		"HEAD": "HEAD", "OPTIONS": "OPTIONS", "CONNECT": "CONNECT", "TRACE": "TRACE", "OTHER": "other",
	},
	"http_status_class": {
		"1XX": "1xx", "2XX": "2xx", "3XX": "3xx", "4XX": "4xx", "5XX": "5xx", "OTHER": "other",
	},
	"grpc_method": {
		"/qaq.worker.v1.WorkerCommand/SubmitJob":               "/qaq.worker.v1.WorkerCommand/SubmitJob",
		"/qaq.worker.v1.WorkerCommand/CreateUploadSession":     "/qaq.worker.v1.WorkerCommand/CreateUploadSession",
		"/qaq.worker.v1.WorkerCommand/UploadFile":              "/qaq.worker.v1.WorkerCommand/UploadFile",
		"/qaq.worker.v1.WorkerCommand/CommitUpload":            "/qaq.worker.v1.WorkerCommand/CommitUpload",
		"/qaq.worker.v1.WorkerCommand/GetUploadSession":        "/qaq.worker.v1.WorkerCommand/GetUploadSession",
		"/qaq.worker.v1.WorkerCommand/GetJob":                  "/qaq.worker.v1.WorkerCommand/GetJob",
		"/qaq.worker.v1.WorkerCommand/CancelJob":               "/qaq.worker.v1.WorkerCommand/CancelJob",
		"/qaq.worker.v1.WorkerCommand/FindJobByIdempotencyKey": "/qaq.worker.v1.WorkerCommand/FindJobByIdempotencyKey",
		"/qaq.worker.v1.WorkerCommand/RetryJob":                "/qaq.worker.v1.WorkerCommand/RetryJob",
		"/qaq.worker.v1.WorkerCommand/AdminGetJob":             "/qaq.worker.v1.WorkerCommand/AdminGetJob",
		"/qaq.worker.v1.WorkerCommand/RecordOpsAudit":          "/qaq.worker.v1.WorkerCommand/RecordOpsAudit",
		"/qaq.worker.v1.WorkerCommand/ListSnapshotManifests":   "/qaq.worker.v1.WorkerCommand/ListSnapshotManifests",
		"/qaq.worker.v1.WorkerCommand/RebuildIndex":            "/qaq.worker.v1.WorkerCommand/RebuildIndex",
		"/qaq.worker.v1.WorkerCommand/RollbackSnapshot":        "/qaq.worker.v1.WorkerCommand/RollbackSnapshot",
		"/qaq.index.v1.IndexService/Search":                    "/qaq.index.v1.IndexService/Search",
		"/qaq.index.v1.IndexService/FetchEvidence":             "/qaq.index.v1.IndexService/FetchEvidence",
		"/qaq.index.v1.IndexService/FetchDocument":             "/qaq.index.v1.IndexService/FetchDocument",
		"/qaq.index.v1.IndexService/GetSnapshot":               "/qaq.index.v1.IndexService/GetSnapshot",
		"/qaq.index.v1.IndexService/ActivateSnapshot":          "/qaq.index.v1.IndexService/ActivateSnapshot",
		"SubmitJob": "SubmitJob", "CreateUploadSession": "CreateUploadSession", "UploadFile": "UploadFile",
		"CommitUpload": "CommitUpload", "GetUploadSession": "GetUploadSession", "GetJob": "GetJob",
		"CancelJob": "CancelJob", "FindJobByIdempotencyKey": "FindJobByIdempotencyKey", "RetryJob": "RetryJob",
		"AdminGetJob": "AdminGetJob", "RecordOpsAudit": "RecordOpsAudit", "ListSnapshotManifests": "ListSnapshotManifests",
		"RebuildIndex": "RebuildIndex", "RollbackSnapshot": "RollbackSnapshot", "Search": "Search",
		"FetchEvidence": "FetchEvidence", "FetchDocument": "FetchDocument", "GetSnapshot": "GetSnapshot",
		"ActivateSnapshot": "ActivateSnapshot", "other": "other",
	},
	"grpc_status_code": {
		"OK": "OK", "CANCELED": "Canceled", "UNKNOWN": "Unknown", "INVALIDARGUMENT": "InvalidArgument",
		"DEADLINEEXCEEDED": "DeadlineExceeded", "NOTFOUND": "NotFound", "ALREADYEXISTS": "AlreadyExists",
		"PERMISSIONDENIED": "PermissionDenied", "RESOURCEEXHAUSTED": "ResourceExhausted",
		"FAILEDPRECONDITION": "FailedPrecondition", "ABORTED": "Aborted", "OUTOFRANGE": "OutOfRange",
		"UNIMPLEMENTED": "Unimplemented", "INTERNAL": "Internal", "UNAVAILABLE": "Unavailable",
		"DATALOSS": "DataLoss", "UNAUTHENTICATED": "Unauthenticated", "OTHER": "other",
	},
	"stage": {
		"created": "created", "uploading": "uploading", "uploaded": "uploaded",
		"committed": "committed", "validating": "validating", "ingesting": "ingesting",
		"indexing": "indexing", "succeeded": "succeeded", "failed": "failed",
		"partial": "partial", "cancelled": "cancelled", "queued": "queued",
		"running": "running", "upload": "upload", "download": "download",
		"parse": "parse", "chunk": "chunk", "embed": "embed", "index_write": "index_write",
		"index_publish": "index_publish", "resolve": "resolve", "migration": "migration",
		"backfill": "backfill", "finalize": "finalize", "dead_letter": "dead_letter",
		"other": "other",
	},
	"job_status_class": {
		"OK": "ok", "ERROR": "error", "SUCCESS": "success", "FAILURE": "failure",
		"TIMEOUT": "timeout", "CANCELED": "canceled", "SKIPPED": "skipped", "OTHER": "other",
	},
	"component": {
		"sqlite": "sqlite", "wal": "wal", "artifacts": "artifacts", "traces": "traces",
		"cache": "cache", "uploads": "uploads", "index": "index", "other": "other",
	},
}

func boundedLabel(kind, value string) string {
	value = strings.TrimSpace(value)
	switch kind {
	case "operation", "stage", "component":
		value = strings.ToLower(value)
	case "http_method", "http_status_class", "job_status_class":
		value = strings.ToUpper(value)
	case "grpc_status_code":
		value = strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(value, "_", ""), " ", ""))
	}
	if canonical, ok := labelAllowlists[kind][value]; ok {
		return canonical
	}
	return "other"
}

func safeMetadataLabel(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if len(value) > 64 {
		return "other"
	}
	for _, character := range value {
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') || strings.ContainsRune("_.:-+", character) {
			continue
		}
		return "other"
	}
	return value
}
