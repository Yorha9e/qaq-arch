package indexserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/index"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type testArtifact struct {
	SchemaVersion string           `json:"schema_version"`
	Items         []index.Item     `json:"items"`
	Documents     []index.Document `json:"documents"`
}

func testItem() index.Item {
	return index.Item{
		ChunkID:   "c_1",
		EntryID:   "e_1",
		Text:      "evidence",
		Status:    "active",
		Scope:     "project:p1",
		ProjectID: "p1",
		TenantID:  "t1",
		SourceRef: "a.md#section~0",
		Vec:       []float32{1, 0},
	}
}

func writeTestSnapshot(t *testing.T, root, name, version string, items []index.Item) (*indexv1.SnapshotManifest, string) {
	t.Helper()
	return writeTenantTestSnapshot(t, root, name, "t1", version, items)
}

func writeTenantTestSnapshot(t *testing.T, root, name, tenantID, version string, items []index.Item) (*indexv1.SnapshotManifest, string) {
	t.Helper()
	data, err := json.Marshal(testArtifact{
		SchemaVersion: index.SnapshotSchemaVersion,
		Items:         items,
		Documents:     []index.Document{},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return &indexv1.SnapshotManifest{
		TenantId:       tenantID,
		IndexVersion:   version,
		FactSeq:        1,
		SchemaVersion:  index.SnapshotSchemaVersion,
		Checksum:       index.Checksum(data),
		ArtifactUri:    name,
		CreatedAt:      timestamppb.New(time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)),
		EmbeddingModel: "model-1",
		Dimension:      2,
	}, path
}

func activationRequest(manifest *indexv1.SnapshotManifest) *indexv1.ActivateSnapshotRequest {
	return &indexv1.ActivateSnapshotRequest{
		Context:       &commonv1.RequestContext{TenantId: "t1", ProjectId: "p1"},
		Manifest:      manifest,
		SchemaVersion: "1",
	}
}

func requireErrorCode(t *testing.T, err error, want apierr.Code) {
	t.Helper()
	var envelope *apierr.Error
	if !errors.As(err, &envelope) {
		t.Fatalf("error = %v, want *apierr.Error", err)
	}
	if envelope.Code != want {
		t.Fatalf("error code = %q, want %q (%v)", envelope.Code, want, err)
	}
}

func TestActivateSnapshotPermissions(t *testing.T) {
	root := t.TempDir()
	backend := index.NewMemoryBackend()
	service, err := New(Config{SnapshotRoot: root}, backend)
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := writeTestSnapshot(t, root, "one.json", "idx-1", []index.Item{testItem()})
	req := activationRequest(manifest)

	if _, err := service.ActivateSnapshot(context.Background(), req); err == nil {
		t.Fatal("activation without service identity succeeded")
	} else {
		requireErrorCode(t, err, apierr.CodeUnauthorized)
	}

	wrongIdentity := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQD)
	if _, err := service.ActivateSnapshot(wrongIdentity, req); err == nil {
		t.Fatal("activation by qaqd succeeded")
	} else {
		requireErrorCode(t, err, apierr.CodeForbidden)
	}

	worker := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQWorker)
	response, err := service.ActivateSnapshot(worker, req)
	if err != nil {
		t.Fatalf("qaq-worker activation failed: %v", err)
	}
	if response.GetStatus().GetManifest().GetIndexVersion() != "idx-1" || !response.GetStatus().GetIsActive() {
		t.Fatalf("unexpected activation response: %+v", response)
	}

	manifest, _ = writeTestSnapshot(t, root, "two.json", "idx-2", []index.Item{testItem()})
	ctl := transport.WithServiceIdentity(context.Background(), "qaqctl")
	if _, err := service.ActivateSnapshot(ctl, activationRequest(manifest)); err == nil {
		t.Fatal("direct qaqctl activation succeeded")
	} else {
		requireErrorCode(t, err, apierr.CodeForbidden)
	}
	if got := backend.Active().Manifest.IndexVersion; got != "idx-1" {
		t.Fatalf("active index version = %q, want idx-1", got)
	}
}

func TestActivateSnapshotRejectsPathTraversal(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "snapshots")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest, outsidePath := writeTestSnapshot(t, parent, "outside.json", "idx-outside", []index.Item{testItem()})
	backend := index.NewMemoryBackend()
	service, err := New(Config{SnapshotRoot: root}, backend)
	if err != nil {
		t.Fatal(err)
	}
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQWorker)

	for _, artifactURI := range []string{"../outside.json", outsidePath} {
		manifest.ArtifactUri = artifactURI
		if _, err := service.ActivateSnapshot(ctx, activationRequest(manifest)); err == nil {
			t.Fatalf("activation with escaping artifact_uri %q succeeded", artifactURI)
		} else {
			requireErrorCode(t, err, apierr.CodeBadRequest)
		}
		if backend.Active() != nil {
			t.Fatal("path traversal activated a snapshot")
		}
	}

	t.Run("symlink escape", func(t *testing.T) {
		link := filepath.Join(root, "link.json")
		if err := os.Symlink(outsidePath, link); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		manifest.ArtifactUri = "link.json"
		if _, err := service.ActivateSnapshot(ctx, activationRequest(manifest)); err == nil {
			t.Fatal("activation through escaping symlink succeeded")
		} else {
			requireErrorCode(t, err, apierr.CodeBadRequest)
		}
	})
}

func TestActivateSnapshotChecksumFailureKeepsOldActive(t *testing.T) {
	root := t.TempDir()
	backend := index.NewMemoryBackend()
	service, err := New(Config{SnapshotRoot: root}, backend)
	if err != nil {
		t.Fatal(err)
	}
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQWorker)
	oldManifest, _ := writeTestSnapshot(t, root, "old.json", "idx-old", []index.Item{testItem()})
	if _, err := service.ActivateSnapshot(ctx, activationRequest(oldManifest)); err != nil {
		t.Fatal(err)
	}
	oldActive := backend.Active()

	badManifest, badPath := writeTestSnapshot(t, root, "bad.json", "idx-bad", []index.Item{testItem()})
	if err := os.WriteFile(badPath, []byte(`{"schema_version":"1","items":[],"documents":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ActivateSnapshot(ctx, activationRequest(badManifest)); err == nil {
		t.Fatal("checksum mismatch activation succeeded")
	} else {
		requireErrorCode(t, err, apierr.CodeValidationFailed)
	}
	if backend.Active() != oldActive {
		t.Fatal("checksum failure replaced the old active snapshot")
	}
}

func TestActivateSnapshotValidatesSchemaAndDimension(t *testing.T) {
	t.Run("manifest schema", func(t *testing.T) {
		root := t.TempDir()
		backend := index.NewMemoryBackend()
		service, err := New(Config{SnapshotRoot: root}, backend)
		if err != nil {
			t.Fatal(err)
		}
		manifest, _ := writeTestSnapshot(t, root, "schema.json", "idx-schema", []index.Item{testItem()})
		manifest.SchemaVersion = "2"
		ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQWorker)
		if _, err := service.ActivateSnapshot(ctx, activationRequest(manifest)); err == nil {
			t.Fatal("unsupported manifest schema succeeded")
		} else {
			requireErrorCode(t, err, apierr.CodeValidationFailed)
		}
		if backend.Active() != nil {
			t.Fatal("schema failure activated a snapshot")
		}
	})

	t.Run("artifact dimension", func(t *testing.T) {
		root := t.TempDir()
		backend := index.NewMemoryBackend()
		service, err := New(Config{SnapshotRoot: root}, backend)
		if err != nil {
			t.Fatal(err)
		}
		manifest, _ := writeTestSnapshot(t, root, "dimension.json", "idx-dimension", []index.Item{testItem()})
		manifest.Dimension = 3
		ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQWorker)
		if _, err := service.ActivateSnapshot(ctx, activationRequest(manifest)); err == nil {
			t.Fatal("dimension mismatch activation succeeded")
		} else {
			requireErrorCode(t, err, apierr.CodeValidationFailed)
		}
		if backend.Active() != nil {
			t.Fatal("dimension failure activated a snapshot")
		}
	})
}

func TestGetSnapshotAndExpectedActiveVersion(t *testing.T) {
	root := t.TempDir()
	backend := index.NewMemoryBackend()
	service, err := New(Config{SnapshotRoot: root}, backend)
	if err != nil {
		t.Fatal(err)
	}
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQWorker)
	first, _ := writeTestSnapshot(t, root, "first.json", "idx-1", []index.Item{testItem()})
	second, _ := writeTestSnapshot(t, root, "second.json", "idx-2", []index.Item{testItem()})
	third, _ := writeTestSnapshot(t, root, "third.json", "idx-3", []index.Item{testItem()})
	if _, err := service.ActivateSnapshot(ctx, activationRequest(first)); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ActivateSnapshot(ctx, activationRequest(second)); err != nil {
		t.Fatal(err)
	}

	requestContext := &commonv1.RequestContext{TenantId: "t1", ProjectId: "p1"}
	version := "idx-1"
	response, err := service.GetSnapshot(context.Background(), &indexv1.GetSnapshotRequest{
		Context: requestContext, IndexVersion: &version, SchemaVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.GetStatus().GetState() != indexv1.SnapshotState_SNAPSHOT_STATE_LOADED || response.GetStatus().GetIsActive() {
		t.Fatalf("old snapshot status = %+v", response.GetStatus())
	}
	if response.GetActive().GetManifest().GetIndexVersion() != "idx-2" {
		t.Fatalf("active snapshot = %+v", response.GetActive())
	}

	expected := "idx-1"
	req := activationRequest(third)
	req.ExpectedActiveIndexVersion = &expected
	if _, err := service.ActivateSnapshot(ctx, req); err == nil {
		t.Fatal("stale expected active version succeeded")
	} else {
		requireErrorCode(t, err, apierr.CodeVersionConflict)
	}
	if got := backend.Active().Manifest.IndexVersion; got != "idx-2" {
		t.Fatalf("active index version after conflict = %q, want idx-2", got)
	}
}

type failingBackend struct {
	err error
}

func (b *failingBackend) Load(context.Context, index.SnapshotManifest, []byte) (*index.Snapshot, error) {
	return nil, b.err
}
func (b *failingBackend) Active() *index.Snapshot { return nil }
func (b *failingBackend) Search(context.Context, *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
	return nil, b.err
}
func (b *failingBackend) FetchEvidence(context.Context, *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error) {
	return nil, b.err
}
func (b *failingBackend) FetchDocument(context.Context, *indexv1.FetchDocumentRequest) (*indexv1.FetchDocumentResponse, error) {
	return nil, b.err
}
func (b *failingBackend) Activate(context.Context, index.SnapshotManifest, []byte) error {
	return b.err
}

func TestSearchAndFetchFailClosed(t *testing.T) {
	service, err := New(Config{SnapshotRoot: t.TempDir()}, &failingBackend{err: errors.New("backend down")})
	if err != nil {
		t.Fatal(err)
	}
	requestContext := &commonv1.RequestContext{TenantId: "t1", ProjectId: "p1"}

	searchResponse, err := service.Search(context.Background(), &indexv1.SearchRequest{Context: requestContext})
	if searchResponse != nil {
		t.Fatalf("search response = %+v, want nil", searchResponse)
	}
	requireErrorCode(t, err, apierr.CodeIndexUnavailable)

	evidenceResponse, err := service.FetchEvidence(context.Background(), &indexv1.FetchEvidenceRequest{Context: requestContext})
	if evidenceResponse != nil {
		t.Fatalf("evidence response = %+v, want nil", evidenceResponse)
	}
	requireErrorCode(t, err, apierr.CodeIndexUnavailable)

	documentResponse, err := service.FetchDocument(context.Background(), &indexv1.FetchDocumentRequest{Context: requestContext})
	if documentResponse != nil {
		t.Fatalf("document response = %+v, want nil", documentResponse)
	}
	requireErrorCode(t, err, apierr.CodeIndexUnavailable)
}

func TestSnapshotActiveStateIsTenantScoped(t *testing.T) {
	root := t.TempDir()
	backend := index.NewMemoryBackend()
	service, err := New(Config{SnapshotRoot: root}, backend)
	if err != nil {
		t.Fatal(err)
	}
	itemForTenant := func(tenantID string) index.Item {
		item := testItem()
		item.ChunkID = "c_" + tenantID
		item.EntryID = "e_" + tenantID
		item.Text = tenantID + " evidence"
		item.TenantID = tenantID
		return item
	}
	t1v1, _ := writeTenantTestSnapshot(t, root, "t1-v1.json", "t1", "t1-v1", []index.Item{itemForTenant("t1")})
	t2v1, _ := writeTenantTestSnapshot(t, root, "t2-v1.json", "t2", "t2-v1", []index.Item{itemForTenant("t2")})
	t1v2, _ := writeTenantTestSnapshot(t, root, "t1-v2.json", "t1", "t1-v2", []index.Item{itemForTenant("t1")})
	t2v2, _ := writeTenantTestSnapshot(t, root, "t2-v2.json", "t2", "t2-v2", []index.Item{itemForTenant("t2")})

	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQWorker)
	for _, activation := range []struct {
		tenantID     string
		manifest     *indexv1.SnapshotManifest
		wantPrevious string
	}{
		{tenantID: "t1", manifest: t1v1, wantPrevious: ""},
		{tenantID: "t2", manifest: t2v1, wantPrevious: ""},
		{tenantID: "t1", manifest: t1v2, wantPrevious: "t1-v1"},
		{tenantID: "t2", manifest: t2v2, wantPrevious: "t2-v1"},
	} {
		request := activationRequest(activation.manifest)
		request.Context.TenantId = activation.tenantID
		response, err := service.ActivateSnapshot(ctx, request)
		if err != nil {
			t.Fatalf("activate %s/%s: %v", activation.tenantID, activation.manifest.GetIndexVersion(), err)
		}
		if response.GetPreviousActiveIndexVersion() != activation.wantPrevious {
			t.Fatalf("activate %s/%s previous = %q, want %q", activation.tenantID, activation.manifest.GetIndexVersion(), response.GetPreviousActiveIndexVersion(), activation.wantPrevious)
		}
	}

	for _, snapshot := range []struct {
		tenantID string
		old      string
		active   string
	}{
		{tenantID: "t1", old: "t1-v1", active: "t1-v2"},
		{tenantID: "t2", old: "t2-v1", active: "t2-v2"},
	} {
		version := snapshot.old
		response, err := service.GetSnapshot(context.Background(), &indexv1.GetSnapshotRequest{
			Context:       &commonv1.RequestContext{TenantId: snapshot.tenantID, ProjectId: "p1"},
			IndexVersion:  &version,
			SchemaVersion: "1",
		})
		if err != nil {
			t.Fatalf("get %s/%s: %v", snapshot.tenantID, snapshot.old, err)
		}
		if response.GetStatus().GetState() != indexv1.SnapshotState_SNAPSHOT_STATE_LOADED || response.GetStatus().GetIsActive() {
			t.Fatalf("%s/%s status = %+v, want loaded inactive", snapshot.tenantID, snapshot.old, response.GetStatus())
		}
		if response.GetActive().GetManifest().GetTenantId() != snapshot.tenantID || response.GetActive().GetManifest().GetIndexVersion() != snapshot.active {
			t.Fatalf("%s active = %+v, want %s", snapshot.tenantID, response.GetActive(), snapshot.active)
		}

		activeResponse, err := service.GetSnapshot(context.Background(), &indexv1.GetSnapshotRequest{
			Context:       &commonv1.RequestContext{TenantId: snapshot.tenantID, ProjectId: "p1"},
			SchemaVersion: "1",
		})
		if err != nil {
			t.Fatalf("get %s active: %v", snapshot.tenantID, err)
		}
		if !activeResponse.GetStatus().GetIsActive() || activeResponse.GetStatus().GetManifest().GetIndexVersion() != snapshot.active {
			t.Fatalf("%s active status = %+v, want %s", snapshot.tenantID, activeResponse.GetStatus(), snapshot.active)
		}
	}
}

func TestSnapshotRejectsReservedOpsTenant(t *testing.T) {
	root := t.TempDir()
	backend := index.NewMemoryBackend()
	service, err := New(Config{SnapshotRoot: root}, backend)
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := writeTenantTestSnapshot(t, root, "ops.json", "qaq-ops", "ops-1", []index.Item{testItem()})
	request := activationRequest(manifest)
	request.Context.TenantId = "qaq-ops"
	ctx := transport.WithServiceIdentity(context.Background(), transport.ServiceQAQWorker)
	if _, err := service.ActivateSnapshot(ctx, request); err == nil {
		t.Fatal("activation for reserved ops tenant succeeded")
	} else {
		requireErrorCode(t, err, apierr.CodeForbidden)
	}
	if backend.Active() != nil {
		t.Fatal("reserved ops tenant activation changed the active snapshot")
	}
	if _, err := service.GetSnapshot(context.Background(), &indexv1.GetSnapshotRequest{
		Context:       &commonv1.RequestContext{TenantId: "qaq-ops"},
		SchemaVersion: "1",
	}); err == nil {
		t.Fatal("snapshot status for reserved ops tenant succeeded")
	} else {
		requireErrorCode(t, err, apierr.CodeForbidden)
	}
}
