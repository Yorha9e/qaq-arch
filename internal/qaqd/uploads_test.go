package qaqd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestCreateUploadForwardsManifestAndPolicyLimits(t *testing.T) {
	fixture := newTestFixture(t)
	content := "# Upload\n\nHTTP upload evidence."
	sum := sha256.Sum256([]byte(content))
	hash := hex.EncodeToString(sum[:])
	var captured *workerv1.CreateUploadSessionRequest
	fixture.worker.createUpload = func(_ context.Context, request *workerv1.CreateUploadSessionRequest) (*workerv1.CreateUploadSessionResponse, error) {
		captured = request
		return &workerv1.CreateUploadSessionResponse{
			Upload: testUploadSessionProto(request), SchemaVersion: SchemaVersion,
		}, nil
	}
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1","policy_id":"default"},"package_format":"markdown_metadata_v1","files":[{"file_id":"file-1","path":"docs/upload.md","format":"md","size_bytes":` + jsonNumber(len(content)) + `,"sha256":"` + hash + `"}]}`
	recorder := uploadRequest(fixture, http.MethodPost, "/v1/uploads", body, "upload-create-1")
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if captured == nil || captured.IdempotencyKey != "upload-create-1" || len(captured.Files) != 1 {
		t.Fatalf("captured request = %+v", captured)
	}
	if captured.MaxFileBytes != 10*1024*1024 || captured.MaxTotalBytes != 128*1024*1024 {
		t.Fatalf("policy limits = %d/%d", captured.MaxFileBytes, captured.MaxTotalBytes)
	}
	var response uploadSessionView
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.UploadID == "" || response.JobID == "" || response.ManifestSHA256 == "" || response.Status != "created" {
		t.Fatalf("response = %+v", response)
	}
}

func TestUploadFileForwardsBytesAndReturnsVerifiedReceipt(t *testing.T) {
	fixture := newTestFixture(t)
	content := "# Upload\n\nBytes."
	sum := sha256.Sum256([]byte(content))
	hash := hex.EncodeToString(sum[:])
	fixture.worker.uploadFile = func(_ context.Context, request *workerv1.UploadFileRequest) (*workerv1.UploadFileResponse, error) {
		if string(request.Content) != content {
			t.Fatalf("uploaded content = %q", request.Content)
		}
		return &workerv1.UploadFileResponse{
			Receipt: &workerv1.UploadFileReceipt{
				UploadId: request.UploadId, FileId: request.FileId, SizeBytes: int64(len(content)),
				Sha256: hash, Status: workerv1.UploadFileState_UPLOAD_FILE_STATE_VERIFIED,
			},
			Upload:        testUploadSessionProto(&workerv1.CreateUploadSessionRequest{Context: request.Context}),
			SchemaVersion: SchemaVersion,
		}, nil
	}
	recorder := uploadRequest(fixture, http.MethodPut, "/v1/uploads/upload-1/files/file-1", content, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var receipt uploadFileReceiptView
	if err := json.Unmarshal(recorder.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Status != "verified" || receipt.SHA256 != hash || receipt.SizeBytes != int64(len(content)) {
		t.Fatalf("receipt = %+v", receipt)
	}
}

func TestCreateUploadRejectsTraversalAndCrossTenantBeforeWorker(t *testing.T) {
	fixture := newTestFixture(t)
	called := false
	fixture.worker.createUpload = func(context.Context, *workerv1.CreateUploadSessionRequest) (*workerv1.CreateUploadSessionResponse, error) {
		called = true
		return nil, nil
	}
	hash := strings.Repeat("a", 64)
	traversal := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"package_format":"markdown_metadata_v1","files":[{"file_id":"file-1","path":"../secret.md","format":"md","size_bytes":1,"sha256":"` + hash + `"}]}`
	recorder := uploadRequest(fixture, http.MethodPost, "/v1/uploads", traversal, "upload-create-1")
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("traversal status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	crossTenant := `{"schema_version":"1","context":{"tenant_id":"tenant-b","project_id":"p1"},"package_format":"markdown_metadata_v1","files":[{"file_id":"file-1","path":"docs/a.md","format":"md","size_bytes":1,"sha256":"` + hash + `"}]}`
	recorder = uploadRequest(fixture, http.MethodPost, "/v1/uploads", crossTenant, "upload-create-1")
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if called {
		t.Fatal("invalid upload reached worker")
	}
}

func TestCommitUploadRequiresIdempotencyKey(t *testing.T) {
	fixture := newTestFixture(t)
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"manifest_sha256":"` + strings.Repeat("a", 64) + `"}`
	recorder := uploadRequest(fixture, http.MethodPost, "/v1/uploads/upload-1/commit", body, "")
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestUploadRejectsMismatchedWorkerResponses(t *testing.T) {
	fixture := newTestFixture(t)
	fixture.worker.uploadFile = func(_ context.Context, request *workerv1.UploadFileRequest) (*workerv1.UploadFileResponse, error) {
		return &workerv1.UploadFileResponse{
			Receipt: &workerv1.UploadFileReceipt{
				UploadId: request.UploadId, FileId: "wrong-file", SizeBytes: 1,
				Sha256: strings.Repeat("a", 64), Status: workerv1.UploadFileState_UPLOAD_FILE_STATE_VERIFIED,
			},
			Upload:        testUploadSessionProto(&workerv1.CreateUploadSessionRequest{Context: request.Context}),
			SchemaVersion: SchemaVersion,
		}, nil
	}
	recorder := uploadRequest(fixture, http.MethodPut, "/v1/uploads/upload-1/files/file-1", "x", "")
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("mismatched receipt status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	fixture.worker.commitUpload = func(_ context.Context, request *workerv1.CommitUploadRequest) (*workerv1.CommitUploadResponse, error) {
		return &workerv1.CommitUploadResponse{
			UploadId: "wrong-upload", JobId: "job-1", Status: workerv1.JobState_JOB_STATE_COMMITTED,
			SchemaVersion: SchemaVersion,
		}, nil
	}
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"manifest_sha256":"` + strings.Repeat("a", 64) + `"}`
	recorder = uploadRequest(fixture, http.MethodPost, "/v1/uploads/upload-1/commit", body, "commit-1")
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("mismatched commit status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestCommitAndGetUploadSession(t *testing.T) {
	fixture := newTestFixture(t)
	hash := strings.Repeat("a", 64)
	fixture.worker.commitUpload = func(_ context.Context, request *workerv1.CommitUploadRequest) (*workerv1.CommitUploadResponse, error) {
		if request.IdempotencyKey != "commit-1" || request.ManifestSha256 != hash {
			t.Fatalf("commit request = %+v", request)
		}
		return &workerv1.CommitUploadResponse{
			UploadId: request.UploadId, JobId: "job-1", Status: workerv1.JobState_JOB_STATE_COMMITTED,
			SchemaVersion: SchemaVersion,
		}, nil
	}
	fixture.worker.getUpload = func(_ context.Context, request *workerv1.GetUploadSessionRequest) (*workerv1.GetUploadSessionResponse, error) {
		session := testUploadSessionProto(&workerv1.CreateUploadSessionRequest{Context: request.Context})
		session.Status = workerv1.JobState_JOB_STATE_COMMITTED
		return &workerv1.GetUploadSessionResponse{Upload: session, SchemaVersion: SchemaVersion}, nil
	}
	body := `{"schema_version":"1","context":{"tenant_id":"tenant-a","project_id":"p1"},"manifest_sha256":"` + hash + `"}`
	recorder := uploadRequest(fixture, http.MethodPost, "/v1/uploads/upload-1/commit", body, "commit-1")
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("commit status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var commit uploadCommitResponseView
	if err := json.Unmarshal(recorder.Body.Bytes(), &commit); err != nil {
		t.Fatal(err)
	}
	if commit.Status != "committed" || commit.JobID != "job-1" {
		t.Fatalf("commit response = %+v", commit)
	}
	recorder = uploadRequest(fixture, http.MethodGet, "/v1/uploads/upload-1", "", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("get status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var session uploadSessionView
	if err := json.Unmarshal(recorder.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	if session.Status != "committed" || session.UploadID != "upload-1" {
		t.Fatalf("session = %+v", session)
	}
}

func uploadRequest(fixture *testFixture, method, path, body, idempotencyKey string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer secret")
	request.Header.Set("X-Request-ID", "req-upload-1")
	request.Header.Set("Content-Type", "application/octet-stream")
	if strings.HasSuffix(path, "/commit") || path == "/v1/uploads" {
		request.Header.Set("Content-Type", "application/json")
	}
	if idempotencyKey != "" {
		request.Header.Set("Idempotency-Key", idempotencyKey)
	}
	recorder := httptest.NewRecorder()
	fixture.server.Handler().ServeHTTP(recorder, request)
	return recorder
}

func testUploadSessionProto(request *workerv1.CreateUploadSessionRequest) *workerv1.UploadSession {
	now := timestamppb.Now()
	session := &workerv1.UploadSession{
		UploadId: "upload-1", JobId: "job-1", Context: request.Context,
		Status: workerv1.JobState_JOB_STATE_CREATED, PackageFormat: "markdown_metadata_v1",
		ManifestSha256: strings.Repeat("a", 64), CreatedAt: now, UpdatedAt: now,
		ExpiresAt: timestamppb.New(now.AsTime().Add(time.Hour)), SchemaVersion: SchemaVersion,
	}
	for _, file := range request.Files {
		session.Files = append(session.Files, &workerv1.UploadFile{
			FileId: file.FileId, Path: file.Path, Format: file.Format, SizeBytes: file.SizeBytes,
			Sha256: file.Sha256, Status: workerv1.UploadFileState_UPLOAD_FILE_STATE_PENDING,
		})
	}
	return session
}

func jsonNumber(value int) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
