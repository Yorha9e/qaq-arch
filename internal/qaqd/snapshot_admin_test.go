package qaqd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestAdminSnapshotStatusAggregatesActiveAndHistory(t *testing.T) {
	fixture := newAdminTestFixture(t)
	manifest := &indexv1.SnapshotManifest{
		TenantId:       "tenant-a",
		IndexVersion:   "idx-new",
		FactSeq:        9,
		SchemaVersion:  "1",
		Checksum:       strings.Repeat("a", 64),
		ArtifactUri:    "/snapshots/idx-new.json",
		CreatedAt:      timestamppb.Now(),
		EmbeddingModel: "model-1",
		Dimension:      4,
	}
	fixture.server.index = &fakeIndex{getSnapshot: func(_ context.Context, request *indexv1.GetSnapshotRequest) (*indexv1.GetSnapshotResponse, error) {
		if request.GetContext().GetTenantId() != "tenant-a" {
			t.Fatalf("index tenant = %q", request.GetContext().GetTenantId())
		}
		return &indexv1.GetSnapshotResponse{Status: &indexv1.SnapshotStatus{Manifest: manifest, State: indexv1.SnapshotState_SNAPSHOT_STATE_ACTIVE, IsActive: true}, Active: &indexv1.SnapshotStatus{Manifest: manifest}}, nil
	}}
	fixture.worker.listSnapshots = func(_ context.Context, request *workerv1.ListSnapshotManifestsRequest) (*workerv1.ListSnapshotManifestsResponse, error) {
		if request.GetContext().GetTenantId() != "tenant-a" {
			t.Fatalf("worker tenant = %q", request.GetContext().GetTenantId())
		}
		return &workerv1.ListSnapshotManifestsResponse{Manifests: []*indexv1.SnapshotManifest{manifest}, SchemaVersion: SchemaVersion}, nil
	}
	recorder := fixture.request(http.MethodGet, "/v1/admin/snapshot", "", adminWriteToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response snapshotStatusView
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.TenantID != "tenant-a" || response.Active.GetIndexVersion() != "idx-new" || len(response.History) != 1 || response.InProgress != nil {
		t.Fatalf("response = %+v", response)
	}
}

func TestAdminSnapshotStatusWithoutActiveReturnsNull(t *testing.T) {
	fixture := newAdminTestFixture(t)
	fixture.server.index = &fakeIndex{getSnapshot: func(context.Context, *indexv1.GetSnapshotRequest) (*indexv1.GetSnapshotResponse, error) {
		return nil, apierr.New(apierr.CodeNotFound, "no active snapshot")
	}}
	fixture.worker.listSnapshots = func(context.Context, *workerv1.ListSnapshotManifestsRequest) (*workerv1.ListSnapshotManifestsResponse, error) {
		return &workerv1.ListSnapshotManifestsResponse{Manifests: []*indexv1.SnapshotManifest{}, SchemaVersion: SchemaVersion}, nil
	}
	recorder := fixture.request(http.MethodGet, "/v1/admin/snapshot", "", adminWriteToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response snapshotStatusView
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Active != nil || response.InProgress != nil || len(response.History) != 0 {
		t.Fatalf("response = %+v", response)
	}
}

func TestAdminSnapshotTenantIsolation(t *testing.T) {
	fixture := newAdminTestFixture(t)
	recorder := fixture.request(http.MethodGet, "/v1/admin/snapshot?tenant=tenant-b", "", adminWriteToken)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestAdminSnapshotRollbackSubmitsAsyncJob(t *testing.T) {
	fixture := newAdminTestFixture(t)
	var submitted *workerv1.SubmitJobRequest
	fixture.worker.submit = func(_ context.Context, request *workerv1.SubmitJobRequest) (*workerv1.SubmitJobResponse, error) {
		submitted = request
		return &workerv1.SubmitJobResponse{
			JobId: "job_rollback",
			Job: &workerv1.JobStatus{
				JobId:         "job_rollback",
				Context:       request.GetContext(),
				JobType:       workerv1.JobType_JOB_TYPE_SNAPSHOT_ROLLBACK,
				Status:        workerv1.JobState_JOB_STATE_COMMITTED,
				Stage:         "committed",
				CreatedAt:     timestamppb.Now(),
				UpdatedAt:     timestamppb.Now(),
				SchemaVersion: SchemaVersion,
			},
			SchemaVersion: SchemaVersion,
		}, nil
	}
	expectedActive := "idx-new"
	body := adminJSONBody(t, snapshotRollbackRequest{
		SchemaVersion:              SchemaVersion,
		Context:                    &requestContextInput{TenantID: "tenant-a"},
		TargetIndexVersion:         "idx-old",
		ExpectedActiveIndexVersion: &expectedActive,
		Reason:                     "operator rollback",
	})
	recorder := fixture.request(http.MethodPost, "/v1/admin/snapshot/rollback", body, adminWriteToken)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if submitted == nil || submitted.GetJobType() != workerv1.JobType_JOB_TYPE_SNAPSHOT_ROLLBACK || submitted.GetWait() {
		t.Fatalf("submitted = %+v", submitted)
	}
	payload := submitted.GetPayload().GetSnapshotRollback()
	if payload == nil || payload.GetTargetIndexVersion() != "idx-old" || payload.GetExpectedActiveIndexVersion() != expectedActive || payload.GetReason() != "operator rollback" {
		t.Fatalf("payload = %+v", payload)
	}
	if submitted.GetContext().GetTenantId() != "tenant-a" || submitted.GetIdempotencyKey() == "" {
		t.Fatalf("context/key = %+v / %q", submitted.GetContext(), submitted.GetIdempotencyKey())
	}
	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response["job_id"] != "job_rollback" || response["status"] != "committed" {
		t.Fatalf("response = %#v", response)
	}
}

func TestAdminSnapshotRollbackRejectsOpsTenant(t *testing.T) {
	fixture := newAdminTestFixture(t)
	body := adminJSONBody(t, snapshotRollbackRequest{
		SchemaVersion:      SchemaVersion,
		Context:            &requestContextInput{TenantID: "qaq-ops"},
		TargetIndexVersion: "idx-old",
	})
	recorder := fixture.request(http.MethodPost, "/v1/admin/snapshot/rollback", body, adminAllAccessToken)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestAdminJobReadAllAccessCanSelectTenant(t *testing.T) {
	fixture := newAdminTestFixture(t)
	var requestedTenant string
	fixture.worker.adminGet = func(_ context.Context, request *workerv1.GetJobRequest) (*workerv1.GetJobResponse, error) {
		requestedTenant = request.GetContext().GetTenantId()
		return &workerv1.GetJobResponse{Job: &workerv1.JobStatus{
			JobId:         "job_cross_tenant",
			Context:       request.GetContext(),
			JobType:       workerv1.JobType_JOB_TYPE_SNAPSHOT_ROLLBACK,
			Status:        workerv1.JobState_JOB_STATE_SUCCEEDED,
			Stage:         "succeeded",
			CreatedAt:     timestamppb.Now(),
			UpdatedAt:     timestamppb.Now(),
			SchemaVersion: SchemaVersion,
		}, SchemaVersion: SchemaVersion}, nil
	}
	recorder := fixture.request(http.MethodGet, "/v1/admin/jobs/job_cross_tenant?tenant=tenant-b", "", adminAllAccessToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if requestedTenant != "tenant-b" {
		t.Fatalf("requested tenant = %q", requestedTenant)
	}
}

func TestAdminSnapshotStatusFailsClosedOnIndexError(t *testing.T) {
	fixture := newAdminTestFixture(t)
	fixture.server.index = &fakeIndex{getSnapshot: func(context.Context, *indexv1.GetSnapshotRequest) (*indexv1.GetSnapshotResponse, error) {
		return nil, errors.New("index unavailable")
	}}
	recorder := fixture.request(http.MethodGet, "/v1/admin/snapshot", "", adminWriteToken)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}
