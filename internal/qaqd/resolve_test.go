package qaqd

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
)

func resolveIndexResponse(request *indexv1.FetchEvidenceRequest, state string) *indexv1.FetchEvidenceResponse {
	return &indexv1.FetchEvidenceResponse{
		Context: request.Context,
		Evidence: &indexv1.Representative{
			ChunkId: "chunk-1", EntryId: "entry-1", EvidenceId: "evidence-1",
			TenantId: request.Context.TenantId, Scope: "global", ProjectId: "p1",
			Text: "complete evidence", TextSha256: sha256Hex("complete evidence"), Qualified: true,
			Status: "active", Version: 2, SourceType: "formal", SourceRef: "doc.md#section~0",
			SupersedesId: "entry-old", AnchorState: state,
		},
		Citation: &commonv1.CitationEnvelope{TenantId: request.Context.TenantId, EntryId: "entry-1"},
	}
}

func TestResolvePassesQuoteAndIndexState(t *testing.T) {
	fixture := newTestFixture(t)
	var gotQuote *string
	fixture.index.fetchEvidence = func(_ context.Context, request *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
		gotQuote = request.ResolveQuote
		return resolveIndexResponse(request, "drifted"), nil
	}
	recorder := fixture.request(http.MethodPost, "/v1/resolve", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"source_ref":"doc.md#section~0","quote":"old quote"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if gotQuote == nil || *gotQuote != "old quote" {
		t.Fatalf("resolve quote = %v", gotQuote)
	}
	var response resolveHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.State != "drifted" {
		t.Fatalf("state = %q", response.State)
	}
	if response.Entry == nil || response.Entry.SupersedesID == nil || *response.Entry.SupersedesID != "entry-old" {
		t.Fatalf("resolve entry supersedes_id = %+v", response.Entry)
	}
}

func TestResolveRejectsInvalidIndexState(t *testing.T) {
	fixture := newTestFixture(t)
	fixture.index.fetchEvidence = func(_ context.Context, request *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
		return resolveIndexResponse(request, "unknown"), nil
	}
	recorder := fixture.request(http.MethodPost, "/v1/resolve", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"source_ref":"doc.md#section~0"}`)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var envelope apierr.HTTPEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error == nil || envelope.Error.Code != apierr.CodeIndexUnavailable {
		t.Fatalf("error = %+v", envelope.Error)
	}
}

func TestResolveNotFoundReturnsUnresolved(t *testing.T) {
	fixture := newTestFixture(t)
	fixture.index.fetchEvidence = func(context.Context, *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
		return nil, apierr.New(apierr.CodeNotFound, "missing")
	}
	recorder := fixture.request(http.MethodPost, "/v1/resolve", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"source_ref":"doc.md#section~0","quote":"missing"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response resolveHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.State != "unresolved" || response.Entry != nil || string(response.Citation) != "null" {
		t.Fatalf("response = %+v", response)
	}
}

func TestResolveRejectsCrossTenantIndexResponse(t *testing.T) {
	fixture := newTestFixture(t)
	fixture.index.fetchEvidence = func(_ context.Context, request *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
		response := resolveIndexResponse(request, "resolved")
		response.Evidence.TenantId = "tenant-b"
		return response, nil
	}
	recorder := fixture.request(http.MethodPost, "/v1/resolve", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"source_ref":"doc.md#section~0"}`)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestResolveSelectorValidation(t *testing.T) {
	fixture := newTestFixture(t)
	tests := []string{
		`{"schema_version":"1","context":{"tenant_id":"tenant-a"},"evidence_id":"evidence-1","source_ref":"doc.md#section~0"}`,
		`{"schema_version":"1","context":{"tenant_id":"tenant-a"},"entry_id":"entry-1"}`,
		`{"schema_version":"1","context":{"tenant_id":"tenant-a"},"source_ref":"bad-ref"}`,
	}
	for _, body := range tests {
		recorder := fixture.request(http.MethodPost, "/v1/resolve", body)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status = %d, response = %s", body, recorder.Code, recorder.Body.String())
		}
	}
}

func TestResolveLegacyResponseShape(t *testing.T) {
	fixture := newTestFixture(t)
	fixture.index.fetchEvidence = func(_ context.Context, request *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
		return resolveIndexResponse(request, "resolved"), nil
	}
	recorder := fixture.request(http.MethodPost, "/v1/resolve", `{"schema_version":"1","source_ref":"doc.md#section~0"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if _, ok := response["schema_version"]; ok {
		t.Fatalf("legacy response leaked schema_version: %s", recorder.Body.String())
	}
	if _, ok := response["citation"]; ok {
		t.Fatalf("legacy response leaked citation: %s", recorder.Body.String())
	}
	var legacy legacyResolveHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.State != "resolved" || legacy.Entry == nil {
		t.Fatalf("legacy response = %+v", legacy)
	}
	if legacy.Entry.SupersedesID == nil || *legacy.Entry.SupersedesID != "entry-old" {
		t.Fatalf("legacy resolve supersedes_id = %+v", legacy.Entry.SupersedesID)
	}
}

func TestResolveParsesEmptySectionSourceRef(t *testing.T) {
	fixture := newTestFixture(t)
	fixture.index.fetchEvidence = func(_ context.Context, request *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
		response := resolveIndexResponse(request, "resolved")
		response.Evidence.SourceRef = "doc.md#~0"
		return response, nil
	}
	recorder := fixture.request(http.MethodPost, "/v1/resolve", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"source_ref":"doc.md#~0"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response resolveHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Entry == nil || response.Entry.Path != "doc.md" || response.Entry.Section != "" || response.Entry.BlockIdx != 0 {
		t.Fatalf("entry = %+v", response.Entry)
	}
}
