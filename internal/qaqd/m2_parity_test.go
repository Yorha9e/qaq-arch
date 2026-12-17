package qaqd

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"testing"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/policy"
	"github.com/Yorha9e/qaq-arch/internal/transport"
)

func TestFetchEvidencePolicyPassthrough(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		body      string
		textLimit int
	}{
		{
			name:      "fetch evidence default does not truncate",
			path:      "/v1/fetch/evidence",
			body:      `{"schema_version":"1","context":{"tenant_id":"tenant-a"},"evidence_id":"evidence-1"}`,
			textLimit: 0,
		},
		{
			name:      "fetch evidence explicit policy",
			path:      "/v1/fetch/evidence",
			body:      `{"schema_version":"1","context":{"tenant_id":"tenant-a"},"evidence_id":"evidence-1"}`,
			textLimit: 384,
		},
		{
			name:      "resolve explicit policy",
			path:      "/v1/resolve",
			body:      `{"schema_version":"1","context":{"tenant_id":"tenant-a"},"source_ref":"doc.md#section~0"}`,
			textLimit: 512,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTestFixture(t)
			profile := policy.DefaultProfile()
			profile.FetchEvidenceTextMaxChars = test.textLimit
			fixture.server.policy = &fakePolicyLoader{profile: profile}

			var requestedLimit int32
			fixture.index.fetchEvidence = func(_ context.Context, request *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
				requestedLimit = request.FetchEvidenceTextMaxChars
				return &indexv1.FetchEvidenceResponse{
					Context: request.Context,
					Evidence: &indexv1.Representative{
						ChunkId: "chunk-1", EntryId: "entry-1", EvidenceId: "evidence-1",
						TenantId: request.Context.TenantId, Scope: "global", ProjectId: "p1",
						Text: "complete evidence", Qualified: true, AnchorState: "resolved",
					},
					Citation: &commonv1.CitationEnvelope{TenantId: request.Context.TenantId},
				}, nil
			}

			recorder := fixture.request(http.MethodPost, test.path, test.body)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
			}
			if requestedLimit != int32(test.textLimit) {
				t.Fatalf("FetchEvidenceTextMaxChars = %d, want %d", requestedLimit, test.textLimit)
			}
		})
	}
}

func TestFetchDocumentPolicyPassthroughAndPageSizeLimit(t *testing.T) {
	tests := []struct {
		name           string
		textLimit      int
		policyPageSize int
		pageSizeJSON   string
		wantPageSize   int32
		wantStatus     int
	}{
		{
			name:           "default does not truncate",
			policyPageSize: 20,
			wantPageSize:   20,
			wantStatus:     http.StatusOK,
		},
		{
			name:           "smaller requested page size",
			textLimit:      640,
			policyPageSize: 7,
			pageSizeJSON:   `,"page_size":5`,
			wantPageSize:   5,
			wantStatus:     http.StatusOK,
		},
		{
			name:           "policy page size is allowed",
			textLimit:      640,
			policyPageSize: 7,
			pageSizeJSON:   `,"page_size":7`,
			wantPageSize:   7,
			wantStatus:     http.StatusOK,
		},
		{
			name:           "requested page size cannot exceed policy",
			textLimit:      640,
			policyPageSize: 7,
			pageSizeJSON:   `,"page_size":8`,
			wantStatus:     http.StatusBadRequest,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTestFixture(t)
			profile := policy.DefaultProfile()
			profile.FetchDocumentTextMaxChars = test.textLimit
			profile.FetchDocumentPageSize = test.policyPageSize
			fixture.server.policy = &fakePolicyLoader{profile: profile}

			indexCalled := false
			var requestedTextLimit, requestedPageSize int32
			fixture.index.fetchDocument = func(_ context.Context, request *indexv1.FetchDocumentRequest) (*indexv1.FetchDocumentResponse, error) {
				indexCalled = true
				requestedTextLimit = request.FetchDocumentTextMaxChars
				requestedPageSize = request.FetchDocumentPageSize
				version := int64(1)
				return &indexv1.FetchDocumentResponse{
					Context: request.Context, DocId: "doc-1", Path: "doc.md", Version: &version,
					Text: "page", PageSize: request.FetchDocumentPageSize, TotalChars: 4,
					ProjectId: "p1", Scope: "project:p1",
				}, nil
			}

			body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"doc_id":"doc-1"` + test.pageSizeJSON + `}`
			recorder := fixture.request(http.MethodPost, "/v1/fetch/document", body)
			if recorder.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, test.wantStatus, recorder.Body.String())
			}
			if test.wantStatus != http.StatusOK {
				if indexCalled {
					t.Fatal("index was called for an out-of-policy page_size")
				}
				return
			}
			if !indexCalled {
				t.Fatal("index was not called")
			}
			if requestedTextLimit != int32(test.textLimit) || requestedPageSize != test.wantPageSize {
				t.Fatalf("fetch request limits = (%d, %d), want (%d, %d)", requestedTextLimit, requestedPageSize, test.textLimit, test.wantPageSize)
			}
		})
	}
}

func TestResolveAmbiguousSourceRefReturnsConflict(t *testing.T) {
	fixture := newTestFixture(t)
	fixture.index.fetchEvidence = func(context.Context, *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
		return nil, transport.ToGRPCStatus(apierr.New(apierr.CodeAmbiguousSourceRef, "source reference is ambiguous")).Err()
	}

	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a"},"source_ref":"doc.md#section~0"}`
	recorder := fixture.request(http.MethodPost, "/v1/resolve", body)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var envelope apierr.HTTPEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error == nil || envelope.Error.Code != apierr.CodeAmbiguousSourceRef {
		t.Fatalf("error = %+v, want %s", envelope.Error, apierr.CodeAmbiguousSourceRef)
	}
}

func TestLegacyRetrieveAuthMatchesLegacySignals(t *testing.T) {
	tests := []struct {
		sourceType string
		alias      bool
		want       float64
	}{
		{sourceType: "formal", want: 1.0},
		{sourceType: "formal", alias: true, want: 0.9},
		{sourceType: "project_doc", want: 0.9},
		{sourceType: "project_doc", alias: true, want: 0.81},
		{sourceType: "meeting", want: 0.7},
		{sourceType: "meeting", alias: true, want: 0.63},
		{sourceType: "chat", want: 0.5},
		{sourceType: "chat", alias: true, want: 0.45},
		{sourceType: "unknown", want: 0.5},
		{sourceType: "unknown", alias: true, want: 0.45},
	}
	representatives := make([]*indexv1.Representative, 0, len(tests))
	for index, test := range tests {
		id := strconv.Itoa(index)
		representatives = append(representatives, &indexv1.Representative{
			ChunkId: "chunk-" + id, EntryId: "entry-" + id, EvidenceId: "evidence-" + id,
			TenantId: "tenant-a", Scope: "global", ProjectId: "p1",
			SourceType: test.sourceType, Alias: test.alias, Qualified: true,
		})
	}

	fixture := newTestFixture(t)
	fixture.index.search = func(_ context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		return &indexv1.SearchResponse{
			Context: request.Context, PolicyVersion: "v1", Representatives: representatives,
		}, nil
	}
	recorder := fixture.request(http.MethodPost, "/v1/retrieve", `{"schema_version":"1","query":"hello","filter":{}}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response legacyRetrieveResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Hits) != len(tests) {
		t.Fatalf("hits = %d, want %d", len(response.Hits), len(tests))
	}
	for index, test := range tests {
		got := response.Hits[index].Meta.Auth
		if math.Abs(got-test.want) > 1e-12 {
			t.Fatalf("auth for (%q, alias=%v) = %v, want %v", test.sourceType, test.alias, got, test.want)
		}
	}
}
