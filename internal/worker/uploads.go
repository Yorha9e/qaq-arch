package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"github.com/Yorha9e/qaq-arch/internal/upload"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const defaultUploadTTL = 24 * time.Hour

var uploadIdentifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// ConfigureUploads configures worker-owned upload artifacts and session expiry.
func (s *Service) ConfigureUploads(root string, ttl time.Duration) error {
	if s == nil {
		return errors.New("worker: service is required")
	}
	if strings.TrimSpace(root) == "" {
		return errors.New("worker: upload root is required")
	}
	if ttl <= 0 {
		ttl = defaultUploadTTL
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("worker: resolve upload root: %w", err)
	}
	s.uploadRoot = absRoot
	s.uploadTTL = ttl
	return nil
}

// CreateUploadSession atomically creates the session, manifest, and reserved job.
func (s *Service) CreateUploadSession(ctx context.Context, req *workerv1.CreateUploadSessionRequest) (*workerv1.CreateUploadSessionResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "CreateUploadSession request is required")
	}
	requestCtx, err := s.normalizeRequestContext(ctx, req.GetContext(), req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	if !uploadIdentifierPattern.MatchString(req.GetIdempotencyKey()) {
		return nil, apierr.New(apierr.CodeBadRequest, "invalid idempotency_key").WithRequestID(requestCtx.GetRequestId())
	}
	if req.GetPackageFormat() != "markdown_metadata_v1" {
		return nil, apierr.New(apierr.CodeUnsupportedFormat, "unsupported upload package_format").WithRequestID(requestCtx.GetRequestId())
	}
	if s.uploadStore == nil {
		return nil, apierr.New(apierr.CodeWorkerUnavailable, "upload store is not configured").WithRequestID(requestCtx.GetRequestId())
	}
	manifests := make([]upload.FileManifest, 0, len(req.GetFiles()))
	files := make([]store.UploadFile, 0, len(req.GetFiles()))
	for _, file := range req.GetFiles() {
		manifests = append(manifests, upload.FileManifest{
			FileID: file.GetFileId(), Path: file.GetPath(), Format: file.GetFormat(),
			SizeBytes: file.GetSizeBytes(), SHA256: file.GetSha256(),
		})
		files = append(files, store.UploadFile{
			FileID: file.GetFileId(), Path: file.GetPath(), Format: file.GetFormat(),
			SizeBytes: file.GetSizeBytes(), SHA256: file.GetSha256(),
		})
	}
	if err := upload.ValidateManifest(manifests, req.GetMaxFileBytes(), req.GetMaxTotalBytes()); err != nil {
		return nil, apierr.New(apierr.CodeBadRequest, err.Error()).WithRequestID(requestCtx.GetRequestId())
	}
	metadata, err := json.Marshal(req.GetMetadata())
	if err != nil {
		return nil, apierr.New(apierr.CodeInternal, "encode upload metadata").WithRequestID(requestCtx.GetRequestId())
	}
	if req.GetMetadata() == nil {
		metadata = []byte("{}")
	}
	now := time.Now().UTC()
	ttl := s.uploadTTL
	if ttl <= 0 {
		ttl = defaultUploadTTL
	}
	session := store.UploadSession{
		TenantID: requestCtx.GetTenantId(), Actor: requestCtx.GetActorOrServiceIdentity(),
		ProjectID: requestCtx.GetProjectId(), OrgID: requestCtx.GetOrgId(),
		PolicyID: requestCtx.GetPolicyId(), PolicyVersion: requestCtx.GetPolicyVersion(), ConfigHash: requestCtx.GetConfigHash(),
		IdempotencyKey: req.GetIdempotencyKey(), PackageFormat: req.GetPackageFormat(),
		Metadata: metadata, MaxFileBytes: req.GetMaxFileBytes(), MaxTotalBytes: req.GetMaxTotalBytes(),
		ExpiresAt: now.Add(ttl),
	}
	job := jobs.Job{
		TenantID: requestCtx.GetTenantId(), Actor: requestCtx.GetActorOrServiceIdentity(),
		JobType: jobs.JobTypeUploadCommit, IdempotencyKey: req.GetIdempotencyKey(),
		RequestID: requestCtx.GetRequestId(), TraceID: requestCtx.GetTraceId(),
		PolicyID: requestCtx.GetPolicyId(), PolicyVersion: requestCtx.GetPolicyVersion(),
		ConfigHash: requestCtx.GetConfigHash(), ProjectID: requestCtx.GetProjectId(), OrgID: requestCtx.GetOrgId(),
	}
	stored, replayed, err := s.uploadStore.CreateSession(ctx, job, session, files)
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	if !jobs.IsTerminal(stored.Status) {
		job.ID = stored.JobID
		job.KnowledgeProfileID = requestCtx.GetKnowledgeProfileId()
		job.KnowledgeProfileVersion = requestCtx.GetKnowledgeProfileVersion()
		job.KnowledgeConfigHash = requestCtx.GetKnowledgeConfigHash()
		s.rememberJobIdentity(job)
	}
	return &workerv1.CreateUploadSessionResponse{
		Upload: uploadSessionToProto(stored, requestCtx), IdempotentReplay: replayed,
		SchemaVersion: serviceSchemaVersion,
	}, nil
}

// UploadFile verifies and persists one complete file artifact.
func (s *Service) UploadFile(ctx context.Context, req *workerv1.UploadFileRequest) (*workerv1.UploadFileResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "UploadFile request is required")
	}
	requestCtx, err := s.normalizeRequestContext(ctx, req.GetContext(), req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	if !uploadIdentifierPattern.MatchString(req.GetUploadId()) || !uploadIdentifierPattern.MatchString(req.GetFileId()) {
		return nil, apierr.New(apierr.CodeBadRequest, "invalid upload_id or file_id").WithRequestID(requestCtx.GetRequestId())
	}
	if s.uploadStore == nil || strings.TrimSpace(s.uploadRoot) == "" {
		return nil, apierr.New(apierr.CodeWorkerUnavailable, "upload store is not configured").WithRequestID(requestCtx.GetRequestId())
	}
	session, err := s.uploadStore.GetSession(ctx, req.GetUploadId())
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	if err := s.authorizeUpload(ctx, requestCtx, session); err != nil {
		return nil, err
	}
	if time.Now().After(session.ExpiresAt) {
		return nil, apierr.New(apierr.CodeConflict, "upload session has expired").WithRequestID(requestCtx.GetRequestId())
	}
	var declared *store.UploadFile
	for index := range session.Files {
		if session.Files[index].FileID == req.GetFileId() {
			declared = &session.Files[index]
			break
		}
	}
	if declared == nil {
		return nil, apierr.New(apierr.CodeNotFound, "upload file not found").WithRequestID(requestCtx.GetRequestId())
	}
	content := req.GetContent()
	if int64(len(content)) > session.MaxFileBytes {
		return nil, apierr.New(apierr.CodeBadRequest, "uploaded file exceeds max_file_bytes").WithRequestID(requestCtx.GetRequestId())
	}
	if int64(len(content)) != declared.SizeBytes {
		return nil, apierr.New(apierr.CodeBadRequest, "uploaded file size does not match manifest").WithRequestID(requestCtx.GetRequestId())
	}
	sum := sha256.Sum256(content)
	actualHash := hex.EncodeToString(sum[:])
	if actualHash != declared.SHA256 {
		return nil, apierr.New(apierr.CodeBadRequest, "uploaded file sha256 does not match manifest").WithRequestID(requestCtx.GetRequestId())
	}
	if declared.SHA256Verified {
		if declared.Status == "failed" && declared.IngestedAt == nil {
			// A verified artifact may be retried after a processing failure.
		} else {
			return &workerv1.UploadFileResponse{
				Receipt: uploadFileReceipt(session.ID, declared, actualHash),
				Upload:  uploadSessionToProto(session, requestCtx), SchemaVersion: serviceSchemaVersion,
			}, nil
		}
	}
	if session.Status != jobs.JobStateCreated && session.Status != jobs.JobStateUploading && session.Status != jobs.JobStateUploaded {
		return nil, apierr.New(apierr.CodeConflict, "upload session is not accepting files").WithRequestID(requestCtx.GetRequestId())
	}
	artifactURI, err := s.writeUploadArtifact(session, content, requestCtx.GetRequestId())
	if err != nil {
		return nil, err
	}
	updated, err := s.uploadStore.RecordFile(ctx, session.ID, declared.FileID, artifactURI, int64(len(content)), actualHash)
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	verified := *declared
	verified.Status = "verified"
	verified.ReceivedBytes = int64(len(content))
	verified.SHA256Verified = true
	verified.ArtifactURI = artifactURI
	return &workerv1.UploadFileResponse{
		Receipt: uploadFileReceipt(session.ID, &verified, actualHash),
		Upload:  uploadSessionToProto(updated, requestCtx), SchemaVersion: serviceSchemaVersion,
	}, nil
}

// CommitUpload verifies all files and queues the reserved upload_commit job.
func (s *Service) CommitUpload(ctx context.Context, req *workerv1.CommitUploadRequest) (*workerv1.CommitUploadResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "CommitUpload request is required")
	}
	requestCtx, err := s.normalizeRequestContext(ctx, req.GetContext(), req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	if !uploadIdentifierPattern.MatchString(req.GetUploadId()) || !uploadIdentifierPattern.MatchString(req.GetIdempotencyKey()) {
		return nil, apierr.New(apierr.CodeBadRequest, "invalid upload_id or idempotency_key").WithRequestID(requestCtx.GetRequestId())
	}
	if s.uploadStore == nil {
		return nil, apierr.New(apierr.CodeWorkerUnavailable, "upload store is not configured").WithRequestID(requestCtx.GetRequestId())
	}
	session, err := s.uploadStore.GetSession(ctx, req.GetUploadId())
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	if err := s.authorizeUpload(ctx, requestCtx, session); err != nil {
		return nil, err
	}
	if time.Now().After(session.ExpiresAt) {
		return nil, apierr.New(apierr.CodeConflict, "upload session has expired").WithRequestID(requestCtx.GetRequestId())
	}
	updated, err := s.uploadStore.Commit(ctx, session.ID, req.GetIdempotencyKey(), req.GetManifestSha256())
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	return &workerv1.CommitUploadResponse{
		UploadId: updated.ID, JobId: updated.JobID, Status: workerv1.JobState_JOB_STATE_COMMITTED,
		SchemaVersion: serviceSchemaVersion,
	}, nil
}

// GetUploadSession returns the authoritative upload read model.
func (s *Service) GetUploadSession(ctx context.Context, req *workerv1.GetUploadSessionRequest) (*workerv1.GetUploadSessionResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "GetUploadSession request is required")
	}
	requestCtx, err := s.normalizeRequestContext(ctx, req.GetContext(), req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	if !uploadIdentifierPattern.MatchString(req.GetUploadId()) {
		return nil, apierr.New(apierr.CodeBadRequest, "invalid upload_id").WithRequestID(requestCtx.GetRequestId())
	}
	if s.uploadStore == nil {
		return nil, apierr.New(apierr.CodeWorkerUnavailable, "upload store is not configured").WithRequestID(requestCtx.GetRequestId())
	}
	session, err := s.uploadStore.GetSession(ctx, req.GetUploadId())
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	if err := s.authorizeUpload(ctx, requestCtx, session); err != nil {
		return nil, err
	}
	return &workerv1.GetUploadSessionResponse{
		Upload: uploadSessionToProto(session, requestCtx), SchemaVersion: serviceSchemaVersion,
	}, nil
}

func (s *Service) authorizeUpload(ctx context.Context, requestCtx *commonv1.RequestContext, session store.UploadSession) error {
	if session.TenantID != requestCtx.GetTenantId() {
		return apierr.New(apierr.CodeNotFound, "upload not found").WithRequestID(requestCtx.GetRequestId())
	}
	if session.Actor == requestCtx.GetActorOrServiceIdentity() {
		return nil
	}
	if isAdminIdentity(transport.ServiceIdentityFromContext(ctx)) {
		return nil
	}
	return apierr.New(apierr.CodeNotFound, "upload not found").WithRequestID(requestCtx.GetRequestId())
}

func (s *Service) writeUploadArtifact(session store.UploadSession, content []byte, requestID string) (string, error) {
	if err := validateSnapshotComponent("tenant_id", session.TenantID); err != nil {
		return "", apierr.New(apierr.CodeBadRequest, err.Error()).WithRequestID(requestID)
	}
	if err := validateSnapshotComponent("upload_id", session.ID); err != nil {
		return "", apierr.New(apierr.CodeBadRequest, err.Error()).WithRequestID(requestID)
	}
	dir := filepath.Join(s.uploadRoot, session.TenantID, session.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", apierr.New(apierr.CodeFactStoreUnavailable, "create upload artifact directory").WithRequestID(requestID)
	}
	artifact, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return "", apierr.New(apierr.CodeFactStoreUnavailable, "create upload artifact").WithRequestID(requestID)
	}
	artifactPath := artifact.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(artifactPath)
		}
	}()
	if _, err := artifact.Write(content); err != nil {
		_ = artifact.Close()
		return "", apierr.New(apierr.CodeFactStoreUnavailable, "write upload artifact").WithRequestID(requestID)
	}
	if err := artifact.Sync(); err != nil {
		_ = artifact.Close()
		return "", apierr.New(apierr.CodeFactStoreUnavailable, "sync upload artifact").WithRequestID(requestID)
	}
	if err := artifact.Close(); err != nil {
		return "", apierr.New(apierr.CodeFactStoreUnavailable, "close upload artifact").WithRequestID(requestID)
	}
	// The unique file becomes visible only after upload_files metadata commits.
	// This avoids replace-on-rename differences between Windows and POSIX.
	keep = true
	relative, err := filepath.Rel(s.uploadRoot, artifactPath)
	if err != nil {
		return "", apierr.New(apierr.CodeFactStoreUnavailable, "resolve upload artifact path").WithRequestID(requestID)
	}
	return filepath.ToSlash(relative), nil
}

func (s *Service) uploadArtifactPath(artifactURI string) (string, error) {
	if strings.TrimSpace(artifactURI) == "" {
		return "", fmt.Errorf("worker: upload artifact URI is empty")
	}
	path := artifactURI
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.uploadRoot, filepath.FromSlash(path))
	}
	path = filepath.Clean(path)
	root, err := filepath.Abs(s.uploadRoot)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("worker: upload artifact escapes upload root")
	}
	rootResolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("worker: resolve upload root: %w", err)
	}
	pathResolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("worker: resolve upload artifact: %w", err)
	}
	relative, err = filepath.Rel(rootResolved, pathResolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("worker: upload artifact resolves outside upload root")
	}
	info, err := os.Stat(pathResolved)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("worker: upload artifact is not a regular file")
	}
	return pathResolved, nil
}

func uploadFileReceipt(uploadID string, file *store.UploadFile, hash string) *workerv1.UploadFileReceipt {
	return &workerv1.UploadFileReceipt{
		UploadId: uploadID, FileId: file.FileID, SizeBytes: file.SizeBytes, Sha256: hash,
		Status: workerv1.UploadFileState_UPLOAD_FILE_STATE_VERIFIED,
	}
}

func uploadSessionToProto(session store.UploadSession, requestCtx *commonv1.RequestContext) *workerv1.UploadSession {
	var context *commonv1.RequestContext
	if requestCtx != nil {
		context = proto.Clone(requestCtx).(*commonv1.RequestContext)
	} else {
		context = &commonv1.RequestContext{}
	}
	context.TenantId = session.TenantID
	context.ActorOrServiceIdentity = session.Actor
	context.ProjectId = session.ProjectID
	context.OrgId = session.OrgID
	context.PolicyId = session.PolicyID
	context.PolicyVersion = session.PolicyVersion
	context.ConfigHash = session.ConfigHash
	result := &workerv1.UploadSession{
		UploadId: session.ID, JobId: session.JobID, Context: context,
		Status: jobStateToProto(session.Status), PackageFormat: session.PackageFormat,
		ManifestSha256: session.ManifestSHA256, CreatedAt: timestamppb.New(session.CreatedAt),
		UpdatedAt: timestamppb.New(session.UpdatedAt), ExpiresAt: timestamppb.New(session.ExpiresAt),
		SchemaVersion: serviceSchemaVersion,
	}
	for _, file := range session.Files {
		result.Files = append(result.Files, &workerv1.UploadFile{
			FileId: file.FileID, Path: file.Path, Format: file.Format, SizeBytes: file.SizeBytes,
			Sha256: file.SHA256, Status: uploadFileStateToProto(file.Status),
			ReceivedBytes: file.ReceivedBytes, Sha256Verified: file.SHA256Verified,
		})
	}
	if len(session.Metadata) > 0 && string(session.Metadata) != "{}" {
		var metadata workerv1.UploadMetadata
		if err := json.Unmarshal(session.Metadata, &metadata); err == nil {
			result.Metadata = &metadata
		}
	}
	if session.FactSeq > 0 {
		result.FactSeq = &session.FactSeq
	}
	if session.IndexVersion != "" {
		result.IndexVersion = &session.IndexVersion
	}
	return result
}

func uploadFileStateToProto(value string) workerv1.UploadFileState {
	switch value {
	case "pending":
		return workerv1.UploadFileState_UPLOAD_FILE_STATE_PENDING
	case "uploaded":
		return workerv1.UploadFileState_UPLOAD_FILE_STATE_UPLOADED
	case "verified":
		return workerv1.UploadFileState_UPLOAD_FILE_STATE_VERIFIED
	case "failed":
		return workerv1.UploadFileState_UPLOAD_FILE_STATE_FAILED
	default:
		return workerv1.UploadFileState_UPLOAD_FILE_STATE_UNSPECIFIED
	}
}
