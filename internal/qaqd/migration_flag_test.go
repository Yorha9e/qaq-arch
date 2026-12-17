package qaqd

import (
	"context"
	"net/http"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/migrationflag"
)

func TestLegacySyncDisabledForNewMigrationMode(t *testing.T) {
	fixture := newTestFixture(t)
	if err := fixture.server.ReloadMigration(migrationflag.Config{DefaultMode: migrationflag.ModeNew}); err != nil {
		t.Fatal(err)
	}
	workerCalled := false
	fixture.worker.submit = func(context.Context, *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error) {
		workerCalled = true
		return &workerv1.SubmitJobResponse{}, nil
	}
	recorder := fixture.request(http.MethodPost, "/v1/ingest", `{"schema_version":"1","path":"doc.md","format":"md","content":"hello","scope":"global","project_id":"","source_type":"formal"}`)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if workerCalled {
		t.Fatal("worker was called after legacy sync was disabled")
	}
}

func TestLegacySyncProjectModeBlocksScopeOnlyRequests(t *testing.T) {
	fixture := newTestFixture(t)
	if err := fixture.server.ReloadMigration(migrationflag.Config{
		DefaultMode:  migrationflag.ModeLegacy,
		ProjectModes: map[string]migrationflag.Mode{"tenant-a/p1": migrationflag.ModeNew},
	}); err != nil {
		t.Fatal(err)
	}
	workerCalled := false
	fixture.worker.submit = func(context.Context, *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error) {
		workerCalled = true
		return &workerv1.SubmitJobResponse{}, nil
	}
	indexCalled := false
	fixture.index.search = func(context.Context, *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
		indexCalled = true
		return &indexv1.SearchResponse{}, nil
	}
	tests := []struct {
		path string
		body string
	}{
		{path: "/v1/ingest", body: `{"schema_version":"1","path":"doc.md","format":"md","content":"hello","scope":"project:p1","source_type":"formal"}`},
		{path: "/v1/retrieve", body: `{"schema_version":"1","query":"hello","filter":{"scope":"project:p1"}}`},
		{path: "/v1/entries", body: `{"schema_version":"1","op":"upsert","entry":{"path":"doc.md","text":"hello","scope":"project:p1"}}`},
		{path: "/v1/feedback", body: `{"schema_version":"1","type":"gap","feedback_scope":"project:p1"}`},
		{path: "/v1/feedback/regression", body: `{"schema_version":"1","scope":"project:p1"}`},
		{path: "/v1/feedback/rollback", body: `{"schema_version":"1","scope":"project:p1","to_version":1}`},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			workerCalled = false
			indexCalled = false
			recorder := fixture.request(http.MethodPost, test.path, test.body)
			if recorder.Code != http.StatusNotFound {
				t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
			}
			if workerCalled || indexCalled {
				t.Fatal("legacy route reached an upstream after project switched to new")
			}
		})
	}
}

func TestMigrationReloadRejectsInvalidAndKeepsPrevious(t *testing.T) {
	fixture := newTestFixture(t)
	if err := fixture.server.ReloadMigration(migrationflag.Config{DefaultMode: migrationflag.ModeLegacy}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.server.ReloadMigration(migrationflag.Config{DefaultMode: migrationflag.Mode("bad")}); err == nil {
		t.Fatal("invalid migration config was accepted")
	}
	if got := fixture.server.migrationConfig().DefaultMode; got != migrationflag.ModeLegacy {
		t.Fatalf("failed reload changed mode to %q", got)
	}
}
