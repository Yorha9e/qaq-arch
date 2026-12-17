package indexserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/index"
	"github.com/Yorha9e/qaq-arch/internal/observability"
	"github.com/Yorha9e/qaq-arch/internal/transport"
)

type indexTraceRecord struct {
	Kind      string         `json:"kind"`
	RequestID string         `json:"request_id"`
	TraceID   string         `json:"trace_id"`
	TenantID  string         `json:"tenant_id"`
	ProjectID string         `json:"project_id"`
	Actor     string         `json:"actor_or_service_identity"`
	Status    string         `json:"status"`
	Fields    map[string]any `json:"fields"`
}

type telemetryBackend struct {
	active           *index.Snapshot
	searchResponse   *indexv1.SearchResponse
	evidenceResponse *indexv1.FetchEvidenceResponse
	documentResponse *indexv1.FetchDocumentResponse
	searchErr        error
	hits             uint64
	misses           uint64
}

func (b *telemetryBackend) Load(context.Context, index.SnapshotManifest, []byte) (*index.Snapshot, error) {
	return nil, errors.New("not implemented")
}

func (b *telemetryBackend) Active() *index.Snapshot { return b.active }

func (b *telemetryBackend) ActiveForTenant(tenantID string) *index.Snapshot {
	if b.active == nil || b.active.Manifest.TenantID != tenantID {
		return nil
	}
	return b.active
}

func (b *telemetryBackend) Search(context.Context, *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
	return b.searchResponse, b.searchErr
}

func (b *telemetryBackend) FetchEvidence(context.Context, *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
	return b.evidenceResponse, nil
}

func (b *telemetryBackend) FetchDocument(context.Context, *indexv1.FetchDocumentRequest) (*indexv1.FetchDocumentResponse, error) {
	return b.documentResponse, nil
}

func (b *telemetryBackend) Activate(_ context.Context, manifest index.SnapshotManifest, _ []byte) error {
	b.active = &index.Snapshot{Manifest: manifest}
	return nil
}

func (b *telemetryBackend) CacheStats() (uint64, uint64) { return b.hits, b.misses }

func TestIndexLifecycleTelemetry(t *testing.T) {
	tracePath := filepath.Join(t.TempDir(), "index-traces.jsonl")
	telemetry := newIndexTestTelemetry(t, tracePath)
	backend := &telemetryBackend{
		searchResponse: &indexv1.SearchResponse{
			IndexVersion: "idx-1", SnapshotFactSeq: 7, PoolSize: 9, Folded: 2,
		},
		evidenceResponse: &indexv1.FetchEvidenceResponse{IndexVersion: "idx-1"},
		documentResponse: &indexv1.FetchDocumentResponse{IndexVersion: "idx-1"},
		hits:             3, misses: 1,
	}
	service, err := New(Config{SnapshotRoot: t.TempDir(), Telemetry: telemetry}, backend)
	if err != nil {
		t.Fatal(err)
	}

	traceID := strings.Repeat("a", 32)
	requestContext := &commonv1.RequestContext{
		TenantId: "t1", ProjectId: "p1", ActorOrServiceIdentity: "actor-index",
		RequestId: "req-index", TraceId: traceID,
		PolicyId: "policy-1", PolicyVersion: "v1", ConfigHash: "config-1",
		KnowledgeProfileId: "engineering_v1", KnowledgeProfileVersion: "1.0.0",
		KnowledgeConfigHash: "profile-config-1",
	}
	ctx := transport.WithRequestID(context.Background(), "transport-request")
	ctx = transport.WithTraceID(ctx, strings.Repeat("b", 32))
	ctx = transport.WithServiceIdentity(ctx, transport.ServiceQAQWorker)

	manifest, _ := writeTestSnapshot(t, service.snapshotRoot, "one.json", "idx-1", []index.Item{testItem()})
	activation := activationRequest(manifest)
	activation.Context = &commonv1.RequestContext{
		TenantId: "t1", ProjectId: "p1", RequestId: "req-activate", TraceId: traceID,
		PolicyId: "policy-1", PolicyVersion: "v1", ConfigHash: "config-1",
		KnowledgeProfileId: "engineering_v1", KnowledgeProfileVersion: "1.0.0",
		KnowledgeConfigHash: "profile-config-1",
	}
	if _, err := service.ActivateSnapshot(ctx, activation); err != nil {
		t.Fatal(err)
	}

	const rawQuery = "raw-query-token-must-not-be-traced"
	if _, err := service.Search(ctx, &indexv1.SearchRequest{Context: requestContext, QueryText: rawQuery}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.FetchEvidence(ctx, &indexv1.FetchEvidenceRequest{Context: requestContext}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.FetchDocument(ctx, &indexv1.FetchDocumentRequest{Context: requestContext}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.GetSnapshot(ctx, &indexv1.GetSnapshotRequest{Context: requestContext}); err != nil {
		t.Fatal(err)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(tracePath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(content, []byte(rawQuery)) {
		t.Fatal("raw query appeared in index traces")
	}
	records := readIndexTraceRecords(t, content)
	if len(records) != 5 {
		t.Fatalf("index trace count = %d, want 5", len(records))
	}
	wantKinds := []string{"admin_snapshot", "index_search", "fetch_evidence", "fetch_document", "admin_snapshot"}
	for index, want := range wantKinds {
		if records[index].Kind != want || records[index].Status != "ok" {
			t.Fatalf("record %d = %+v, want kind %q and ok status", index, records[index], want)
		}
	}

	search := records[1]
	if search.RequestID != "req-index" || search.TraceID != traceID || search.TenantID != "t1" ||
		search.ProjectID != "p1" || search.Actor != "actor-index" {
		t.Fatalf("search correlation = %+v", search)
	}
	for key, want := range map[string]any{
		"index_version":             "idx-1",
		"snapshot_fact_seq":         float64(7),
		"pool_size":                 float64(9),
		"folded":                    float64(2),
		"policy_id":                 "policy-1",
		"policy_version":            "v1",
		"config_hash":               "config-1",
		"knowledge_profile_id":      "engineering_v1",
		"knowledge_profile_version": "1.0.0",
		"knowledge_config_hash":     "profile-config-1",
	} {
		if got := search.Fields[key]; got != want {
			t.Fatalf("search field %s = %#v, want %#v", key, got, want)
		}
	}
	if records[2].Fields["index_version"] != "idx-1" || records[3].Fields["index_version"] != "idx-1" {
		t.Fatalf("fetch trace fields = %+v / %+v", records[2].Fields, records[3].Fields)
	}
	if records[0].Actor != transport.ServiceQAQWorker || records[0].Fields["index_version"] != "idx-1" ||
		records[0].Fields["snapshot_fact_seq"] != float64(1) {
		t.Fatalf("activation trace = %+v", records[0])
	}
	if records[4].Fields["index_version"] != "idx-1" || records[4].Fields["snapshot_fact_seq"] != float64(1) {
		t.Fatalf("snapshot trace = %+v", records[4])
	}

	metrics := indexMetrics(t, telemetry)
	if !strings.Contains(metrics, `qaq_recall_engine_cache_hits_total{service="qaq-index"} 3`) ||
		!strings.Contains(metrics, `qaq_recall_engine_cache_misses_total{service="qaq-index"} 1`) {
		t.Fatalf("recall cache metrics missing:\n%s", metrics)
	}
	if strings.Contains(metrics, rawQuery) {
		t.Fatal("raw query appeared in index metrics")
	}
}

func TestIndexTelemetryRecordsSanitizedError(t *testing.T) {
	tracePath := filepath.Join(t.TempDir(), "index-traces.jsonl")
	telemetry := newIndexTestTelemetry(t, tracePath)
	const rawError = "backend raw-query-token failure"
	service, err := New(Config{SnapshotRoot: t.TempDir(), Telemetry: telemetry}, &telemetryBackend{
		searchErr: errors.New(rawError),
	})
	if err != nil {
		t.Fatal(err)
	}
	requestContext := &commonv1.RequestContext{
		TenantId: "t1", ProjectId: "p1", ActorOrServiceIdentity: "actor-index",
		RequestId: "req-index-error", TraceId: strings.Repeat("c", 32),
	}
	if _, err := service.Search(context.Background(), &indexv1.SearchRequest{
		Context: requestContext, QueryText: "raw-query-token",
	}); err == nil {
		t.Fatal("search unexpectedly succeeded")
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(tracePath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(content, []byte(rawError)) || bytes.Contains(content, []byte("raw-query-token")) {
		t.Fatal("raw query or backend error appeared in index trace")
	}
	records := readIndexTraceRecords(t, content)
	if len(records) != 1 {
		t.Fatalf("index trace count = %d, want 1", len(records))
	}
	record := records[0]
	if record.Kind != "index_search" || record.Status != "error" || record.Fields["error_code"] != "index_unavailable" {
		t.Fatalf("error trace = %+v", record)
	}
}

func newIndexTestTelemetry(t *testing.T, path string) *observability.Telemetry {
	t.Helper()
	telemetry, err := observability.New(observability.Config{TraceJSONL: path, ServiceName: "qaq-index"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	return telemetry
}

func readIndexTraceRecords(t *testing.T, content []byte) []indexTraceRecord {
	t.Helper()
	scanner := bufio.NewScanner(bytes.NewReader(content))
	var records []indexTraceRecord
	for scanner.Scan() {
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		var record indexTraceRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

func indexMetrics(t *testing.T, telemetry *observability.Telemetry) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	telemetry.MetricsHandler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	if recorder.Code != 200 {
		t.Fatalf("metrics status = %d", recorder.Code)
	}
	return recorder.Body.String()
}
