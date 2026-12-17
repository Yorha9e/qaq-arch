package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/index"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"google.golang.org/grpc"
)

func TestListSnapshotManifestsAdminScope(t *testing.T) {
	service, _ := newTestService(t, nil)
	adminCtx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
	rebuildCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
	if _, err := service.RebuildIndex(rebuildCtx, &workerv1.RebuildIndexRequest{
		Context:       testRequestContext(),
		IndexVersion:  "snapshot-list",
		SchemaVersion: serviceSchemaVersion,
	}); err != nil {
		t.Fatalf("RebuildIndex: %v", err)
	}
	response, err := service.ListSnapshotManifests(adminCtx, &workerv1.ListSnapshotManifestsRequest{
		Context:       testRequestContext(),
		SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("ListSnapshotManifests: %v", err)
	}
	if len(response.GetManifests()) != 1 || response.GetManifests()[0].GetIndexVersion() != "snapshot-list" {
		t.Fatalf("manifests = %+v", response.GetManifests())
	}
	workerCtx := transport.WithServiceIdentity(context.Background(), workerServiceIdentity)
	if _, err := service.ListSnapshotManifests(workerCtx, &workerv1.ListSnapshotManifestsRequest{
		Context:       testRequestContext(),
		SchemaVersion: serviceSchemaVersion,
	}); err == nil {
		t.Fatal("non-admin service identity listed snapshot manifests")
	}
}

func TestSnapshotRollbackJobSucceedsAndAudits(t *testing.T) {
	service, db := newTestService(t, nil)
	adminCtx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
	rebuildCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
	if _, err := service.RebuildIndex(rebuildCtx, &workerv1.RebuildIndexRequest{
		Context:       testRequestContext(),
		IndexVersion:  "snapshot-old",
		SchemaVersion: serviceSchemaVersion,
	}); err != nil {
		t.Fatalf("RebuildIndex: %v", err)
	}
	expectedActive := "snapshot-new"
	response, err := service.SubmitJob(adminCtx, &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_SNAPSHOT_ROLLBACK,
		IdempotencyKey: "snapshot-rollback-test",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "snapshot_rollback-v1",
			TypedPayload: &workerv1.JobPayload_SnapshotRollback{SnapshotRollback: &workerv1.SnapshotRollbackPayload{
				TargetIndexVersion:         "snapshot-old",
				ExpectedActiveIndexVersion: &expectedActive,
				Reason:                     "test rollback",
			}},
		},
		SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	job := processSubmittedTestJob(t, service, response.GetJobId())
	if job.Status != jobs.JobStateSucceeded || job.IndexVersion != "snapshot-old" {
		t.Fatalf("job = %+v", job)
	}
	var result map[string]any
	if err := json.Unmarshal(job.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result["active_index_version"] != "snapshot-old" || result["idempotent"] != false {
		t.Fatalf("result = %#v", result)
	}
	if err := compileJobResultSchema(t).Validate(result); err != nil {
		t.Fatalf("job result schema validation: %v", err)
	}
	events := readSnapshotOpsEvents(t, db)
	last := events[len(events)-1]
	if last.Event != "snapshot.rollback_completed" || last.Details["active_index_version"] != "snapshot-old" || last.Details["idempotent"] != false {
		t.Fatalf("last audit = %+v", last)
	}
	if err := store.VerifyChain(context.Background(), db, store.OpsTenantID); err != nil {
		t.Fatalf("VerifyChain: %v", err)
	}
}

func TestSnapshotRollbackJobExpectedActiveConflictFails(t *testing.T) {
	service, _ := newTestService(t, func(context.Context, *indexv1.ActivateSnapshotRequest, ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		return nil, apierr.New(apierr.CodeVersionConflict, "active snapshot version does not match expected version")
	})
	adminCtx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
	artifact := []byte("artifact")
	manifest := store.SnapshotManifest{
		TenantID: "tenant-1", IndexVersion: "snapshot-conflict", FactSeq: 0,
		SchemaVersion: "1", Checksum: index.Checksum(artifact),
		EmbeddingModel: "deterministic-dev", Dimension: 4,
	}
	if err := writeSnapshotTestArtifact(t, service, manifest, artifact); err != nil {
		t.Fatal(err)
	}
	expectedActive := "snapshot-other"
	response, err := service.SubmitJob(adminCtx, &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_SNAPSHOT_ROLLBACK,
		IdempotencyKey: "snapshot-rollback-conflict",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "snapshot_rollback-v1",
			TypedPayload: &workerv1.JobPayload_SnapshotRollback{SnapshotRollback: &workerv1.SnapshotRollbackPayload{
				TargetIndexVersion:         "snapshot-conflict",
				ExpectedActiveIndexVersion: &expectedActive,
			}},
		},
		SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	job := processSubmittedTestJob(t, service, response.GetJobId())
	if job.Status != jobs.JobStateFailed || job.LastErrorCode != string(apierr.CodeVersionConflict) {
		t.Fatalf("job = %+v", job)
	}
}

func TestSnapshotRollbackJobAlreadyActiveIsIdempotent(t *testing.T) {
	activateCalls := 0
	service, _ := newTestService(t, func(context.Context, *indexv1.ActivateSnapshotRequest, ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		activateCalls++
		return nil, errors.New("activation should not be called")
	})
	fake := service.indexClient.(*fakeIndexClient)
	fake.getSnapshot = func(context.Context, *indexv1.GetSnapshotRequest, ...grpc.CallOption) (*indexv1.GetSnapshotResponse, error) {
		return &indexv1.GetSnapshotResponse{Status: &indexv1.SnapshotStatus{
			Manifest: &indexv1.SnapshotManifest{TenantId: "tenant-1", IndexVersion: "snapshot-active"},
			State:    indexv1.SnapshotState_SNAPSHOT_STATE_ACTIVE,
			IsActive: true,
		}}, nil
	}
	manifest := store.SnapshotManifest{
		TenantID: "tenant-1", IndexVersion: "snapshot-active", FactSeq: 0,
		SchemaVersion: "1", Checksum: index.Checksum([]byte("artifact")),
		EmbeddingModel: "deterministic-dev", Dimension: 4,
	}
	if err := writeSnapshotTestArtifact(t, service, manifest, []byte("artifact")); err != nil {
		t.Fatal(err)
	}
	adminCtx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
	response, err := service.SubmitJob(adminCtx, &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_SNAPSHOT_ROLLBACK,
		IdempotencyKey: "snapshot-rollback-active",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "snapshot_rollback-v1",
			TypedPayload: &workerv1.JobPayload_SnapshotRollback{SnapshotRollback: &workerv1.SnapshotRollbackPayload{
				TargetIndexVersion: "snapshot-active",
			}},
		},
		SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	job := processSubmittedTestJob(t, service, response.GetJobId())
	if job.Status != jobs.JobStateSucceeded || activateCalls != 0 {
		t.Fatalf("job = %+v, activate calls = %d", job, activateCalls)
	}
	var result map[string]any
	if err := json.Unmarshal(job.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result["idempotent"] != true {
		t.Fatalf("result = %#v", result)
	}
}

func TestSnapshotRollbackJobRejectsNonAdminIdentity(t *testing.T) {
	service, _ := newTestService(t, nil)
	workerCtx := transport.WithServiceIdentity(context.Background(), workerServiceIdentity)
	_, err := service.SubmitJob(workerCtx, &workerv1.SubmitJobRequest{
		Context:        testRequestContext(),
		JobType:        workerv1.JobType_JOB_TYPE_SNAPSHOT_ROLLBACK,
		IdempotencyKey: "snapshot-rollback-denied",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "snapshot_rollback-v1",
			TypedPayload: &workerv1.JobPayload_SnapshotRollback{SnapshotRollback: &workerv1.SnapshotRollbackPayload{
				TargetIndexVersion: "snapshot-old",
			}},
		},
		SchemaVersion: serviceSchemaVersion,
	})
	if err == nil {
		t.Fatal("non-admin service identity submitted snapshot rollback")
	}
}

func compileJobResultSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	dir := filepath.Join("..", "..", "api", "schemas")
	compiler := jsonschema.NewCompiler()
	jobURL := ""
	for _, name := range []string{"common.schema.json", "job.schema.json"} {
		path := filepath.Join(dir, name)
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var document any
		if err := json.Unmarshal(content, &document); err != nil {
			t.Fatal(err)
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			t.Fatal(err)
		}
		fileURL := (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(absolute), "/")}).String()
		if err := compiler.AddResource(fileURL, document); err != nil {
			t.Fatal(err)
		}
		if name == "job.schema.json" {
			jobURL = fileURL
		}
	}
	schema, err := compiler.Compile(jobURL + "#/$defs/JobResult")
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func writeSnapshotTestArtifact(t *testing.T, service *Service, manifest store.SnapshotManifest, artifact []byte) error {
	t.Helper()
	path, err := service.snapshotArtifactPath(manifest.TenantID, manifest.IndexVersion)
	if err != nil {
		return err
	}
	manifest.ArtifactURI = path
	if err := store.SaveSnapshotManifest(context.Background(), service.db, manifest); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, artifact, 0o600)
}
