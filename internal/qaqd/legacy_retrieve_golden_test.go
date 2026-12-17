package qaqd

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
)

func legacyRetrieveGoldenBody(t *testing.T) []byte {
	t.Helper()
	fixture := newTestFixture(t)
	fixture.index.search = func(_ context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		return &indexv1.SearchResponse{
			Context:         request.Context,
			IndexVersion:    "idx-retrieve-golden",
			PolicyVersion:   request.Context.PolicyVersion,
			SnapshotFactSeq: 7,
			PoolSize:        3,
			Folded:          1,
			SchemaVersion:   SchemaVersion,
			Representatives: []*indexv1.Representative{
				{
					ChunkId: "c_000000000000000000000001", EntryId: "e_000000000000000000000001",
					EvidenceId: "ev_000000000000000000000001", Rank: 1,
					Text: "Governance evidence body.", TextSha256: "retrieve-golden-text-hash",
					Sim: 0.91, Rrf: 0.75, Bm25: 0.5, MatchedBy: []string{"dense", "bm25"},
					Qualified: true, Status: "active", Version: 2, Date: "2026-12-06",
					SourceType: "formal", Scope: "project:p1", ProjectId: "p1", TenantId: "tenant-a",
					SourceRef: "docs/governance.md#规则~0", CanonicalId: "e_000000000000000000000002",
					Alias: true, Conflict: true, ConflictWith: []string{"e_000000000000000000000003"},
					AnchorState: "resolved", DocumentId: "doc_000000000000000000000001",
					CurrentDocumentVersion: 2, SupersedesId: "e_000000000000000000000004",
				},
				{
					ChunkId: "c_000000000000000000000002", EntryId: "e_000000000000000000000002",
					EvidenceId: "ev_000000000000000000000002", Rank: 2,
					Text: "Canonical evidence body.", TextSha256: "retrieve-golden-canonical-hash",
					Sim: 0.82, Rrf: 0.65, Bm25: 0.4, MatchedBy: []string{"dense"},
					Qualified: true, Status: "active", Version: 1,
					SourceType: "project_doc", Scope: "project:p1", ProjectId: "p1", TenantId: "tenant-a",
					SourceRef: "docs/canonical.md#规则~0", AnchorState: "resolved",
					DocumentId: "doc_000000000000000000000002", CurrentDocumentVersion: 1,
				},
			},
		}, nil
	}
	recorder := fixture.request(http.MethodPost, "/v1/retrieve", `{"schema_version":"1","query":"governance evidence","filter":{"project_id":"p1","scope":"project:p1"},"k":6}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	return append([]byte(nil), recorder.Body.Bytes()...)
}

func TestLegacyRetrieveGolden(t *testing.T) {
	path := filepath.Join("..", "..", "tests", "parity", "golden", "retrieve-golden.json")
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := legacyRetrieveGoldenBody(t)
	if string(got) != string(want) {
		t.Fatalf("legacy retrieve response changed:\n got: %s\nwant: %s", got, want)
	}
}
