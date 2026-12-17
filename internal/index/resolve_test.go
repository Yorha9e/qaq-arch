package index

import (
	"context"
	"errors"
	"testing"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
)

func resolveTestItems() []Item {
	return []Item{
		{
			ChunkID: "c_old", EntryID: "e_old", Text: "构建命令 make build",
			Path: "doc.md", Section: "构建", BlockIdx: 0,
			QuotePrefix: "构建命令 make build", QuoteSuffix: "构建命令 make build",
			Status: "historical", Scope: "project:p1", ProjectID: "p1", TenantID: "t1",
			SourceRef: "doc.md#构建~0", Version: 1, Vec: []float32{1, 0},
		},
		{
			ChunkID: "c_new", EntryID: "e_new", Text: "构建命令已改为 bazel build。",
			Path: "doc.md", Section: "构建", BlockIdx: 0,
			QuotePrefix: "构建命令已改为", QuoteSuffix: "bazel build。",
			Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1",
			SourceRef: "doc.md#构建~0", Version: 2, Vec: []float32{0, 1},
		},
	}
}

func resolveTestContext() *commonv1.RequestContext {
	return &commonv1.RequestContext{TenantId: "t1", ProjectId: "p1", PolicyId: "default", PolicyVersion: "v1", ConfigHash: "cfg", SchemaVersion: "1"}
}

func TestFetchEvidenceResolveQuoteRelocatesVersions(t *testing.T) {
	backend := activateTestSnapshot(t, resolveTestItems(), nil)
	tests := []struct {
		name    string
		quote   string
		state   string
		entryID string
	}{
		{name: "position only", state: "resolved", entryID: "e_new"},
		{name: "historical quote", quote: "构建命令 make build", state: "drifted", entryID: "e_old"},
		{name: "current quote", quote: "构建命令已改为", state: "resolved", entryID: "e_new"},
		{name: "changed quote", quote: "不存在的摘录", state: "drifted", entryID: "e_new"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
				Context: resolveTestContext(), SourceRef: stringPointer("doc.md#构建~0"),
				ResolveQuote: stringPointer(test.quote), SchemaVersion: "1",
			})
			if err != nil {
				t.Fatal(err)
			}
			if response.Evidence.AnchorState != test.state || response.Evidence.EntryId != test.entryID {
				t.Fatalf("evidence = state:%q entry:%q, want state:%q entry:%q", response.Evidence.AnchorState, response.Evidence.EntryId, test.state, test.entryID)
			}
			if response.Citation == nil || response.Citation.EntryId != test.entryID {
				t.Fatalf("citation = %+v", response.Citation)
			}
		})
	}
}

func TestFetchEvidenceResolveQuoteBlockMovedAndMissing(t *testing.T) {
	backend := activateTestSnapshot(t, resolveTestItems(), nil)
	response, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
		Context: resolveTestContext(), SourceRef: stringPointer("doc.md#构建~5"),
		ResolveQuote: stringPointer(""), SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Evidence.AnchorState != "drifted" || response.Evidence.EntryId != "e_new" {
		t.Fatalf("moved block = %+v", response.Evidence)
	}

	for _, sourceRef := range []string{"missing.md#构建~0", "doc.md#不存在~9"} {
		_, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
			Context: resolveTestContext(), SourceRef: stringPointer(sourceRef),
			ResolveQuote: stringPointer(""), SchemaVersion: "1",
		})
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("source_ref %q error = %v, want ErrNotFound", sourceRef, err)
		}
	}
}

func TestFetchEvidenceResolveQuoteUsesFullTextBeforeTruncation(t *testing.T) {
	text := "prefix body tail"
	backend := activateTestSnapshot(t, []Item{{
		ChunkID: "c_1", EntryID: "e_1", Text: text,
		Path: "doc.md", Section: "s", BlockIdx: 0, QuotePrefix: "prefix body tail", QuoteSuffix: "prefix body tail",
		Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1",
		SourceRef: "doc.md#s~0", Version: 1, Vec: []float32{1, 0},
	}}, nil)
	response, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
		Context: resolveTestContext(), SourceRef: stringPointer("doc.md#s~0"),
		ResolveQuote: stringPointer("tail"), FetchEvidenceTextMaxChars: 4, SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Evidence.AnchorState != "resolved" {
		t.Fatalf("anchor state = %q", response.Evidence.AnchorState)
	}
	if !response.Evidence.TextTruncated || response.Evidence.Text != "pref" {
		t.Fatalf("text policy = %+v", response.Evidence)
	}
	if response.Evidence.TextSha256 != sha256Hex(text) {
		t.Fatalf("text hash = %q", response.Evidence.TextSha256)
	}
}

func TestFetchEvidenceResolveQuoteFiltersUnauthorizedCandidates(t *testing.T) {
	items := resolveTestItems()
	items = append(items, Item{
		ChunkID: "c_p2", EntryID: "e_p2", Text: "构建命令 make build",
		Path: "doc.md", Section: "构建", BlockIdx: 0, QuotePrefix: "构建命令 make build", QuoteSuffix: "构建命令 make build",
		Status: "active", Scope: "project:p2", ProjectID: "p2", TenantID: "t1",
		SourceRef: "doc.md#构建~0", Version: 3, Vec: []float32{1, 0},
	})
	backend := activateTestSnapshot(t, items, nil)
	response, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
		Context: resolveTestContext(), SourceRef: stringPointer("doc.md#构建~0"),
		ResolveQuote: stringPointer("构建命令 make build"), SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Evidence.EntryId != "e_old" {
		t.Fatalf("unauthorized candidate leaked into resolve: %+v", response.Evidence)
	}
}

func TestFetchEvidenceResolveQuoteExactSelectorValidatesWithoutRelocating(t *testing.T) {
	backend := activateTestSnapshot(t, resolveTestItems(), nil)
	response, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
		Context: resolveTestContext(), EvidenceId: stringPointer("ev_new"),
		ResolveQuote: stringPointer("构建命令 make build"), SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Evidence.AnchorState != "drifted" || response.Evidence.EntryId != "e_new" {
		t.Fatalf("exact selector relocated: %+v", response.Evidence)
	}
}

func TestFetchEvidenceWithoutResolveQuoteKeepsAmbiguity(t *testing.T) {
	backend := activateTestSnapshot(t, resolveTestItems(), nil)
	_, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
		Context: resolveTestContext(), SourceRef: stringPointer("doc.md#构建~0"), SchemaVersion: "1",
	})
	if !errors.Is(err, ErrAmbiguousSourceRef) {
		t.Fatalf("error = %v, want ErrAmbiguousSourceRef", err)
	}
}

func TestFetchEvidenceResolveSupportsLegacyArtifactFields(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{{
		ChunkID: "c_legacy", EntryID: "e_legacy", Text: "legacy body",
		Path: "doc.md", Section: "s", Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1",
		SourceRef: "doc.md#s~3", Version: 1, Vec: []float32{1, 0},
	}}, nil)
	response, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
		Context: resolveTestContext(), SourceRef: stringPointer("doc.md#s~3"),
		ResolveQuote: stringPointer(""), SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Evidence.AnchorState != "resolved" || response.Evidence.EntryId != "e_legacy" {
		t.Fatalf("legacy artifact resolve = %+v", response.Evidence)
	}
}

func TestFetchEvidenceResolveFiltersVisibility(t *testing.T) {
	items := []Item{
		{
			ChunkID: "c_p1", EntryID: "e_p1", Text: "visible body",
			Path: "doc.md", Section: "构建", BlockIdx: 0, QuotePrefix: "visible body", QuoteSuffix: "visible body",
			Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1",
			SourceRef: "doc.md#构建~0", Version: 1, Vec: []float32{1, 0},
		},
		{
			ChunkID: "c_p2", EntryID: "e_p2", Text: "hidden quote",
			Path: "doc.md", Section: "构建", BlockIdx: 0, QuotePrefix: "hidden quote", QuoteSuffix: "hidden quote",
			Status: "active", Scope: "project:p2", ProjectID: "p2", TenantID: "t1",
			SourceRef: "doc.md#构建~0", Version: 2, Vec: []float32{0, 1},
		},
	}
	backend := activateTestSnapshot(t, items, nil)
	requestContext := resolveTestContext()
	requestContext.ProjectId = ""
	response, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
		Context: requestContext, SourceRef: stringPointer("doc.md#构建~0"),
		ResolveQuote:  stringPointer("hidden quote"),
		Visibility:    &commonv1.VisibilityContext{Scopes: []string{"project:p1"}, ProjectIds: []string{"p1"}},
		SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Evidence.EntryId != "e_p1" || response.Evidence.AnchorState != "drifted" {
		t.Fatalf("visibility resolve = %+v", response.Evidence)
	}
}

func TestFetchEvidenceResolveAcceptsFetchHandle(t *testing.T) {
	backend := activateTestSnapshot(t, resolveTestItems(), nil)
	handle := makeFetchHandle("t1", "idx-1", "c_new")
	response, err := backend.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{
		Context: resolveTestContext(), FetchHandle: stringPointer(handle),
		ResolveQuote: stringPointer("构建命令已改为"), SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Evidence.EntryId != "e_new" || response.Evidence.AnchorState != "resolved" {
		t.Fatalf("fetch handle resolve = %+v", response.Evidence)
	}
}
