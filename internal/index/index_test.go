package index

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
)

func testArtifact(t *testing.T, items []Item, documents []Document) (SnapshotManifest, []byte) {
	t.Helper()
	return testArtifactForTenant(t, "t1", "idx-1", items, documents)
}

func testArtifactForTenant(t *testing.T, tenantID, indexVersion string, items []Item, documents []Document) (SnapshotManifest, []byte) {
	t.Helper()
	data, err := json.Marshal(snapshotArtifact{SchemaVersion: SnapshotSchemaVersion, Items: items, Documents: documents})
	if err != nil {
		t.Fatal(err)
	}
	return SnapshotManifest{
		TenantID: tenantID, IndexVersion: indexVersion, FactSeq: 7,
		SchemaVersion: SnapshotSchemaVersion, Checksum: Checksum(data),
		EmbeddingModel: "model-1", Dimension: 2,
	}, data
}

func activateTestSnapshot(t *testing.T, items []Item, documents []Document) *MemoryBackend {
	t.Helper()
	backend := NewMemoryBackend()
	manifest, data := testArtifact(t, items, documents)
	if err := backend.Activate(context.Background(), manifest, data); err != nil {
		t.Fatal(err)
	}
	return backend
}

func testSearchRequest(query string, vec []float32) *indexv1.SearchRequest {
	return &indexv1.SearchRequest{
		Context:   &commonv1.RequestContext{TenantId: "t1", ProjectId: "p1", PolicyId: "policy", PolicyVersion: "v1", ConfigHash: "cfg"},
		QueryText: query, QueryVec: vec, EmbeddingModel: "model-1", Dimension: 2,
		PolicyId: "policy", PolicyVersion: "v1", ConfigHash: "cfg",
		RecallPolicy: &commonv1.RecallPolicy{
			Dense: true, Bm25: true, Entity: true, Title: true, Time: true,
			PerChannelK: 20, RrfK: 60, PoolCap: 40, Bm25QualifiedRank: 5,
		},
		MinSim: float64Pointer(0.55),
		K:      20, IncludeRawCandidates: true, SchemaVersion: "1",
	}
}

func float64Pointer(value float64) *float64 { return &value }

func TestSearchDefaultDoesNotTruncateText(t *testing.T) {
	text := strings.Repeat("完整正文", 30)
	backend := activateTestSnapshot(t, []Item{{
		ChunkID: "c_1", EntryID: "e_1", Text: text, Status: "active",
		Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "a.md#章节~0",
		Vec: []float32{1, 0},
	}}, nil)
	response, err := backend.Search(context.Background(), testSearchRequest("query", []float32{1, 0}))
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Representatives) != 1 {
		t.Fatalf("representatives = %d", len(response.Representatives))
	}
	rep := response.Representatives[0]
	if rep.Text != text || rep.TextTruncated || rep.FetchHandle != "" {
		t.Fatalf("unexpected text policy: truncated=%v handle=%q len=%d", rep.TextTruncated, rep.FetchHandle, len([]rune(rep.Text)))
	}
}

func TestSearchRawCandidatesNeverContainText(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{{
		ChunkID: "c_1", EntryID: "e_1", Text: "sensitive body", Status: "active",
		Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "a.md#章节~0",
		Vec: []float32{1, 0},
	}}, nil)
	response, err := backend.Search(context.Background(), testSearchRequest("query", []float32{1, 0}))
	if err != nil {
		t.Fatal(err)
	}
	if len(response.RawCandidates) != 1 {
		t.Fatalf("raw candidates = %d", len(response.RawCandidates))
	}
	encoded, err := json.Marshal(response.RawCandidates[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "\"text\"") || strings.Contains(string(encoded), "sensitive body") {
		t.Fatalf("raw candidate leaked text: %s", encoded)
	}
}

func TestSearchFiltersUnqualifiedAndUnresolvedRepresentatives(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{
		{ChunkID: "c_good", EntryID: "e_good", Text: "good", Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "a.md#好~0", Vec: []float32{1, 0}},
		{ChunkID: "c_low", EntryID: "e_low", Text: "other", Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "b.md#其他~0", Vec: []float32{0, 1}},
		{ChunkID: "c_unresolved", EntryID: "e_unresolved", Text: "unresolved", Status: "active", AnchorState: "unresolved", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "c.md#未决~0", Vec: []float32{1, 0}},
		{ChunkID: "c_deprecated", EntryID: "e_deprecated", Text: "deprecated", Status: "deprecated", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "d.md#失效~0", Vec: []float32{1, 0}},
	}, nil)
	response, err := backend.Search(context.Background(), testSearchRequest("query", []float32{1, 0}))
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Representatives) != 1 || response.Representatives[0].ChunkId != "c_good" {
		t.Fatalf("representatives = %+v", response.Representatives)
	}
	if response.PoolSize != 3 {
		t.Fatalf("pool size = %d, want 3", response.PoolSize)
	}
	for _, raw := range response.RawCandidates {
		if raw.ChunkId == "c_low" && raw.Qualified {
			t.Fatal("low-similarity non-lexical candidate was qualified")
		}
	}
}

func TestSearchFoldsAliasIntoCanonicalRegardlessOfRank(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{
		{ChunkID: "c_a", EntryID: "e_alias", Text: "same", Status: "active", CanonicalID: "e_canonical", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "a.md#别名~0", Vec: []float32{1, 0}},
		{ChunkID: "c_z", EntryID: "e_canonical", Text: "same", Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "z.md#正典~0", Vec: []float32{1, 0}},
	}, nil)
	response, err := backend.Search(context.Background(), testSearchRequest("same", []float32{1, 0}))
	if err != nil {
		t.Fatal(err)
	}
	if response.Folded != 1 || len(response.Representatives) != 1 || response.Representatives[0].ChunkId != "c_z" {
		t.Fatalf("fold result = folded:%d reps:%+v", response.Folded, response.Representatives)
	}
	for _, raw := range response.RawCandidates {
		if raw.ChunkId == "c_a" && raw.FoldedInto != "c_z" {
			t.Fatalf("alias folded_into = %q", raw.FoldedInto)
		}
	}
}

func TestSnapshotRejectsCrossTenantItemsAndSearchRejectsWrongContext(t *testing.T) {
	backend := NewMemoryBackend()
	manifest, data := testArtifact(t, []Item{{
		ChunkID: "c_1", EntryID: "e_1", Text: "x", Status: "active", TenantID: "t2",
		Scope: "project:p1", ProjectID: "p1", SourceRef: "a.md#x~0", Vec: []float32{1, 0},
	}}, nil)
	if _, err := backend.Load(context.Background(), manifest, data); err == nil {
		t.Fatal("expected cross-tenant artifact rejection")
	}

	backend = activateTestSnapshot(t, []Item{{
		ChunkID: "c_1", EntryID: "e_1", Text: "x", Status: "active", TenantID: "t1",
		Scope: "project:p1", ProjectID: "p1", SourceRef: "a.md#x~0", Vec: []float32{1, 0},
	}}, nil)
	req := testSearchRequest("x", []float32{1, 0})
	req.Context.TenantId = "t2"
	if _, err := backend.Search(context.Background(), req); err == nil {
		t.Fatal("expected cross-tenant search rejection")
	}
}

func TestSnapshotDimensionMismatchFailsClosedAndKeepsOldActive(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{{
		ChunkID: "c_1", EntryID: "e_1", Text: "x", Status: "active", TenantID: "t1",
		Scope: "project:p1", ProjectID: "p1", SourceRef: "a.md#x~0", Vec: []float32{1, 0},
	}}, nil)
	old := backend.Active()
	badManifest, badData := testArtifact(t, []Item{{
		ChunkID: "c_2", EntryID: "e_2", Text: "y", Status: "active", TenantID: "t1",
		Scope: "project:p1", ProjectID: "p1", SourceRef: "b.md#y~0", Vec: []float32{1, 0, 0},
	}}, nil)
	if err := backend.Activate(context.Background(), badManifest, badData); err == nil {
		t.Fatal("expected dimension mismatch")
	}
	if backend.Active() != old {
		t.Fatal("failed activation replaced old active snapshot")
	}
}

func TestSearchFiveChannelsAreIndependentlyWired(t *testing.T) {
	tests := []struct {
		name   string
		query  string
		item   Item
		policy commonv1.RecallPolicy
	}{
		{name: "dense", query: "unrelated", item: Item{ChunkID: "c_1", EntryID: "e_1", Text: "other", Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "a.md#其他~0", Vec: []float32{1, 0}}, policy: commonv1.RecallPolicy{Dense: true, PerChannelK: 20, RrfK: 60, PoolCap: 40, Bm25QualifiedRank: 5}},
		{name: "bm25", query: "needle", item: Item{ChunkID: "c_1", EntryID: "e_1", Text: "needle", Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "a.md#其他~0", Vec: []float32{0, 1}}, policy: commonv1.RecallPolicy{Bm25: true, PerChannelK: 20, RrfK: 60, PoolCap: 40, Bm25QualifiedRank: 5}},
		{name: "entity", query: "fooBar", item: Item{ChunkID: "c_1", EntryID: "e_1", Text: "fooBar", Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "a.md#其他~0", Vec: []float32{0, 1}}, policy: commonv1.RecallPolicy{Entity: true, PerChannelK: 20, RrfK: 60, PoolCap: 40, Bm25QualifiedRank: 5}},
		{name: "title", query: "guide", item: Item{ChunkID: "c_1", EntryID: "e_1", Text: "other", Title: "guide", Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "guide.md#其他~0", Vec: []float32{0, 1}}, policy: commonv1.RecallPolicy{Title: true, PerChannelK: 20, RrfK: 60, PoolCap: 40, Bm25QualifiedRank: 5}},
		{name: "time", query: "2026-01-01", item: Item{ChunkID: "c_1", EntryID: "e_1", Text: "other", Status: "active", Date: "2026-01-01", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", SourceRef: "a.md#其他~0", Vec: []float32{0, 1}}, policy: commonv1.RecallPolicy{Time: true, PerChannelK: 20, RrfK: 60, PoolCap: 40, Bm25QualifiedRank: 5}},
	}
	for i := range tests {
		test := &tests[i]
		t.Run(test.name, func(t *testing.T) {
			backend := activateTestSnapshot(t, []Item{test.item}, nil)
			req := testSearchRequest(test.query, []float32{1, 0})
			req.RecallPolicy = &test.policy
			response, err := backend.Search(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if len(response.Representatives) != 1 {
				t.Fatalf("representatives = %d", len(response.Representatives))
			}
		})
	}
}

func TestFetchHandleAndDocumentPagination(t *testing.T) {
	text := strings.Repeat("甲", 45)
	backend := activateTestSnapshot(t, []Item{{
		ChunkID: "c_1", EntryID: "e_1", Text: text, Status: "active", TenantID: "t1",
		Scope: "project:p1", ProjectID: "p1", SourceRef: "a.md#章节~0", Vec: []float32{1, 0},
	}}, []Document{{DocID: "d_1", Path: "a.md", Version: 1, Text: text, TenantID: "t1", ProjectID: "p1"}})
	req := testSearchRequest("query", []float32{1, 0})
	req.SearchInlineTextMaxChars = 5
	response, err := backend.Search(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	handle := response.Representatives[0].FetchHandle
	if handle == "" || !response.Representatives[0].TextTruncated {
		t.Fatal("expected truncated representative with fetch handle")
	}
	evidence, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
		Context: req.Context, FetchHandle: &handle, SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if evidence.Evidence.Text != text || evidence.Citation == nil || evidence.Citation.ChunkId != "c_1" {
		t.Fatalf("unexpected evidence: %+v", evidence)
	}

	path := "a.md"
	version := int64(1)
	page, err := backend.FetchDocument(context.Background(), &indexv1.FetchDocumentRequest{
		Context: req.Context, Document: &indexv1.FetchDocumentRequest_Path{Path: path}, Version: &version, SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if page.NextPageToken == "" || len([]rune(page.Text)) != 20 || page.TotalChars != 45 {
		t.Fatalf("unexpected first page: %+v", page)
	}
}

func TestLoadedSnapshotKeysIncludeTenant(t *testing.T) {
	backend := NewMemoryBackend()
	for _, tenantID := range []string{"t1", "t2"} {
		item := Item{ChunkID: "c_1", EntryID: "e_1", Text: tenantID, Status: "active", TenantID: tenantID,
			Scope: "project:p1", ProjectID: "p1", SourceRef: "a.md#x~0", Vec: []float32{1, 0}}
		data, err := json.Marshal(snapshotArtifact{SchemaVersion: SnapshotSchemaVersion, Items: []Item{item}})
		if err != nil {
			t.Fatal(err)
		}
		manifest := SnapshotManifest{TenantID: tenantID, IndexVersion: "shared-version", FactSeq: 1,
			SchemaVersion: SnapshotSchemaVersion, Checksum: Checksum(data), EmbeddingModel: "model-1", Dimension: 2}
		if _, err := backend.Load(context.Background(), manifest, data); err != nil {
			t.Fatal(err)
		}
	}
	for _, tenantID := range []string{"t1", "t2"} {
		req := testSearchRequest(tenantID, []float32{1, 0})
		req.Context.TenantId = tenantID
		version := "shared-version"
		req.IndexVersion = &version
		response, err := backend.Search(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if len(response.Representatives) != 1 || response.Representatives[0].Text != tenantID {
			t.Fatalf("tenant %s received %+v", tenantID, response.Representatives)
		}
	}
}

func TestFetchEvidenceRejectsCrossProjectAndAmbiguousSourceRef(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{
		{ChunkID: "c_1", EntryID: "e_1", Text: "one", Status: "active", TenantID: "t1", Scope: "project:p1", ProjectID: "p1", SourceRef: "same.md#x~0", Vec: []float32{1, 0}},
		{ChunkID: "c_2", EntryID: "e_2", Text: "two", Status: "active", TenantID: "t1", Scope: "project:p1", ProjectID: "p1", SourceRef: "same.md#x~0", Vec: []float32{1, 0}},
	}, nil)
	ref := "same.md#x~0"
	_, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
		Context: &commonv1.RequestContext{TenantId: "t1", ProjectId: "p1"}, SourceRef: &ref,
	})
	if !errors.Is(err, ErrAmbiguousSourceRef) {
		t.Fatalf("error = %v, want ambiguous source ref", err)
	}
	evidenceID := "ev_1"
	req := testSearchRequest("one", []float32{1, 0})
	req.Context.ProjectId = "p2"
	_, err = backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
		Context: req.Context, EvidenceId: &evidenceID,
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-project fetch error = %v", err)
	}
}

func TestSearchAllowsMatchingOrgAlongsideProjectContext(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{
		{ChunkID: "c_org_ok", EntryID: "e_org_ok", Text: "org ok", Status: "active", TenantID: "t1", Scope: "org:o1", SourceRef: "a.md#组织~0", Vec: []float32{1, 0}},
		{ChunkID: "c_org_bad", EntryID: "e_org_bad", Text: "org bad", Status: "active", TenantID: "t1", Scope: "org:o2", SourceRef: "b.md#组织~0", Vec: []float32{1, 0}},
	}, nil)
	req := testSearchRequest("org", []float32{1, 0})
	req.Context.ProjectId = "p1"
	req.Context.OrgId = "o1"
	response, err := backend.Search(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Representatives) != 1 || response.Representatives[0].ChunkId != "c_org_ok" {
		t.Fatalf("representatives = %+v", response.Representatives)
	}
}

func TestMemoryBackendKeepsTenantActiveSnapshotsIsolated(t *testing.T) {
	backend := NewMemoryBackend()
	manifestA, dataA := testArtifactForTenant(t, "tenant-a", "idx-a", []Item{{
		ChunkID: "c_shared", EntryID: "e_a", Text: "tenant a evidence", Status: "active",
		Scope: "project:p1", ProjectID: "p1", TenantID: "tenant-a", SourceRef: "a.md#section~0", Vec: []float32{1, 0},
	}}, []Document{{
		DocID: "doc_shared", Path: "a.md", Version: 1, Text: "tenant a document",
		TenantID: "tenant-a", ProjectID: "p1", Scope: "project:p1",
	}})
	manifestB, dataB := testArtifactForTenant(t, "tenant-b", "idx-b", []Item{{
		ChunkID: "c_shared", EntryID: "e_b", Text: "tenant b evidence", Status: "active",
		Scope: "project:p1", ProjectID: "p1", TenantID: "tenant-b", SourceRef: "b.md#section~0", Vec: []float32{1, 0},
	}}, []Document{{
		DocID: "doc_shared", Path: "b.md", Version: 1, Text: "tenant b document",
		TenantID: "tenant-b", ProjectID: "p1", Scope: "project:p1",
	}})
	if err := backend.Activate(context.Background(), manifestA, dataA); err != nil {
		t.Fatal(err)
	}
	if err := backend.Activate(context.Background(), manifestB, dataB); err != nil {
		t.Fatal(err)
	}
	if active := backend.Active(); active == nil || active.Manifest.TenantID != "tenant-b" {
		t.Fatalf("global active = %+v, want tenant-b", active)
	}
	if active := backend.ActiveForTenant("tenant-a"); active == nil || active.Manifest.IndexVersion != "idx-a" {
		t.Fatalf("tenant-a active = %+v, want idx-a", active)
	}

	request := testSearchRequest("evidence", []float32{1, 0})
	request.Context.TenantId = "tenant-a"
	searchResponse, err := backend.Search(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if searchResponse.IndexVersion != "idx-a" || len(searchResponse.Representatives) != 1 || searchResponse.Representatives[0].Text != "tenant a evidence" {
		t.Fatalf("tenant-a search = %+v", searchResponse)
	}

	evidenceID := "ev_shared"
	evidenceResponse, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
		Context: request.Context, EvidenceId: &evidenceID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if evidenceResponse.IndexVersion != "idx-a" || evidenceResponse.Evidence.GetText() != "tenant a evidence" {
		t.Fatalf("tenant-a evidence = %+v", evidenceResponse)
	}

	documentResponse, err := backend.FetchDocument(context.Background(), &indexv1.FetchDocumentRequest{
		Context: request.Context,
		Document: &indexv1.FetchDocumentRequest_DocId{
			DocId: "doc_shared",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if documentResponse.IndexVersion != "idx-a" || documentResponse.Text != "tenant a document" {
		t.Fatalf("tenant-a document = %+v", documentResponse)
	}
}
