package qaqd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"github.com/Yorha9e/qaq-arch/internal/upload"
)

type uploadCreateRequest struct {
	SchemaVersion string                `json:"schema_version"`
	Context       *requestContextInput  `json:"context"`
	PackageFormat string                `json:"package_format"`
	Files         []upload.FileManifest `json:"files"`
	Metadata      *uploadMetadataInput  `json:"metadata"`
}

type uploadMetadataInput struct {
	Title      string `json:"title"`
	SourceURI  string `json:"source_uri"`
	SourceType string `json:"source_type"`
}

type uploadCommitRequest struct {
	SchemaVersion  string               `json:"schema_version"`
	Context        *requestContextInput `json:"context"`
	ManifestSHA256 string               `json:"manifest_sha256"`
}

type uploadFileView struct {
	FileID         string `json:"file_id"`
	Path           string `json:"path"`
	Format         string `json:"format"`
	SizeBytes      int64  `json:"size_bytes"`
	SHA256         string `json:"sha256"`
	Status         string `json:"status"`
	ReceivedBytes  int64  `json:"received_bytes"`
	SHA256Verified bool   `json:"sha256_verified"`
}

type uploadSessionView struct {
	SchemaVersion  string               `json:"schema_version"`
	UploadID       string               `json:"upload_id"`
	JobID          string               `json:"job_id"`
	Context        json.RawMessage      `json:"context"`
	Status         string               `json:"status"`
	PackageFormat  string               `json:"package_format"`
	ManifestSHA256 string               `json:"manifest_sha256"`
	Metadata       *uploadMetadataInput `json:"metadata,omitempty"`
	Files          []uploadFileView     `json:"files"`
	CreatedAt      string               `json:"created_at"`
	UpdatedAt      string               `json:"updated_at"`
	ExpiresAt      string               `json:"expires_at"`
	FactSeq        *int64               `json:"fact_seq,omitempty"`
	IndexVersion   *string              `json:"index_version,omitempty"`
}

type uploadFileReceiptView struct {
	UploadID  string `json:"upload_id"`
	FileID    string `json:"file_id"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	Status    string `json:"status"`
}

type uploadCommitResponseView struct {
	SchemaVersion string `json:"schema_version"`
	UploadID      string `json:"upload_id"`
	JobID         string `json:"job_id"`
	Status        string `json:"status"`
}

func (s *Server) handleCreateUpload(w http.ResponseWriter, r *http.Request) {
	var input uploadCreateRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if input.Context == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "context is required"))
		return
	}
	key, err := requiredIdempotencyKey(r)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if input.PackageFormat != "markdown_metadata_v1" {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeUnsupportedFormat, "unsupported upload package_format"))
		return
	}
	requestContext, snapshot, err := s.buildContext(r.Context(), input.Context, "", "")
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	claims, _ := transport.ClaimsFromContext(r.Context())
	writeScope := "global"
	if requestContext.ProjectId != "" {
		writeScope = "project:" + requestContext.ProjectId
	} else if requestContext.OrgId != "" {
		writeScope = "org:" + requestContext.OrgId
	}
	if !claims.CanWriteScope(writeScope, requestContext.ProjectId) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeForbidden, "upload scope access denied"))
		return
	}
	if err := upload.ValidateManifest(input.Files, snapshot.UploadMaxBytes, snapshot.UploadMaxTotalBytes); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, err.Error()))
		return
	}
	if input.Metadata != nil {
		if err := validateUploadMetadata(*input.Metadata); err != nil {
			apierr.WriteHTTP(w, requestID(r.Context()), err)
			return
		}
	}
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}
	files := make([]*workerv1.UploadFileManifest, 0, len(input.Files))
	for _, file := range input.Files {
		files = append(files, &workerv1.UploadFileManifest{
			FileId: file.FileID, Path: file.Path, Format: file.Format,
			SizeBytes: file.SizeBytes, Sha256: file.SHA256,
		})
	}
	response, err := s.worker.CreateUploadSession(r.Context(), &workerv1.CreateUploadSessionRequest{
		Context: requestContext, IdempotencyKey: key, PackageFormat: input.PackageFormat,
		Files: files, Metadata: uploadMetadataToProto(input.Metadata),
		MaxFileBytes: snapshot.UploadMaxBytes, MaxTotalBytes: snapshot.UploadMaxTotalBytes,
		SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapWorkerError(err))
		return
	}
	if response == nil || response.Upload == nil || response.Upload.UploadId == "" || response.Upload.JobId == "" {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty upload session"))
		return
	}
	if err := validateUploadIdentity(r.Context(), response.Upload, requestContext); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	setTraceUpload(r.Context(), response.Upload)
	view, err := makeUploadSessionView(response.Upload, requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	uploadID := r.PathValue("upload_id")
	fileID := r.PathValue("file_id")
	if !identifierPattern.MatchString(uploadID) || !identifierPattern.MatchString(fileID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid upload_id or file_id"))
		return
	}
	requestContext, _, err := s.buildContext(r.Context(), nil, "", "")
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}
	content, err := io.ReadAll(io.LimitReader(r.Body, upload.MaxFileBytes+1))
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "read upload file"))
		return
	}
	if int64(len(content)) > upload.MaxFileBytes {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "uploaded file exceeds transport limit"))
		return
	}
	response, err := s.worker.UploadFile(r.Context(), &workerv1.UploadFileRequest{
		Context: requestContext, UploadId: uploadID, FileId: fileID, Content: content,
		SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapWorkerError(err))
		return
	}
	if response == nil || response.Receipt == nil || response.Upload == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned an empty upload receipt"))
		return
	}
	if response.Receipt.UploadId != uploadID || response.Receipt.FileId != fileID || response.Receipt.Status != workerv1.UploadFileState_UPLOAD_FILE_STATE_VERIFIED {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned a mismatched upload receipt"))
		return
	}
	if err := validateUploadIdentity(r.Context(), response.Upload, requestContext); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	setTraceUpload(r.Context(), response.Upload)
	setTraceUploadFile(r.Context(), uploadID, fileID, len(content), response.Receipt)
	writeJSON(w, http.StatusOK, uploadFileReceiptView{
		UploadID: response.Receipt.UploadId, FileID: response.Receipt.FileId,
		SizeBytes: response.Receipt.SizeBytes, SHA256: response.Receipt.Sha256,
		Status: enumName(response.Receipt.Status, "UPLOAD_FILE_STATE_"),
	})
}

func (s *Server) handleCommitUpload(w http.ResponseWriter, r *http.Request) {
	uploadID := r.PathValue("upload_id")
	if !identifierPattern.MatchString(uploadID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid upload_id"))
		return
	}
	var input uploadCommitRequest
	if err := decodeJSON(r, &input); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if err := validateSchemaVersion(input.SchemaVersion); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if input.Context == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "context is required"))
		return
	}
	key, err := requiredIdempotencyKey(r)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if !sha256Pattern.MatchString(input.ManifestSHA256) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid manifest_sha256"))
		return
	}
	requestContext, _, err := s.buildContext(r.Context(), input.Context, "", "")
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}
	response, err := s.worker.CommitUpload(r.Context(), &workerv1.CommitUploadRequest{
		Context: requestContext, UploadId: uploadID, IdempotencyKey: key,
		ManifestSha256: input.ManifestSHA256, SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapWorkerError(err))
		return
	}
	if response == nil || response.UploadId != uploadID || response.JobId == "" || response.Status != workerv1.JobState_JOB_STATE_COMMITTED {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned a mismatched upload commit response"))
		return
	}
	setTraceUploadCommit(r.Context(), response.UploadId, response.JobId, response.Status)
	writeJSON(w, http.StatusAccepted, uploadCommitResponseView{
		SchemaVersion: SchemaVersion, UploadID: response.UploadId, JobID: response.JobId,
		Status: enumName(response.Status, "JOB_STATE_"),
	})
}

func (s *Server) handleGetUploadSession(w http.ResponseWriter, r *http.Request) {
	uploadID := r.PathValue("upload_id")
	if !identifierPattern.MatchString(uploadID) {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeBadRequest, "invalid upload_id"))
		return
	}
	requestContext, _, err := s.buildContext(r.Context(), nil, "", "")
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	if s.worker == nil {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker client is not configured"))
		return
	}
	response, err := s.worker.GetUploadSession(r.Context(), &workerv1.GetUploadSessionRequest{
		Context: requestContext, UploadId: uploadID, SchemaVersion: SchemaVersion,
	})
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), mapWorkerError(err))
		return
	}
	if response == nil || response.Upload == nil || response.Upload.UploadId != uploadID {
		apierr.WriteHTTP(w, requestID(r.Context()), apierr.New(apierr.CodeWorkerUnavailable, "worker returned a mismatched upload session"))
		return
	}
	if err := validateUploadIdentity(r.Context(), response.Upload, requestContext); err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	setTraceUpload(r.Context(), response.Upload)
	view, err := makeUploadSessionView(response.Upload, requestContext)
	if err != nil {
		apierr.WriteHTTP(w, requestID(r.Context()), err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func requiredIdempotencyKey(r *http.Request) (string, error) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if !identifierPattern.MatchString(key) {
		return "", apierr.New(apierr.CodeBadRequest, "Idempotency-Key header is required and must be a valid identifier")
	}
	return key, nil
}

func validateUploadMetadata(metadata uploadMetadataInput) error {
	if metadata.Title == "" && metadata.SourceURI == "" && metadata.SourceType == "" {
		return nil
	}
	if metadata.SourceType != "" && metadata.SourceType != "formal" && metadata.SourceType != "project_doc" && metadata.SourceType != "meeting" && metadata.SourceType != "chat" {
		return apierr.New(apierr.CodeBadRequest, "invalid upload metadata source_type")
	}
	if metadata.SourceURI != "" {
		parsed, err := url.Parse(metadata.SourceURI)
		if err != nil || parsed.Scheme == "" {
			return apierr.New(apierr.CodeBadRequest, "invalid upload metadata source_uri")
		}
	}
	return nil
}

func uploadMetadataToProto(metadata *uploadMetadataInput) *workerv1.UploadMetadata {
	if metadata == nil {
		return nil
	}
	return &workerv1.UploadMetadata{Title: metadata.Title, SourceUri: metadata.SourceURI, SourceType: metadata.SourceType}
}

func validateUploadIdentity(ctx context.Context, session *workerv1.UploadSession, fallback *commonv1.RequestContext) error {
	if session == nil {
		return apierr.New(apierr.CodeWorkerUnavailable, "worker returned no upload session")
	}
	claims, _ := transport.ClaimsFromContext(ctx)
	if session.Context != nil {
		if session.Context.TenantId != claims.TenantID {
			return apierr.New(apierr.CodeForbidden, "upload tenant mismatch")
		}
		if session.Context.ActorOrServiceIdentity != claims.Subject && !claims.AllAccess && !claims.HasScope("admin:read") {
			return apierr.New(apierr.CodeForbidden, "upload belongs to another actor")
		}
		if fallback != nil && session.Context.ProjectId != "" && fallback.ProjectId != "" && session.Context.ProjectId != fallback.ProjectId {
			return apierr.New(apierr.CodeForbidden, "upload project mismatch")
		}
	}
	return nil
}

func makeUploadSessionView(session *workerv1.UploadSession, fallback *commonv1.RequestContext) (*uploadSessionView, error) {
	if session == nil {
		return nil, apierr.New(apierr.CodeWorkerUnavailable, "worker returned no upload session")
	}
	context := session.Context
	if context == nil {
		context = fallback
	}
	contextJSON, err := marshalProto(context)
	if err != nil {
		return nil, err
	}
	view := &uploadSessionView{
		SchemaVersion: SchemaVersion, UploadID: session.UploadId, JobID: session.JobId,
		Context: contextJSON, Status: enumName(session.Status, "JOB_STATE_"),
		PackageFormat: session.PackageFormat, ManifestSHA256: session.ManifestSha256,
		Files:     make([]uploadFileView, 0, len(session.Files)),
		CreatedAt: timestampString(session.CreatedAt), UpdatedAt: timestampString(session.UpdatedAt),
		ExpiresAt: timestampString(session.ExpiresAt), FactSeq: session.FactSeq, IndexVersion: session.IndexVersion,
	}
	for _, file := range session.Files {
		view.Files = append(view.Files, uploadFileView{
			FileID: file.FileId, Path: file.Path, Format: file.Format, SizeBytes: file.SizeBytes,
			SHA256: file.Sha256, Status: enumName(file.Status, "UPLOAD_FILE_STATE_"),
			ReceivedBytes: file.ReceivedBytes, SHA256Verified: file.Sha256Verified,
		})
	}
	if session.Metadata != nil {
		view.Metadata = &uploadMetadataInput{
			Title: session.Metadata.Title, SourceURI: session.Metadata.SourceUri, SourceType: session.Metadata.SourceType,
		}
	}
	return view, nil
}
