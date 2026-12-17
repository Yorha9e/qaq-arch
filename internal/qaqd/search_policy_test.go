package qaqd

import (
	"context"
	"net/http"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/policy"
)

func TestSearchPropagatesCompiledMinSim(t *testing.T) {
	fixture := newTestFixture(t)
	profile := policy.DefaultProfile()
	profile.MinSim = 0.42
	fixture.server.policy = &fakePolicyLoader{profile: profile}

	var gotMinSim *float64
	fixture.index.search = func(_ context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		gotMinSim = request.MinSim
		return &indexv1.SearchResponse{
			Context: request.Context, IndexVersion: "index-1", PolicyVersion: "v1", SchemaVersion: "1",
		}, nil
	}
	recorder := fixture.request(http.MethodPost, "/v1/search", `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"query_text":"hello"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if gotMinSim == nil || *gotMinSim != 0.42 {
		t.Fatalf("SearchRequest.min_sim = %v, want 0.42", gotMinSim)
	}
}
