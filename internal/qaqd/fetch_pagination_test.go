package qaqd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/identity"
	"github.com/Yorha9e/qaq-arch/internal/policy"
)

func TestFetchDocumentPaginationUsesEffectivePageSize(t *testing.T) {
	profile := policy.DefaultProfile()
	profile.FetchDocumentPageSize = 20
	profile.FetchDocumentTextMaxChars = 10
	var pageToken string
	indexClient := &fakeIndex{fetchDocument: func(_ context.Context, request *indexv1.FetchDocumentRequest) (*indexv1.FetchDocumentResponse, error) {
		pageToken = request.PageToken
		version := int64(1)
		return &indexv1.FetchDocumentResponse{
			Context: request.Context, DocId: "doc-1", Path: "doc.md", Version: &version,
			Text: "0123456789", TextSha256: "hash", PageSize: 10, TotalChars: 20,
			ProjectId: "p1", Scope: "project:p1", SchemaVersion: "1",
		}, nil
	}}
	server, err := New(Config{
		Authenticator: identity.NewStaticAuthenticator([]identity.Token{{
			Token: "secret", Claims: identity.Claims{Subject: "user", TenantID: "t1", Projects: []string{"p1"}},
		}}),
		Policy:  &fakePolicyLoader{profile: profile},
		Profile: &fakeProfileLoader{},
		Index:   indexClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture := &testFixture{server: server, index: indexClient}
	recorder := fixture.request(http.MethodPost, "/v1/fetch/document", `{"schema_version":"1","context":{"tenant_id":"t1","project_id":"p1"},"doc_id":"doc-1","page":2}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	raw, err := base64.RawURLEncoding.DecodeString(pageToken)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(string(raw), "\x00")
	if len(parts) != 4 || parts[3] != "10" {
		t.Fatalf("page token = %q, want offset 10", raw)
	}
	var response fetchDocumentHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Document.PageSize != 10 || response.Document.TotalPages != 2 {
		t.Fatalf("document pagination = %+v", response.Document)
	}
}
