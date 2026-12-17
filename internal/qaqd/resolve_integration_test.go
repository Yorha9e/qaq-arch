package qaqd

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/identity"
	"github.com/Yorha9e/qaq-arch/internal/index"
	"github.com/Yorha9e/qaq-arch/internal/indexserver"
)

func newResolveIntegrationFixture(t *testing.T, items []index.Item) *testFixture {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"schema_version": "1",
		"items":          items,
		"documents":      []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest := index.SnapshotManifest{
		TenantID: "tenant-a", IndexVersion: "idx-1", FactSeq: 1, SchemaVersion: "1",
		Checksum: index.Checksum(data), EmbeddingModel: "model-1", Dimension: 2,
	}
	backend := index.NewMemoryBackend()
	if err := backend.Activate(context.Background(), manifest, data); err != nil {
		t.Fatal(err)
	}
	service, err := indexserver.New(indexserver.Config{SnapshotRoot: t.TempDir()}, backend)
	if err != nil {
		t.Fatal(err)
	}
	indexClient := &fakeIndex{
		fetchEvidence: func(ctx context.Context, request *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
			return service.FetchEvidence(ctx, request)
		},
	}
	server, err := New(Config{
		Authenticator: identity.NewStaticAuthenticator([]identity.Token{{
			Token: "secret",
			Claims: identity.Claims{
				Subject: "user-1", TenantID: "tenant-a", Projects: []string{"p1"}, Orgs: []string{"o1"},
			},
		}}),
		Policy:  &fakePolicyLoader{},
		Profile: &fakeProfileLoader{},
		Index:   indexClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &testFixture{server: server, index: indexClient}
}

func TestResolveIntegrationFiltersClaimsVisibility(t *testing.T) {
	fixture := newResolveIntegrationFixture(t, []index.Item{
		{
			ChunkID: "c_p1", EntryID: "e_p1", Text: "visible body",
			Path: "doc.md", Section: "构建", BlockIdx: 0, QuotePrefix: "visible body", QuoteSuffix: "visible body",
			Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "tenant-a",
			SourceRef: "doc.md#构建~0", Version: 1, Vec: []float32{1, 0},
		},
		{
			ChunkID: "c_p2", EntryID: "e_p2", Text: "hidden quote",
			Path: "doc.md", Section: "构建", BlockIdx: 0, QuotePrefix: "hidden quote", QuoteSuffix: "hidden quote",
			Status: "active", Scope: "project:p2", ProjectID: "p2", TenantID: "tenant-a",
			SourceRef: "doc.md#构建~0", Version: 2, Vec: []float32{0, 1},
		},
	})
	recorder := fixture.request(http.MethodPost, "/v1/resolve", `{"schema_version":"1","context":{"tenant_id":"tenant-a"},"source_ref":"doc.md#构建~0","quote":"hidden quote"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response resolveHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.State != "drifted" || response.Entry == nil || response.Entry.ID != "e_p1" {
		t.Fatalf("response = %+v", response)
	}
}

func TestResolveIntegrationUnresolvedAndEmptySection(t *testing.T) {
	fixture := newResolveIntegrationFixture(t, []index.Item{{
		ChunkID: "c_1", EntryID: "e_1", Text: "body",
		Path: "doc.md", Section: "", BlockIdx: 0, QuotePrefix: "body", QuoteSuffix: "body",
		Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "tenant-a",
		SourceRef: "doc.md#~0", Version: 1, Vec: []float32{1, 0},
	}})

	recorder := fixture.request(http.MethodPost, "/v1/resolve", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"source_ref":"missing.md#~0"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("unresolved status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var unresolved resolveHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &unresolved); err != nil {
		t.Fatal(err)
	}
	if unresolved.State != "unresolved" || unresolved.Entry != nil || string(unresolved.Citation) != "null" {
		t.Fatalf("unresolved = %+v", unresolved)
	}

	recorder = fixture.request(http.MethodPost, "/v1/resolve", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"source_ref":"doc.md#~0"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("empty section status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var resolved resolveHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &resolved); err != nil {
		t.Fatal(err)
	}
	if resolved.State != "resolved" || resolved.Entry == nil || resolved.Entry.Path != "doc.md" || resolved.Entry.Section != "" {
		t.Fatalf("empty section = %+v", resolved)
	}
}

func TestResolveIntegrationMultipleMatchesReturnResolved(t *testing.T) {
	fixture := newResolveIntegrationFixture(t, []index.Item{
		{
			ChunkID: "c_old", EntryID: "e_old", Text: "old body",
			Path: "doc.md", Section: "s", BlockIdx: 0, QuotePrefix: "old body", QuoteSuffix: "old body",
			Status: "historical", Scope: "project:p1", ProjectID: "p1", TenantID: "tenant-a",
			SourceRef: "doc.md#s~0", Version: 1, Vec: []float32{1, 0},
		},
		{
			ChunkID: "c_new", EntryID: "e_new", Text: "new body",
			Path: "doc.md", Section: "s", BlockIdx: 0, QuotePrefix: "new body", QuoteSuffix: "new body",
			Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "tenant-a",
			SourceRef: "doc.md#s~0", Version: 2, Vec: []float32{0, 1},
		},
	})
	recorder := fixture.request(http.MethodPost, "/v1/resolve", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"source_ref":"doc.md#s~0"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response resolveHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.State != "resolved" || response.Entry == nil || response.Entry.ID != "e_new" {
		t.Fatalf("response = %+v", response)
	}
}
