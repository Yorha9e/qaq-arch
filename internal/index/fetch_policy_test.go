package index

import (
	"context"
	"encoding/json"
	"testing"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
)

func TestFetchHonorsPolicyLimits(t *testing.T) {
	ctx := context.Background()
	manifest := SnapshotManifest{
		TenantID:       "t1",
		IndexVersion:   "idx-1",
		SchemaVersion:  SnapshotSchemaVersion,
		EmbeddingModel: "deterministic-dev",
		Dimension:      1,
	}
	artifact, err := json.Marshal(snapshotArtifact{
		SchemaVersion: SnapshotSchemaVersion,
		Items: []Item{{
			ChunkID: "c_1", EntryID: "e_1", EvidenceID: "ev_1", Text: "abcdefghij",
			Path: "doc.md", Section: "s", Title: "doc s", Status: "active", Scope: "project:p1",
			ProjectID: "p1", TenantID: "t1", SourceRef: "doc.md#s~0", Version: 2, SupersedesID: "e_old", Vec: []float32{1},
		}},
		Documents: []Document{{
			DocID: "doc_1", Path: "doc.md", Version: 1, Text: "abcdefghij", TenantID: "t1", ProjectID: "p1", Scope: "project:p1",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest.Checksum = Checksum(artifact)
	backend := NewMemoryBackend()
	if err := backend.Activate(ctx, manifest, artifact); err != nil {
		t.Fatal(err)
	}
	requestContext := &commonv1.RequestContext{TenantId: "t1", ProjectId: "p1", SchemaVersion: "1"}

	evidence, err := backend.FetchEvidence(ctx, &indexv1.FetchEvidenceRequest{
		Context: requestContext, EvidenceId: stringPointer("ev_1"), FetchEvidenceTextMaxChars: 4, SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if evidence.Evidence.Text != "abcd" || !evidence.Evidence.TextTruncated || evidence.Evidence.FetchHandle == "" {
		t.Fatalf("fetch evidence = %+v", evidence.Evidence)
	}
	if evidence.Evidence.TextSha256 != sha256Hex("abcdefghij") {
		t.Fatalf("fetch evidence hash = %q", evidence.Evidence.TextSha256)
	}
	if evidence.Evidence.SupersedesId != "e_old" {
		t.Fatalf("fetch evidence supersedes_id = %q, want e_old", evidence.Evidence.SupersedesId)
	}

	page, err := backend.FetchDocument(ctx, &indexv1.FetchDocumentRequest{
		Context: requestContext, Document: &indexv1.FetchDocumentRequest_DocId{DocId: "doc_1"},
		FetchDocumentPageSize: 3, FetchDocumentTextMaxChars: 2, SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if page.Text != "ab" || !page.TextTruncated || page.NextPageToken == "" || page.PageSize != 2 {
		t.Fatalf("fetch document page = %+v", page)
	}
	next, err := backend.FetchDocument(ctx, &indexv1.FetchDocumentRequest{
		Context: requestContext, Document: &indexv1.FetchDocumentRequest_DocId{DocId: "doc_1"},
		PageToken: page.NextPageToken, FetchDocumentPageSize: 3, FetchDocumentTextMaxChars: 2, SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if next.Text != "cd" {
		t.Fatalf("next page = %q, want cd", next.Text)
	}
}

func stringPointer(value string) *string { return &value }
