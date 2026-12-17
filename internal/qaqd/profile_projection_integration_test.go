package qaqd

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
)

func TestSearchProjectsViewsWithoutMutatingCanonicalResponse(t *testing.T) {
	fixture := newTestFixture(t)
	profile := installProductProjectionProfile(fixture)
	date := "2026-12-06"
	canonicalID := "entry-canonical"
	foldedInto := "entry-canonical"
	rawCandidate := &indexv1.RawCandidate{
		ChunkId: "chunk-1", EntryId: "entry-1", EvidenceId: "evidence-1", Rank: 1,
		Sim: 0.91, Rrf: 0.75, Bm25: 0.5, MatchedBy: []string{"dense", "bm25"}, Qualified: true,
		Status: "effective", Version: 2, Date: date, SourceType: "formal", Scope: "project:p1",
		ProjectId: "p1", TenantId: "tenant-a", SourceRef: "doc.md#section~0", CanonicalId: canonicalID,
		FoldedInto: foldedInto, ConflictWith: []string{}, AnchorState: "resolved",
	}
	representative := &indexv1.Representative{
		ChunkId: "chunk-1", EntryId: "entry-1", EvidenceId: "evidence-1", Rank: 1,
		Text: "canonical evidence", TextSha256: sha256Hex("canonical evidence"), FetchHandle: "handle-1",
		Sim: 0.91, Rrf: 0.75, Bm25: 0.5, MatchedBy: []string{"dense", "bm25"}, Qualified: true,
		Status: "effective", Version: 2, Date: date, SourceType: "formal", Scope: "project:p1",
		ProjectId: "p1", TenantId: "tenant-a", SourceRef: "doc.md#section~0", CanonicalId: canonicalID,
		SupersedesId: "entry-old", FoldedInto: foldedInto, ConflictWith: []string{}, AnchorState: "resolved",
		DocumentId: "doc-1", CurrentDocumentVersion: 2,
	}
	response := &indexv1.SearchResponse{
		IndexVersion: "index-1", SnapshotFactSeq: 9, PoolSize: 2, Folded: 1, SchemaVersion: SchemaVersion,
		RawCandidates: []*indexv1.RawCandidate{rawCandidate}, Representatives: []*indexv1.Representative{representative},
	}
	var upstreamContext *commonv1.RequestContext
	fixture.index.search = func(_ context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		upstreamContext = request.Context
		response.Context = request.Context
		response.PolicyVersion = request.Context.PolicyVersion
		return response, nil
	}

	recorder := fixture.request(http.MethodPost, "/v1/search", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1","knowledge_profile_id":"product_ops_v1"},"query_text":"hello","include_raw_candidates":true}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if upstreamContext == nil || upstreamContext.KnowledgeProfileId != profile.ProfileID || upstreamContext.KnowledgeProfileVersion != profile.ProfileVersion || upstreamContext.KnowledgeConfigHash != profile.ConfigHash {
		t.Fatalf("upstream profile context = %+v", upstreamContext)
	}

	var httpResponse searchHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &httpResponse); err != nil {
		t.Fatal(err)
	}
	var requestContext struct {
		KnowledgeProfileID      string `json:"knowledge_profile_id"`
		KnowledgeProfileVersion string `json:"knowledge_profile_version"`
		KnowledgeConfigHash     string `json:"knowledge_config_hash"`
	}
	if err := json.Unmarshal(httpResponse.Context, &requestContext); err != nil {
		t.Fatal(err)
	}
	if requestContext.KnowledgeProfileID != profile.ProfileID || requestContext.KnowledgeProfileVersion != profile.ProfileVersion || requestContext.KnowledgeConfigHash != profile.ConfigHash {
		t.Fatalf("response profile context = %+v", requestContext)
	}

	var rawViews []map[string]any
	if err := json.Unmarshal(httpResponse.RawCandidates, &rawViews); err != nil {
		t.Fatal(err)
	}
	if len(rawViews) != 1 {
		t.Fatalf("raw views = %+v", rawViews)
	}
	assertProjectionFieldsAbsent(t, rawViews[0], "date", "canonical_id", "folded_into")
	assertProjectionField(t, rawViews[0], "status", "active")
	assertProjectionField(t, rawViews[0], "rrf", 0.75)

	var representativeViews []map[string]any
	if err := json.Unmarshal(httpResponse.Representatives, &representativeViews); err != nil {
		t.Fatal(err)
	}
	if len(representativeViews) != 1 {
		t.Fatalf("representative views = %+v", representativeViews)
	}
	assertProjectionFieldsAbsent(t, representativeViews[0], "date", "canonical_id", "folded_into", "supersedes_id", "document_id", "current_document_version")
	assertProjectionField(t, representativeViews[0], "status", "active")
	assertProjectionField(t, representativeViews[0], "rrf", 0.75)

	var evidenceViews []map[string]any
	if err := json.Unmarshal(httpResponse.EvidenceBundle.Evidence, &evidenceViews); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(evidenceViews, representativeViews) {
		t.Fatalf("evidence bundle was not projected with representatives: %+v != %+v", evidenceViews, representativeViews)
	}
	var citations []map[string]any
	if err := json.Unmarshal(httpResponse.EvidenceBundle.Citations, &citations); err != nil {
		t.Fatal(err)
	}
	if len(citations) != 1 {
		t.Fatalf("projected citations = %+v", citations)
	}
	assertProjectionFieldsAbsent(t, citations[0], "chunk_id", "evidence_id", "content_hash", "entry_id", "path")
	assertProjectionField(t, citations[0], "id", "entry-1")
	assertProjectionField(t, citations[0], "source_ref", "doc.md#section~0")
	assertProjectionField(t, citations[0], "tenant_id", "tenant-a")

	if rawCandidate.Status != "effective" || rawCandidate.CanonicalId != canonicalID || rawCandidate.FoldedInto != foldedInto || rawCandidate.Rrf != 0.75 {
		t.Fatalf("projection mutated canonical raw candidate: %+v", rawCandidate)
	}
	if representative.Status != "effective" || representative.DocumentId != "doc-1" || representative.CurrentDocumentVersion != 2 || representative.Rrf != 0.75 {
		t.Fatalf("projection mutated canonical representative: %+v", representative)
	}
}

func TestFetchAndResolveApplyKnowledgeProfileProjection(t *testing.T) {
	t.Run("fetch evidence", func(t *testing.T) {
		fixture := newTestFixture(t)
		installProductProjectionProfile(fixture)
		date := "2026-12-06"
		fixture.index.fetchEvidence = func(_ context.Context, request *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
			return &indexv1.FetchEvidenceResponse{
				Context: request.Context,
				Evidence: &indexv1.Representative{
					ChunkId: "chunk-1", EntryId: "entry-1", EvidenceId: "evidence-1", TenantId: "tenant-a",
					Scope: "project:p1", ProjectId: "p1", Text: "evidence", TextSha256: sha256Hex("evidence"),
					Status: "effective", Version: 1, Date: date, CanonicalId: "entry-canonical", DocumentId: "doc-1",
					CurrentDocumentVersion: 1, SourceType: "formal", SourceRef: "doc.md#section~0", AnchorState: "resolved",
				},
				Citation: &commonv1.CitationEnvelope{TenantId: "tenant-a", EntryId: "entry-1", SourceRef: "doc.md#section~0"},
			}, nil
		}
		recorder := fixture.request(http.MethodPost, "/v1/fetch/evidence", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1","knowledge_profile_id":"product_ops_v1"},"evidence_id":"evidence-1"}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
		}
		var response struct {
			Evidence map[string]any `json:"evidence"`
			Citation map[string]any `json:"citation"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		assertProjectionFieldsAbsent(t, response.Evidence, "date", "canonical_id", "document_id", "current_document_version")
		assertProjectionField(t, response.Evidence, "status", "active")
		assertProjectionFieldsAbsent(t, response.Citation, "chunk_id", "evidence_id", "content_hash", "entry_id", "path")
		assertProjectionField(t, response.Citation, "id", "entry-1")
		assertProjectionField(t, response.Citation, "source_ref", "doc.md#section~0")
	})

	t.Run("fetch document", func(t *testing.T) {
		fixture := newTestFixture(t)
		installProductProjectionProfile(fixture)
		version := int64(1)
		fixture.index.fetchDocument = func(_ context.Context, request *indexv1.FetchDocumentRequest) (*indexv1.FetchDocumentResponse, error) {
			return &indexv1.FetchDocumentResponse{
				Context: request.Context, DocId: "doc-1", Path: "doc.md", Version: &version,
				Text: "document", TextSha256: sha256Hex("document"), PageSize: 10, TotalChars: 20,
				ProjectId: "p1", Scope: "project:p1", NextPageToken: "next-page", SchemaVersion: SchemaVersion,
			}, nil
		}
		recorder := fixture.request(http.MethodPost, "/v1/fetch/document", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1","knowledge_profile_id":"product_ops_v1"},"doc_id":"doc-1"}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
		}
		var response struct {
			Document map[string]any `json:"document"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		assertProjectionFieldsAbsent(t, response.Document, "next_page")
		assertProjectionField(t, response.Document, "tenant_id", "tenant-a")
		assertProjectionField(t, response.Document, "text", "document")
	})

	t.Run("resolve", func(t *testing.T) {
		fixture := newTestFixture(t)
		installProductProjectionProfile(fixture)
		date := "2026-12-06"
		fixture.index.fetchEvidence = func(_ context.Context, request *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
			return &indexv1.FetchEvidenceResponse{
				Context: request.Context,
				Evidence: &indexv1.Representative{
					ChunkId: "chunk-1", EntryId: "entry-1", EvidenceId: "evidence-1", TenantId: "tenant-a",
					Scope: "project:p1", ProjectId: "p1", Text: "evidence", TextSha256: sha256Hex("evidence"),
					Status: "effective", Version: 2, Date: date, SupersedesId: "entry-old", SourceType: "formal",
					SourceRef: "doc.md#section~0", AnchorState: "resolved",
				},
				Citation: &commonv1.CitationEnvelope{TenantId: "tenant-a", EntryId: "entry-1", SourceRef: "doc.md#section~0"},
			}, nil
		}
		recorder := fixture.request(http.MethodPost, "/v1/resolve", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1","knowledge_profile_id":"product_ops_v1"},"source_ref":"doc.md#section~0"}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
		}
		var response struct {
			Entry    map[string]any `json:"entry"`
			Citation map[string]any `json:"citation"`
			State    string         `json:"state"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		assertProjectionFieldsAbsent(t, response.Entry, "date", "supersedes_id")
		assertProjectionField(t, response.Entry, "status", "active")
		assertProjectionField(t, response.Entry, "tenant_id", "tenant-a")
		assertProjectionFieldsAbsent(t, response.Citation, "chunk_id", "evidence_id", "content_hash", "entry_id", "path")
		assertProjectionField(t, response.Citation, "id", "entry-1")
		assertProjectionField(t, response.Citation, "source_ref", "doc.md#section~0")
		if response.State != "resolved" || response.Citation == nil {
			t.Fatalf("resolve metadata changed: %+v", response)
		}
	})
}

func TestEngineeringTenantOverlayIsAppliedToSearchProjection(t *testing.T) {
	dir := t.TempDir()
	base := `schema_version = "1"
profile_id = "engineering_v1"
profile_version = "1.0.0"
profile_kind = "governance"
description = "engineering base"
`
	overlay := `schema_version = "1"
profile_id = "tenant_v1"
profile_version = "2.0.0"
profile_kind = "governance"
description = "tenant overlay"
[visibility]
hide = ["text", "evidence_id"]
[mapping]
source_type = "authority"
[status_mapping]
effective = "active"
`
	if err := os.WriteFile(filepath.Join(dir, "engineering.toml"), []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tenant.toml"), []byte(overlay), 0o600); err != nil {
		t.Fatal(err)
	}
	provider, err := kprofile.NewFileProvider(kprofile.FileConfig{
		Dir: dir, DefaultProfile: "engineering_v1", TenantProfiles: map[string]string{"tenant-a": "tenant_v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture := newTestFixture(t)
	fixture.server.profile = provider
	fixture.index.search = func(_ context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		return &indexv1.SearchResponse{
			Context: request.Context, PolicyVersion: request.Context.PolicyVersion,
			Representatives: []*indexv1.Representative{{
				ChunkId: "chunk-1", EntryId: "entry-1", EvidenceId: "evidence-1", TenantId: "tenant-a",
				ProjectId: "p1", Scope: "project:p1", Text: "secret", Status: "effective", SourceType: "formal",
				SourceRef: "doc.md#section~0", AnchorState: "resolved",
			}},
		}, nil
	}
	recorder := fixture.request(http.MethodPost, "/v1/search", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"query_text":"hello"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response searchHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	var views []map[string]any
	if err := json.Unmarshal(response.Representatives, &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 {
		t.Fatalf("representatives = %+v", views)
	}
	assertProjectionFieldsAbsent(t, views[0], "text", "evidence_id", "source_type")
	assertProjectionField(t, views[0], "authority", "formal")
	assertProjectionField(t, views[0], "status", "active")
}

func TestDefaultProfileCitationBytesRemainUnchanged(t *testing.T) {
	t.Run("search", func(t *testing.T) {
		fixture := newTestFixture(t)
		representative := &indexv1.Representative{
			ChunkId: "chunk-1", EntryId: "entry-1", EvidenceId: "evidence-1", TenantId: "tenant-a",
			ProjectId: "p1", Scope: "project:p1", SourceRef: "doc.md#section~0", Version: 1,
			Text: "evidence", TextSha256: sha256Hex("evidence"), Status: "active", AnchorState: "resolved",
		}
		citation := citationFor(representative)
		fixture.index.search = func(_ context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
			return &indexv1.SearchResponse{
				Context: request.Context, PolicyVersion: request.Context.PolicyVersion,
				Representatives: []*indexv1.Representative{representative},
			}, nil
		}
		recorder := fixture.request(http.MethodPost, "/v1/search", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"query_text":"hello"}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
		}
		var response searchHTTPResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		want, err := marshalProtoSlice([]*commonv1.CitationEnvelope{citation})
		if err != nil {
			t.Fatal(err)
		}
		if string(response.EvidenceBundle.Citations) != string(want) {
			t.Fatalf("default search citation bytes changed: got %s want %s", response.EvidenceBundle.Citations, want)
		}
	})

	citation := &commonv1.CitationEnvelope{
		CitationId: "cite-1", TenantId: "tenant-a", ProjectId: "p1", EntryId: "entry-1",
		ChunkId: "chunk-1", EvidenceId: "evidence-1", SourceRef: "doc.md#section~0",
		Version: 1, ContentHash: sha256Hex("evidence"), QuoteHash: sha256Hex("evidence"),
	}
	for _, endpoint := range []string{"fetch", "resolve"} {
		t.Run(endpoint, func(t *testing.T) {
			fixture := newTestFixture(t)
			fixture.index.fetchEvidence = func(_ context.Context, request *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
				return &indexv1.FetchEvidenceResponse{
					Context: request.Context,
					Evidence: &indexv1.Representative{
						ChunkId: "chunk-1", EntryId: "entry-1", EvidenceId: "evidence-1", TenantId: "tenant-a",
						ProjectId: "p1", Scope: "project:p1", SourceRef: "doc.md#section~0", Version: 1,
						Text: "evidence", TextSha256: sha256Hex("evidence"), Status: "active", AnchorState: "resolved",
					},
					Citation: citation,
				}, nil
			}
			path := "/v1/fetch/evidence"
			body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"evidence_id":"evidence-1"}`
			if endpoint == "resolve" {
				path = "/v1/resolve"
				body = `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"source_ref":"doc.md#section~0"}`
			}
			recorder := fixture.request(http.MethodPost, path, body)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
			}
			var response struct {
				Citation json.RawMessage `json:"citation"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			want, err := marshalProto(citation)
			if err != nil {
				t.Fatal(err)
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, want); err != nil {
				t.Fatal(err)
			}
			if string(response.Citation) != compact.String() {
				t.Fatalf("default %s citation bytes changed: got %s want %s", endpoint, response.Citation, want)
			}
		})
	}
}

func installProductProjectionProfile(fixture *testFixture) *kprofile.Snapshot {
	profile := &kprofile.Snapshot{
		ProfileID:      "product_ops_v1",
		ProfileVersion: "2.0.0",
		ConfigHash:     strings.Repeat("c", 64),
		HiddenFields: []string{
			"date", "canonical_id", "folded_into", "supersedes_id", "document_id", "current_document_version", "next_page",
			"chunk_id", "evidence_id", "text_sha256",
		},
		ProtectedFields: []string{"tenant_id", "project_id", "source_ref"},
		FieldMappings:   map[string]string{"entry_id": "id", "source_ref": "path"},
		StatusMapping:   map[string]string{"effective": "active"},
	}
	fixture.profile.snapshots = map[string]*kprofile.Snapshot{profile.ProfileID: profile}
	return profile
}

func TestResolveProjectsLegacyEntryAndQuote(t *testing.T) {
	dir := t.TempDir()
	base := `schema_version = "1"
profile_id = "engineering_v1"
profile_version = "1.0.0"
profile_kind = "governance"
description = "engineering base"
`
	overlay := `schema_version = "1"
profile_id = "tenant_v1"
profile_version = "2.0.0"
profile_kind = "governance"
description = "tenant overlay"
[visibility]
hide = ["text", "quote"]
`
	if err := os.WriteFile(filepath.Join(dir, "engineering.toml"), []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tenant.toml"), []byte(overlay), 0o600); err != nil {
		t.Fatal(err)
	}
	provider, err := kprofile.NewFileProvider(kprofile.FileConfig{
		Dir: dir, DefaultProfile: "engineering_v1", TenantProfiles: map[string]string{"tenant-a": "tenant_v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture := newTestFixture(t)
	fixture.server.profile = provider
	fixture.index.fetchEvidence = func(_ context.Context, request *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
		return &indexv1.FetchEvidenceResponse{
			Context: request.Context,
			Evidence: &indexv1.Representative{
				ChunkId: "chunk-1", EntryId: "entry-1", EvidenceId: "evidence-1", TenantId: "tenant-a",
				ProjectId: "p1", Scope: "project:p1", Text: "SECRET-BODY", TextSha256: sha256Hex("SECRET-BODY"),
				Status: "active", Version: 1, SourceType: "formal", SourceRef: "doc.md#section~0", AnchorState: "resolved",
			},
			Citation: &commonv1.CitationEnvelope{TenantId: "tenant-a", EntryId: "entry-1", SourceRef: "doc.md#section~0"},
		}, nil
	}
	for _, body := range []string{
		`{"schema_version":"1","source_ref":"doc.md#section~0"}`,
		`{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"source_ref":"doc.md#section~0"}`,
	} {
		recorder := fixture.request(http.MethodPost, "/v1/resolve", body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
		}
		var response struct {
			Entry map[string]any `json:"entry"`
			Quote string         `json:"quote"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if _, ok := response.Entry["text"]; ok {
			t.Fatalf("resolve entry leaked hidden text: %s", recorder.Body.String())
		}
		if response.Quote != "" {
			t.Fatalf("resolve quote leaked hidden text: %q", response.Quote)
		}
	}
}
