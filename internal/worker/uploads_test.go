package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/ingest"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc"
)

type testUploadFile struct {
	fileID  string
	path    string
	content string
}

func TestUploadCommitEndToEnd(t *testing.T) {
	service, db := newTestService(t, nil)
	if err := service.ConfigureUploads(t.TempDir(), time.Hour); err != nil {
		t.Fatal(err)
	}
	content := "# Uploaded\n\nUploaded evidence must be searchable."
	created := createTestUpload(t, service, []testUploadFile{{fileID: "file-1", path: "docs/upload.md", content: content}})
	uploadTestFile(t, service, created.Upload.UploadId, "file-1", content)
	replay, err := service.UploadFile(context.Background(), &workerv1.UploadFileRequest{
		Context: testRequestContext(), UploadId: created.Upload.UploadId, FileId: "file-1",
		Content: []byte(content), SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("replay UploadFile: %v", err)
	}
	if replay.Upload.Status != workerv1.JobState_JOB_STATE_UPLOADED {
		t.Fatalf("replay upload status = %v", replay.Upload.Status)
	}
	commitTestUpload(t, service, created.Upload)
	if _, err := db.RW().Exec(`UPDATE upload_sessions SET expires_at=? WHERE id=?`, time.Now().Add(-time.Minute).UnixNano(), created.Upload.UploadId); err != nil {
		t.Fatalf("expire committed upload: %v", err)
	}

	job := processSubmittedTestJob(t, service, created.Upload.JobId)
	if job.Status != jobs.JobStateSucceeded {
		t.Fatalf("upload job status = %q error=%s:%s", job.Status, job.LastErrorCode, job.LastErrorMessage)
	}
	if job.FactSeq <= 0 || job.IndexVersion == "" {
		t.Fatalf("upload job missing publication result: %+v", job)
	}
	session, err := service.uploadStore.GetSession(context.Background(), created.Upload.UploadId)
	if err != nil {
		t.Fatal(err)
	}
	if session.Status != jobs.JobStateSucceeded || session.FactSeq != job.FactSeq || session.IndexVersion != job.IndexVersion {
		t.Fatalf("upload session = %+v, job = %+v", session, job)
	}
	baseContext := testRequestContext()
	baseContext.ProjectId = ""
	readModel, err := service.GetUploadSession(context.Background(), &workerv1.GetUploadSessionRequest{
		Context: baseContext, UploadId: created.Upload.UploadId, SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	if readModel.Upload.Context.ProjectId != "p1" || readModel.Upload.Context.PolicyId != "policy-1" {
		t.Fatalf("upload read model lost original scope/policy: %+v", readModel.Upload.Context)
	}
	var entries int
	if err := db.RO().Get(&entries, `SELECT COUNT(*) FROM entries WHERE tenant_id=?`, "tenant-1"); err != nil {
		t.Fatal(err)
	}
	if entries != 1 {
		t.Fatalf("entries = %d, want 1", entries)
	}
	if err := store.VerifyChain(context.Background(), db, "tenant-1"); err != nil {
		t.Fatalf("VerifyChain: %v", err)
	}
}

func TestUploadRejectsChecksumMismatchAndPrematureCommit(t *testing.T) {
	service, _ := newTestService(t, nil)
	if err := service.ConfigureUploads(t.TempDir(), time.Hour); err != nil {
		t.Fatal(err)
	}
	content := "# Upload\n\nCorrect content."
	created := createTestUpload(t, service, []testUploadFile{{fileID: "file-1", path: "docs/upload.md", content: content}})
	if _, err := service.UploadFile(context.Background(), &workerv1.UploadFileRequest{
		Context: testRequestContext(), UploadId: created.Upload.UploadId, FileId: "file-1",
		Content: []byte("tampered"), SchemaVersion: serviceSchemaVersion,
	}); err == nil {
		t.Fatal("checksum mismatch was accepted")
	}
	if _, err := service.CommitUpload(context.Background(), &workerv1.CommitUploadRequest{
		Context: testRequestContext(), UploadId: created.Upload.UploadId, IdempotencyKey: "commit-1",
		ManifestSha256: created.Upload.ManifestSha256, SchemaVersion: serviceSchemaVersion,
	}); err == nil {
		t.Fatal("commit before upload was accepted")
	}
}

func TestUploadPartialPublishesSuccessfulFilesAndRetryResumes(t *testing.T) {
	service, db := newTestService(t, nil)
	if err := service.ConfigureUploads(t.TempDir(), time.Hour); err != nil {
		t.Fatal(err)
	}
	base := embed.NewDeterministic("deterministic-dev", 4)
	flaky := &failOnceEmbedder{inner: base, failOnCall: 2}
	service.ingest = ingest.NewService(db, flaky, "")
	files := []testUploadFile{
		{fileID: "file-1", path: "docs/one.md", content: "# One\n\nFirst file."},
		{fileID: "file-2", path: "docs/two.md", content: "# Two\n\nSecond file."},
	}
	created := createTestUpload(t, service, files)
	for _, file := range files {
		uploadTestFile(t, service, created.Upload.UploadId, file.fileID, file.content)
	}
	commitTestUpload(t, service, created.Upload)

	partial := processSubmittedTestJob(t, service, created.Upload.JobId)
	if partial.Status != jobs.JobStatePartial {
		t.Fatalf("first status = %q error=%s:%s", partial.Status, partial.LastErrorCode, partial.LastErrorMessage)
	}
	if partial.FactSeq <= 0 || partial.IndexVersion == "" {
		t.Fatalf("partial upload did not publish successful facts: %+v", partial)
	}
	var entries int
	if err := db.RO().Get(&entries, `SELECT COUNT(*) FROM entries WHERE tenant_id=?`, "tenant-1"); err != nil {
		t.Fatal(err)
	}
	if entries != 1 {
		t.Fatalf("entries after partial = %d, want 1", entries)
	}

	adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
	if _, err := service.RetryJob(adminCtx, &workerv1.RetryJobRequest{
		Context: testRequestContext(), JobId: created.Upload.JobId, Reason: "embedding recovered",
		SchemaVersion: serviceSchemaVersion,
	}); err != nil {
		t.Fatalf("RetryJob: %v", err)
	}
	succeeded := processSubmittedTestJob(t, service, created.Upload.JobId)
	if succeeded.Status != jobs.JobStateSucceeded {
		t.Fatalf("retry status = %q error=%s:%s", succeeded.Status, succeeded.LastErrorCode, succeeded.LastErrorMessage)
	}
	if err := db.RO().Get(&entries, `SELECT COUNT(*) FROM entries WHERE tenant_id=?`, "tenant-1"); err != nil {
		t.Fatal(err)
	}
	if entries != 2 {
		t.Fatalf("entries after retry = %d, want 2", entries)
	}
	session, err := service.uploadStore.GetSession(context.Background(), created.Upload.UploadId)
	if err != nil {
		t.Fatal(err)
	}
	if session.Status != jobs.JobStateSucceeded {
		t.Fatalf("session after retry = %q", session.Status)
	}
	for _, file := range session.Files {
		if file.Status != "verified" || file.IngestedAt == nil {
			t.Fatalf("file after retry = %+v", file)
		}
	}
	if err := store.VerifyChain(context.Background(), db, "tenant-1"); err != nil {
		t.Fatalf("VerifyChain: %v", err)
	}
}

func TestSubmitJobRejectsUploadCommitWithoutSession(t *testing.T) {
	service, _ := newTestService(t, nil)
	_, err := service.SubmitJob(context.Background(), &workerv1.SubmitJobRequest{
		Context: testRequestContext(), JobType: workerv1.JobType_JOB_TYPE_UPLOAD_COMMIT,
		IdempotencyKey: "direct-upload-commit",
		Payload: &workerv1.JobPayload{
			SchemaVersion: "upload_commit-v1",
			TypedPayload: &workerv1.JobPayload_UploadCommit{UploadCommit: &workerv1.UploadCommitPayload{
				UploadId: "upload-1", ManifestSha256: strings.Repeat("a", 64),
			}},
		},
		SchemaVersion: serviceSchemaVersion,
	})
	if err == nil || apierr.FromError(err, "").Code != apierr.CodeBadRequest {
		t.Fatalf("direct upload_commit error = %v, want bad_request", err)
	}
}

func TestUploadRetryPublishesCurrentTenantWaterLevel(t *testing.T) {
	activations := 0
	service, _ := newTestService(t, func(ctx context.Context, request *indexv1.ActivateSnapshotRequest, opts ...grpc.CallOption) (*indexv1.ActivateSnapshotResponse, error) {
		activations++
		if activations == 1 {
			return nil, errors.New("temporary index outage")
		}
		return activeActivationResponse(request.GetManifest()), nil
	})
	service.maxAttempts = 1
	if err := service.ConfigureUploads(t.TempDir(), time.Hour); err != nil {
		t.Fatal(err)
	}
	content := "# Retry publish\n\nPublish after a concurrent tenant write."
	created := createTestUpload(t, service, []testUploadFile{{fileID: "file-1", path: "docs/retry-publish.md", content: content}})
	uploadTestFile(t, service, created.Upload.UploadId, "file-1", content)
	commitTestUpload(t, service, created.Upload)

	failed := processSubmittedTestJob(t, service, created.Upload.JobId)
	if failed.Status != jobs.JobStateFailed || failed.FactSeq <= 0 {
		t.Fatalf("first upload = %+v", failed)
	}
	oldFactSeq := failed.FactSeq
	concurrentIngest := submitTestJob(t, service, workerv1.JobType_JOB_TYPE_INGEST, testIngestPayload(), "advance-tenant-water-level")
	if job := processSubmittedTestJob(t, service, concurrentIngest.GetJobId()); job.Status != jobs.JobStateSucceeded {
		t.Fatalf("concurrent ingest job = %+v", job)
	}

	adminCtx := transport.WithServiceIdentity(context.Background(), "qaq-admin")
	if _, err := service.RetryJob(adminCtx, &workerv1.RetryJobRequest{
		Context: testRequestContext(), JobId: created.Upload.JobId, Reason: "index recovered",
		SchemaVersion: serviceSchemaVersion,
	}); err != nil {
		t.Fatalf("RetryJob: %v", err)
	}
	succeeded := processSubmittedTestJob(t, service, created.Upload.JobId)
	if succeeded.Status != jobs.JobStateSucceeded {
		t.Fatalf("retry status = %q error=%s:%s", succeeded.Status, succeeded.LastErrorCode, succeeded.LastErrorMessage)
	}
	if succeeded.FactSeq <= oldFactSeq {
		t.Fatalf("retry fact_seq = %d, want greater than stale %d", succeeded.FactSeq, oldFactSeq)
	}
}

func TestUploadRejectsUnsafeTenantBeforeArtifactWrite(t *testing.T) {
	service, _ := newTestService(t, nil)
	uploadRoot := t.TempDir()
	if err := service.ConfigureUploads(uploadRoot, time.Hour); err != nil {
		t.Fatal(err)
	}
	content := "# Unsafe tenant"
	sum := sha256.Sum256([]byte(content))
	unsafeContext := testRequestContext()
	unsafeContext.TenantId = "../../escape"
	_, err := service.CreateUploadSession(context.Background(), &workerv1.CreateUploadSessionRequest{
		Context: unsafeContext, IdempotencyKey: "unsafe-tenant", PackageFormat: "markdown_metadata_v1",
		Files: []*workerv1.UploadFileManifest{{
			FileId: "file-1", Path: "docs/a.md", Format: "md", SizeBytes: int64(len(content)),
			Sha256: hex.EncodeToString(sum[:]),
		}},
		MaxFileBytes: 1 << 20, MaxTotalBytes: 2 << 20, SchemaVersion: serviceSchemaVersion,
	})
	if err == nil || apierr.FromError(err, "").Code != apierr.CodeBadRequest {
		t.Fatalf("unsafe tenant error = %v, want bad_request", err)
	}
	for _, target := range []string{
		filepath.Join(uploadRoot, "escape"),
		filepath.Clean(filepath.Join(uploadRoot, "..", "..", "escape")),
	} {
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("unsafe artifact path %s was created: %v", target, err)
		}
	}
}

func TestUploadAuthorizationAndCancellation(t *testing.T) {
	service, _ := newTestService(t, nil)
	if err := service.ConfigureUploads(t.TempDir(), time.Hour); err != nil {
		t.Fatal(err)
	}
	created := createTestUpload(t, service, []testUploadFile{{fileID: "file-1", path: "docs/a.md", content: "# A"}})
	otherTenant := testRequestContext()
	otherTenant.TenantId = "tenant-2"
	if _, err := service.GetUploadSession(context.Background(), &workerv1.GetUploadSessionRequest{
		Context: otherTenant, UploadId: created.Upload.UploadId, SchemaVersion: serviceSchemaVersion,
	}); err == nil || apierr.FromError(err, "").Code != apierr.CodeNotFound {
		t.Fatalf("cross-tenant upload error = %v, want not_found", err)
	}
	otherActor := testRequestContext()
	otherActor.ActorOrServiceIdentity = "actor-2"
	if _, err := service.GetUploadSession(context.Background(), &workerv1.GetUploadSessionRequest{
		Context: otherActor, UploadId: created.Upload.UploadId, SchemaVersion: serviceSchemaVersion,
	}); err == nil || apierr.FromError(err, "").Code != apierr.CodeNotFound {
		t.Fatalf("cross-actor upload error = %v, want not_found", err)
	}
	cancelled, err := service.CancelJob(context.Background(), &workerv1.CancelJobRequest{
		Context: testRequestContext(), JobId: created.Upload.JobId, Reason: "user cancelled",
		SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	if cancelled.Job.Status != workerv1.JobState_JOB_STATE_CANCELLED {
		t.Fatalf("cancelled job = %+v", cancelled.Job)
	}
	session, err := service.uploadStore.GetSession(context.Background(), created.Upload.UploadId)
	if err != nil {
		t.Fatal(err)
	}
	if session.Status != jobs.JobStateCancelled {
		t.Fatalf("cancelled session status = %q", session.Status)
	}
	if _, ok, err := service.jobStore.ClaimJob(context.Background(), "worker-test", time.Now()); err != nil || ok {
		t.Fatalf("cancelled upload was claimable: ok=%v err=%v", ok, err)
	}
}

type failOnceEmbedder struct {
	inner      embed.Embedder
	failOnCall int
	calls      int
	failed     bool
}

func (f *failOnceEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	return f.inner.Embed(ctx, text)
}

func (f *failOnceEmbedder) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	f.calls++
	if f.calls == f.failOnCall && !f.failed {
		f.failed = true
		return nil, errors.New("temporary embedding outage")
	}
	return f.inner.EmbedBatch(ctx, texts)
}

func (f *failOnceEmbedder) Model() string  { return f.inner.Model() }
func (f *failOnceEmbedder) Dimension() int { return f.inner.Dimension() }

func createTestUpload(t *testing.T, service *Service, files []testUploadFile) *workerv1.CreateUploadSessionResponse {
	t.Helper()
	manifests := make([]*workerv1.UploadFileManifest, 0, len(files))
	for _, file := range files {
		sum := sha256.Sum256([]byte(file.content))
		manifests = append(manifests, &workerv1.UploadFileManifest{
			FileId: file.fileID, Path: file.path, Format: "md", SizeBytes: int64(len(file.content)),
			Sha256: hex.EncodeToString(sum[:]),
		})
	}
	response, err := service.CreateUploadSession(context.Background(), &workerv1.CreateUploadSessionRequest{
		Context: testRequestContext(), IdempotencyKey: "upload-create-" + files[0].fileID,
		PackageFormat: "markdown_metadata_v1", Files: manifests,
		MaxFileBytes: 1 << 20, MaxTotalBytes: 2 << 20, SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("CreateUploadSession: %v", err)
	}
	return response
}

func uploadTestFile(t *testing.T, service *Service, uploadID, fileID, content string) {
	t.Helper()
	response, err := service.UploadFile(context.Background(), &workerv1.UploadFileRequest{
		Context: testRequestContext(), UploadId: uploadID, FileId: fileID,
		Content: []byte(content), SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("UploadFile %s: %v", fileID, err)
	}
	if response.Receipt == nil || response.Receipt.Status != workerv1.UploadFileState_UPLOAD_FILE_STATE_VERIFIED {
		t.Fatalf("UploadFile receipt = %+v", response.Receipt)
	}
}

func commitTestUpload(t *testing.T, service *Service, session *workerv1.UploadSession) {
	t.Helper()
	response, err := service.CommitUpload(context.Background(), &workerv1.CommitUploadRequest{
		Context: testRequestContext(), UploadId: session.UploadId, IdempotencyKey: "commit-" + session.UploadId,
		ManifestSha256: session.ManifestSha256, SchemaVersion: serviceSchemaVersion,
	})
	if err != nil {
		t.Fatalf("CommitUpload: %v", err)
	}
	if response.JobId != session.JobId || response.Status != workerv1.JobState_JOB_STATE_COMMITTED {
		t.Fatalf("CommitUpload response = %+v", response)
	}
}

func TestUploadSourceTypeLeavesFrontmatterAuthoritative(t *testing.T) {
	if got := uploadSourceType(uploadMetadata{}); got != "" {
		t.Fatalf("uploadSourceType without metadata = %q, want empty", got)
	}
	if got := uploadSourceType(uploadMetadata{SourceType: "meeting"}); got != "meeting" {
		t.Fatalf("uploadSourceType with metadata = %q, want meeting", got)
	}
}

func TestUploadWithoutSourceTypeMetadataPreservesFrontmatter(t *testing.T) {
	service, db := newTestService(t, nil)
	if err := service.ConfigureUploads(t.TempDir(), time.Hour); err != nil {
		t.Fatal(err)
	}
	content := "---\nsource_type: meeting\n---\n# Uploaded\n\nFrontmatter source evidence."
	created := createTestUpload(t, service, []testUploadFile{{fileID: "file-1", path: "docs/upload-source.md", content: content}})
	uploadTestFile(t, service, created.Upload.UploadId, "file-1", content)
	commitTestUpload(t, service, created.Upload)

	job := processSubmittedTestJob(t, service, created.Upload.JobId)
	if job.Status != jobs.JobStateSucceeded {
		t.Fatalf("upload job status = %q error=%s:%s", job.Status, job.LastErrorCode, job.LastErrorMessage)
	}
	var sourceType string
	if err := db.RO().QueryRow(`SELECT source_type FROM entries WHERE tenant_id=? AND path=?`, "tenant-1", "docs/upload-source.md").Scan(&sourceType); err != nil {
		t.Fatal(err)
	}
	if sourceType != "meeting" {
		t.Fatalf("entry source_type = %q, want meeting", sourceType)
	}
}
