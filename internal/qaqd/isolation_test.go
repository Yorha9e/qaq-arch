package qaqd

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/identity"
	"github.com/Yorha9e/qaq-arch/internal/index"
	"github.com/Yorha9e/qaq-arch/internal/indexserver"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

const (
	projectP1Text = "p1 visible knowledge"
	projectP2Text = "p2 confidential knowledge"
)

type sqliteProjectFixture struct {
	fixture   *testFixture
	backend   *index.MemoryBackend
	documents map[string]index.Document
}

func newSQLiteProjectFixture(t *testing.T) *sqliteProjectFixture {
	t.Helper()
	ctx := context.Background()
	db, err := store.OpenRW(filepath.Join(t.TempDir(), "qaq.db"), 5000)
	if err != nil {
		t.Fatalf("OpenRW: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	for _, document := range []struct {
		projectID string
		path      string
		text      string
	}{
		{projectID: "p1", path: "p1.md", text: projectP1Text},
		{projectID: "p2", path: "p2.md", text: projectP2Text},
	} {
		entryID := "e_" + document.projectID
		chunkID := "c_" + document.projectID
		sourceRef := document.path + "#section~0"
		if _, err := db.RW().ExecContext(ctx, `INSERT INTO entries
			(id, tenant_id, content_hash, path, section, block_idx, text, scope, project_id,
			 status, source_type, version, source_ref, created_seq, updated_seq)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			entryID, "t1", sha256Hex(document.text), document.path, "section", 0, document.text,
			"project:"+document.projectID, document.projectID, "active", "formal", 1, sourceRef, 1, 1); err != nil {
			t.Fatalf("insert entry %s: %v", entryID, err)
		}
		if _, err := db.RW().ExecContext(ctx, `INSERT INTO chunks
			(chunk_id, tenant_id, text, entry_ids, project_id, scope, status)
			VALUES(?,?,?,?,?,?,?)`,
			chunkID, "t1", document.text, `["`+entryID+`"]`, document.projectID,
			"project:"+document.projectID, "active"); err != nil {
			t.Fatalf("insert chunk %s: %v", chunkID, err)
		}
		embedding := make([]byte, 4*4)
		binary.LittleEndian.PutUint32(embedding[0:4], math.Float32bits(1))
		if _, err := db.RW().ExecContext(ctx, `INSERT INTO vectors(chunk_id, tenant_id, embedding, dim) VALUES(?,?,?,?)`,
			chunkID, "t1", embedding, 4); err != nil {
			t.Fatalf("insert vector %s: %v", chunkID, err)
		}
	}

	manifest, data, err := index.BuildArtifact(ctx, db, "t1", "idx-t1", "snapshot.json", "deterministic-dev", 4, 1)
	if err != nil {
		t.Fatalf("BuildArtifact: %v", err)
	}
	backend := index.NewMemoryBackend()
	if err := backend.Activate(ctx, manifest, data); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	indexService, err := indexserver.New(indexserver.Config{SnapshotRoot: t.TempDir()}, backend)
	if err != nil {
		t.Fatalf("indexserver.New: %v", err)
	}
	indexClient := &fakeIndex{
		search: func(ctx context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
			return indexService.Search(ctx, request)
		},
		fetchDocument: func(ctx context.Context, request *indexv1.FetchDocumentRequest) (*indexv1.FetchDocumentResponse, error) {
			return indexService.FetchDocument(ctx, request)
		},
	}
	embedder := &fakeEmbedder{}
	server, err := New(Config{
		Authenticator: identity.NewStaticAuthenticator([]identity.Token{{
			Token: "secret",
			Claims: identity.Claims{
				Subject: "user-1", TenantID: "t1", Projects: []string{"p1"},
			},
		}}),
		Policy:   &fakePolicyLoader{},
		Profile:  &fakeProfileLoader{},
		Embedder: embedder,
		Index:    indexClient,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	documents := make(map[string]index.Document)
	for _, document := range backend.Active().Documents {
		documents[document.ProjectID] = document
	}
	if len(documents) != 2 {
		t.Fatalf("documents = %+v, want p1 and p2", documents)
	}
	return &sqliteProjectFixture{
		fixture:   &testFixture{server: server, index: indexClient, worker: &fakeWorker{}, embedder: embedder},
		backend:   backend,
		documents: documents,
	}
}

func TestFetchDocumentFailsClosedWithoutProjectContext(t *testing.T) {
	fixture := newSQLiteProjectFixture(t)
	p2 := fixture.documents["p2"]
	body := fmt.Sprintf(`{"schema_version":"1","context":{"tenant_id":"t1"},"doc_id":%q}`, p2.DocID)
	recorder := fixture.fixture.request(http.MethodPost, "/v1/fetch/document", body)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), projectP2Text) {
		t.Fatalf("unauthorized document body leaked p2 text: %s", recorder.Body.String())
	}

	p1 := fixture.documents["p1"]
	body = fmt.Sprintf(`{"schema_version":"1","context":{"tenant_id":"t1","project_id":"p1"},"doc_id":%q}`, p1.DocID)
	recorder = fixture.fixture.request(http.MethodPost, "/v1/fetch/document", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response fetchDocumentHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Document.DocID != p1.DocID || response.Document.ProjectID != "p1" || response.Document.Text != projectP1Text {
		t.Fatalf("document = %+v, want p1 document %s", response.Document, p1.DocID)
	}
}

func TestOrgOnlyIdentityDoesNotFailClosedWith503(t *testing.T) {
	fixture := newSQLiteProjectFixture(t)
	server, err := New(Config{
		Authenticator: identity.NewStaticAuthenticator([]identity.Token{{
			Token: "secret",
			Claims: identity.Claims{
				Subject: "org-user", TenantID: "t1", Orgs: []string{"o1"},
			},
		}}),
		Policy:   &fakePolicyLoader{},
		Profile:  &fakeProfileLoader{},
		Embedder: fixture.fixture.embedder,
		Index:    fixture.fixture.index,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	orgFixture := &testFixture{server: server, index: fixture.fixture.index, embedder: fixture.fixture.embedder}
	for _, path := range []string{"/v1/search", "/v1/retrieve"} {
		body := `{"schema_version":"1","query":"knowledge","filter":{}}`
		if path == "/v1/search" {
			body = `{"schema_version":"1","context":{"tenant_id":"t1"},"query_text":"knowledge","include_raw_candidates":true}`
		}
		recorder := orgFixture.request(http.MethodPost, path, body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s status = %d, body = %s", path, recorder.Code, recorder.Body.String())
		}
		if strings.Contains(recorder.Body.String(), projectP1Text) || strings.Contains(recorder.Body.String(), projectP2Text) {
			t.Fatalf("%s leaked project data to org-only identity: %s", path, recorder.Body.String())
		}
	}
}

func TestSearchAndRetrieveOnlyReturnAuthorizedProject(t *testing.T) {
	fixture := newSQLiteProjectFixture(t)

	t.Run("search", func(t *testing.T) {
		body := `{"schema_version":"1","context":{"tenant_id":"t1"},"query_text":"knowledge","include_raw_candidates":true}`
		recorder := fixture.fixture.request(http.MethodPost, "/v1/search", body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
		}
		if strings.Contains(recorder.Body.String(), projectP2Text) || strings.Contains(recorder.Body.String(), "p2.md") {
			t.Fatalf("search leaked p2 data: %s", recorder.Body.String())
		}
		var response searchHTTPResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		var representatives []representativeView
		if err := json.Unmarshal(response.Representatives, &representatives); err != nil {
			t.Fatal(err)
		}
		var rawCandidates []rawCandidateView
		if err := json.Unmarshal(response.RawCandidates, &rawCandidates); err != nil {
			t.Fatal(err)
		}
		if response.PoolSize != 1 || len(representatives) != 1 || len(rawCandidates) != 1 {
			t.Fatalf("pool=%d representatives=%+v raw=%+v", response.PoolSize, representatives, rawCandidates)
		}
		if representatives[0].ProjectID != "p1" || representatives[0].Text != projectP1Text {
			t.Fatalf("representative = %+v, want p1", representatives[0])
		}
		if rawCandidates[0].ProjectID != "p1" || rawCandidates[0].ChunkID != "c_p1" {
			t.Fatalf("raw candidate = %+v, want p1", rawCandidates[0])
		}
	})

	t.Run("retrieve", func(t *testing.T) {
		body := `{"schema_version":"1","query":"knowledge","filter":{}}`
		recorder := fixture.fixture.request(http.MethodPost, "/v1/retrieve", body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
		}
		if strings.Contains(recorder.Body.String(), projectP2Text) || strings.Contains(recorder.Body.String(), "p2.md") {
			t.Fatalf("retrieve leaked p2 data: %s", recorder.Body.String())
		}
		var response legacyRetrieveResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.PoolSize != 1 || len(response.Hits) != 1 {
			t.Fatalf("pool=%d hits=%+v", response.PoolSize, response.Hits)
		}
		if response.Hits[0].Meta.ProjectID != "p1" || response.Hits[0].Text != projectP1Text {
			t.Fatalf("hit = %+v, want p1", response.Hits[0])
		}
	})
}
