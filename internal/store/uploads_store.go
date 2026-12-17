package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/upload"
)

const defaultUploadSessionTTL = 24 * time.Hour

// UploadFile is the persisted and externally visible state of one upload file.
type UploadFile struct {
	UploadID       string
	FileID         string
	Path           string
	Format         string
	SizeBytes      int64
	SHA256         string
	Status         string
	ReceivedBytes  int64
	SHA256Verified bool
	ArtifactURI    string
	IngestedAt     *time.Time
	ErrorCode      string
	ErrorMessage   string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// UploadSession is the persisted two-stage upload session.
type UploadSession struct {
	ID             string
	TenantID       string
	Actor          string
	JobID          string
	ProjectID      string
	OrgID          string
	PolicyID       string
	PolicyVersion  string
	ConfigHash     string
	IdempotencyKey string
	CommitKey      string
	PackageFormat  string
	ManifestSHA256 string
	Metadata       []byte
	Status         jobs.JobState
	MaxFileBytes   int64
	MaxTotalBytes  int64
	FactSeq        int64
	IndexVersion   string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	ExpiresAt      time.Time
	Files          []UploadFile
}

// UploadStore persists upload sessions and files. The worker is the only
// process that constructs this store with a read-write DB.
type UploadStore struct {
	db *DB
}

// NewUploadStore creates an upload store.
func NewUploadStore(db *DB) *UploadStore { return &UploadStore{db: db} }

type uploadSessionRow struct {
	ID             string `db:"id"`
	TenantID       string `db:"tenant_id"`
	Actor          string `db:"actor"`
	JobID          string `db:"job_id"`
	ProjectID      string `db:"project_id"`
	OrgID          string `db:"org_id"`
	PolicyID       string `db:"policy_id"`
	PolicyVersion  string `db:"policy_version"`
	ConfigHash     string `db:"config_hash"`
	IdempotencyKey string `db:"idempotency_key"`
	CommitKey      string `db:"commit_key"`
	PackageFormat  string `db:"package_format"`
	ManifestSHA256 string `db:"manifest_sha256"`
	Metadata       []byte `db:"metadata"`
	Status         string `db:"status"`
	MaxFileBytes   int64  `db:"max_file_bytes"`
	MaxTotalBytes  int64  `db:"max_total_bytes"`
	FactSeq        int64  `db:"fact_seq"`
	IndexVersion   string `db:"index_version"`
	CreatedAt      int64  `db:"created_at"`
	UpdatedAt      int64  `db:"updated_at"`
	ExpiresAt      int64  `db:"expires_at"`
}

type uploadFileRow struct {
	UploadID       string        `db:"upload_id"`
	FileID         string        `db:"file_id"`
	Path           string        `db:"path"`
	Format         string        `db:"format"`
	SizeBytes      int64         `db:"size_bytes"`
	SHA256         string        `db:"sha256"`
	Status         string        `db:"status"`
	ReceivedBytes  int64         `db:"received_bytes"`
	SHA256Verified int           `db:"sha256_verified"`
	ArtifactURI    string        `db:"artifact_uri"`
	IngestedAt     sql.NullInt64 `db:"ingested_at"`
	ErrorCode      string        `db:"error_code"`
	ErrorMessage   string        `db:"error_message"`
	CreatedAt      int64         `db:"created_at"`
	UpdatedAt      int64         `db:"updated_at"`
}

const uploadSessionColumns = `id, tenant_id, actor, job_id, project_id, org_id,
	policy_id, policy_version, config_hash, idempotency_key, commit_key, package_format, manifest_sha256, metadata, status,
	max_file_bytes, max_total_bytes, fact_seq, index_version, created_at, updated_at, expires_at`

const uploadFileColumns = `upload_id, file_id, path, format, size_bytes, sha256, status,
	received_bytes, sha256_verified, artifact_uri, ingested_at, error_code, error_message,
	created_at, updated_at`

func (r uploadSessionRow) toSession() UploadSession {
	return UploadSession{
		ID: r.ID, TenantID: r.TenantID, Actor: r.Actor, JobID: r.JobID,
		ProjectID: r.ProjectID, OrgID: r.OrgID, PolicyID: r.PolicyID,
		PolicyVersion: r.PolicyVersion, ConfigHash: r.ConfigHash, IdempotencyKey: r.IdempotencyKey,
		CommitKey: r.CommitKey, PackageFormat: r.PackageFormat, ManifestSHA256: r.ManifestSHA256,
		Metadata: append([]byte(nil), r.Metadata...), Status: jobs.JobState(r.Status),
		MaxFileBytes: r.MaxFileBytes, MaxTotalBytes: r.MaxTotalBytes,
		FactSeq: r.FactSeq, IndexVersion: r.IndexVersion,
		CreatedAt: time.Unix(0, r.CreatedAt).UTC(), UpdatedAt: time.Unix(0, r.UpdatedAt).UTC(),
		ExpiresAt: time.Unix(0, r.ExpiresAt).UTC(),
	}
}

func (r uploadFileRow) toFile() UploadFile {
	file := UploadFile{
		UploadID: r.UploadID, FileID: r.FileID, Path: r.Path, Format: r.Format,
		SizeBytes: r.SizeBytes, SHA256: r.SHA256, Status: r.Status,
		ReceivedBytes: r.ReceivedBytes, SHA256Verified: r.SHA256Verified != 0,
		ArtifactURI: r.ArtifactURI, ErrorCode: r.ErrorCode, ErrorMessage: r.ErrorMessage,
		CreatedAt: time.Unix(0, r.CreatedAt).UTC(), UpdatedAt: time.Unix(0, r.UpdatedAt).UTC(),
	}
	if r.IngestedAt.Valid {
		value := time.Unix(0, r.IngestedAt.Int64).UTC()
		file.IngestedAt = &value
	}
	return file
}

type uploadGetter interface {
	GetContext(context.Context, interface{}, string, ...interface{}) error
}

type uploadSelector interface {
	SelectContext(context.Context, interface{}, string, ...interface{}) error
}

func getUploadSessionRow(ctx context.Context, q uploadGetter, query string, args ...any) (uploadSessionRow, error) {
	var row uploadSessionRow
	if err := q.GetContext(ctx, &row, query, args...); err != nil {
		return uploadSessionRow{}, err
	}
	return row, nil
}

func loadUploadFilesTx(ctx context.Context, tx uploadSelector, uploadID string) ([]UploadFile, error) {
	var rows []uploadFileRow
	if err := tx.SelectContext(ctx, &rows, `SELECT `+uploadFileColumns+` FROM upload_files WHERE upload_id=? ORDER BY file_id`, uploadID); err != nil {
		return nil, fmt.Errorf("store: list upload files: %w", err)
	}
	files := make([]UploadFile, 0, len(rows))
	for _, row := range rows {
		files = append(files, row.toFile())
	}
	return files, nil
}

func loadUploadSessionTx(ctx context.Context, tx uploadGetter, id string) (UploadSession, error) {
	row, err := getUploadSessionRow(ctx, tx, `SELECT `+uploadSessionColumns+` FROM upload_sessions WHERE id=?`, id)
	if err != nil {
		return UploadSession{}, err
	}
	return row.toSession(), nil
}

func loadUploadSessionByJobIDTx(ctx context.Context, tx uploadGetter, jobID string) (UploadSession, error) {
	row, err := getUploadSessionRow(ctx, tx, `SELECT `+uploadSessionColumns+` FROM upload_sessions WHERE job_id=?`, jobID)
	if err != nil {
		return UploadSession{}, err
	}
	return row.toSession(), nil
}

// GetSession returns a consistent session and file snapshot.
func (s *UploadStore) GetSession(ctx context.Context, id string) (UploadSession, error) {
	if s == nil || s.db == nil {
		return UploadSession{}, errors.New("store: upload store is not configured")
	}
	tx, err := s.db.ReadTx(ctx)
	if err != nil {
		return UploadSession{}, err
	}
	defer func() { _ = tx.Rollback() }()
	session, err := loadUploadSessionTx(ctx, tx, id)
	if err != nil {
		return UploadSession{}, err
	}
	files, err := loadUploadFilesTx(ctx, tx, id)
	if err != nil {
		return UploadSession{}, err
	}
	session.Files = files
	return session, nil
}

// GetSessionByJobID returns the session reserved for an upload_commit job.
func (s *UploadStore) GetSessionByJobID(ctx context.Context, jobID string) (UploadSession, error) {
	if s == nil || s.db == nil {
		return UploadSession{}, errors.New("store: upload store is not configured")
	}
	tx, err := s.db.ReadTx(ctx)
	if err != nil {
		return UploadSession{}, err
	}
	defer func() { _ = tx.Rollback() }()
	session, err := loadUploadSessionByJobIDTx(ctx, tx, jobID)
	if err != nil {
		return UploadSession{}, err
	}
	files, err := loadUploadFilesTx(ctx, tx, session.ID)
	if err != nil {
		return UploadSession{}, err
	}
	session.Files = files
	return session, nil
}

type uploadCreateIdentity struct {
	PackageFormat string                `json:"package_format"`
	Files         []upload.FileManifest `json:"files"`
	Metadata      []byte                `json:"metadata"`
}

// CreateSession atomically creates the upload session, file manifest, reserved
// upload_commit job, event, and outbox row.
func (s *UploadStore) CreateSession(ctx context.Context, job jobs.Job, session UploadSession, files []UploadFile) (UploadSession, bool, error) {
	if s == nil || s.db == nil {
		return UploadSession{}, false, errors.New("store: upload store is not configured")
	}
	if job.JobType != jobs.JobTypeUploadCommit {
		return UploadSession{}, false, apierr.New(apierr.CodeBadRequest, "upload session job_type must be upload_commit")
	}
	if session.TenantID != job.TenantID || session.Actor != job.Actor || session.IdempotencyKey != job.IdempotencyKey ||
		session.ProjectID != job.ProjectID || session.OrgID != job.OrgID {
		return UploadSession{}, false, apierr.New(apierr.CodeBadRequest, "upload session context does not match job context")
	}
	if !upload.SafePathComponent(session.TenantID) {
		return UploadSession{}, false, apierr.New(apierr.CodeBadRequest, "upload tenant_id is not a safe path component")
	}
	if session.ID != "" && !upload.SafePathComponent(session.ID) {
		return UploadSession{}, false, apierr.New(apierr.CodeBadRequest, "upload id is not a safe path component")
	}
	manifests := make([]upload.FileManifest, 0, len(files))
	for _, file := range files {
		manifests = append(manifests, upload.FileManifest{
			FileID: file.FileID, Path: file.Path, Format: file.Format,
			SizeBytes: file.SizeBytes, SHA256: file.SHA256,
		})
	}
	if err := upload.ValidateManifest(manifests, session.MaxFileBytes, session.MaxTotalBytes); err != nil {
		return UploadSession{}, false, apierr.New(apierr.CodeBadRequest, err.Error())
	}
	if session.PackageFormat != "markdown_metadata_v1" {
		return UploadSession{}, false, apierr.New(apierr.CodeUnsupportedFormat, "unsupported upload package_format")
	}
	manifestHash := upload.ManifestSHA256(manifests)
	if session.ManifestSHA256 != "" && session.ManifestSHA256 != manifestHash {
		return UploadSession{}, false, apierr.New(apierr.CodeBadRequest, "manifest_sha256 does not match file manifest")
	}
	session.ManifestSHA256 = manifestHash
	if len(session.Metadata) == 0 {
		session.Metadata = []byte("{}")
	}

	now := time.Now().UTC()
	if session.ID == "" {
		id, err := randomID("upload_")
		if err != nil {
			return UploadSession{}, false, err
		}
		session.ID = id
	}
	if session.ExpiresAt.IsZero() {
		session.ExpiresAt = now.Add(defaultUploadSessionTTL)
	}
	if !session.ExpiresAt.After(now) {
		return UploadSession{}, false, apierr.New(apierr.CodeBadRequest, "upload expires_at must be in the future")
	}
	if session.CreatedAt.IsZero() {
		session.CreatedAt = now
	}
	if session.UpdatedAt.IsZero() {
		session.UpdatedAt = now
	}
	createPayload, err := json.Marshal(uploadCreateIdentity{
		PackageFormat: session.PackageFormat, Files: manifests, Metadata: session.Metadata,
	})
	if err != nil {
		return UploadSession{}, false, err
	}
	hashJob := job
	hashJob.Payload = createPayload
	job.RequestHash = hashJobRequest(hashJob)
	finalPayload, err := json.Marshal(map[string]any{
		"schema_version": "upload_commit-v1",
		"upload_commit": map[string]any{
			"upload_id": session.ID, "manifest_sha256": session.ManifestSHA256,
		},
	})
	if err != nil {
		return UploadSession{}, false, err
	}
	job.Payload = finalPayload
	job.Status = jobs.JobStateCreated
	job.Stage = string(jobs.JobStateCreated)
	if err := prepareNewJob(&job, now); err != nil {
		return UploadSession{}, false, err
	}
	session.JobID = job.ID
	session.Status = jobs.JobStateCreated
	session.Files = append([]UploadFile(nil), files...)
	for index := range session.Files {
		session.Files[index].UploadID = session.ID
		session.Files[index].Status = "pending"
		session.Files[index].ReceivedBytes = 0
		session.Files[index].SHA256Verified = false
		session.Files[index].ArtifactURI = ""
		session.Files[index].IngestedAt = nil
		session.Files[index].ErrorCode = ""
		session.Files[index].ErrorMessage = ""
		session.Files[index].CreatedAt = now
		session.Files[index].UpdatedAt = now
	}

	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return UploadSession{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	existing, err := getJobRow(ctx, tx, `SELECT `+jobColumns+` FROM jobs
		WHERE tenant_id=? AND actor=? AND job_type=? AND idempotency_key=?`,
		job.TenantID, job.Actor, job.JobType, job.IdempotencyKey)
	if err == nil {
		if existing.RequestHash != job.RequestHash {
			return UploadSession{}, false, apierr.New(apierr.CodeIdempotencyConflict, "idempotency key was already used for a different upload request")
		}
		stored, err := loadUploadSessionByJobIDTx(ctx, tx, existing.ID)
		if err != nil {
			return UploadSession{}, false, fmt.Errorf("store: load replayed upload session: %w", err)
		}
		stored.Files, err = loadUploadFilesTx(ctx, tx, stored.ID)
		if err != nil {
			return UploadSession{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return UploadSession{}, false, err
		}
		return stored, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return UploadSession{}, false, fmt.Errorf("store: lookup upload idempotency: %w", err)
	}
	if err := insertJobTx(ctx, tx, job); err != nil {
		return UploadSession{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO upload_sessions(
		id, tenant_id, actor, job_id, project_id, org_id, policy_id, policy_version, config_hash,
		idempotency_key, commit_key, package_format, manifest_sha256, metadata, status,
		max_file_bytes, max_total_bytes, fact_seq, index_version, created_at, updated_at, expires_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		session.ID, session.TenantID, session.Actor, session.JobID, session.ProjectID, session.OrgID,
		session.PolicyID, session.PolicyVersion, session.ConfigHash, session.IdempotencyKey, session.CommitKey,
		session.PackageFormat, session.ManifestSHA256, session.Metadata, session.Status,
		session.MaxFileBytes, session.MaxTotalBytes, session.FactSeq, session.IndexVersion,
		session.CreatedAt.UnixNano(), session.UpdatedAt.UnixNano(), session.ExpiresAt.UnixNano()); err != nil {
		return UploadSession{}, false, fmt.Errorf("store: insert upload session: %w", err)
	}
	for _, file := range session.Files {
		if _, err := tx.ExecContext(ctx, `INSERT INTO upload_files(
			upload_id, tenant_id, file_id, path, format, size_bytes, sha256, status, received_bytes,
			sha256_verified, artifact_uri, ingested_at, error_code, error_message, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			file.UploadID, session.TenantID, file.FileID, file.Path, file.Format, file.SizeBytes, file.SHA256,
			file.Status, file.ReceivedBytes, boolInt(file.SHA256Verified), file.ArtifactURI,
			nullableTime(file.IngestedAt), file.ErrorCode, file.ErrorMessage,
			file.CreatedAt.UnixNano(), file.UpdatedAt.UnixNano()); err != nil {
			return UploadSession{}, false, fmt.Errorf("store: insert upload file %s: %w", file.FileID, err)
		}
	}
	eventPayload, err := json.Marshal(map[string]any{
		"event": "upload.created", "upload_id": session.ID, "job_id": session.JobID,
		"manifest_sha256": session.ManifestSHA256, "file_count": len(session.Files),
	})
	if err != nil {
		return UploadSession{}, false, err
	}
	if _, err := AppendEventTx(ctx, tx, session.TenantID, session.Actor, eventPayload); err != nil {
		return UploadSession{}, false, err
	}
	if _, err := AppendOutboxTx(ctx, tx, session.TenantID, session.JobID, "upload.created", eventPayload); err != nil {
		return UploadSession{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return UploadSession{}, false, err
	}
	return session, false, nil
}

// RecordFile atomically marks a verified artifact and advances the reserved job
// from created to uploading to uploaded.
func (s *UploadStore) RecordFile(ctx context.Context, uploadID, fileID, artifactURI string, sizeBytes int64, sha256 string) (UploadSession, error) {
	if s == nil || s.db == nil {
		return UploadSession{}, errors.New("store: upload store is not configured")
	}
	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return UploadSession{}, err
	}
	defer func() { _ = tx.Rollback() }()
	session, err := loadUploadSessionTx(ctx, tx, uploadID)
	if err != nil {
		return UploadSession{}, err
	}
	current, err := getJobRow(ctx, tx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, session.JobID)
	if err != nil {
		return UploadSession{}, err
	}
	var file uploadFileRow
	if err := tx.GetContext(ctx, &file, `SELECT `+uploadFileColumns+` FROM upload_files WHERE upload_id=? AND file_id=?`, uploadID, fileID); err != nil {
		return UploadSession{}, err
	}
	if file.SHA256Verified != 0 {
		if file.SizeBytes != sizeBytes || file.SHA256 != sha256 {
			return UploadSession{}, apierr.New(apierr.CodeIdempotencyConflict, "file was already uploaded with different content")
		}
		session.Files, err = loadUploadFilesTx(ctx, tx, uploadID)
		if err != nil {
			return UploadSession{}, err
		}
		return session, tx.Commit()
	}
	if session.Status != jobs.JobStateCreated && session.Status != jobs.JobStateUploading && session.Status != jobs.JobStateUploaded {
		return UploadSession{}, apierr.New(apierr.CodeConflict, "upload session is not accepting files")
	}
	if file.SizeBytes != sizeBytes || file.SHA256 != sha256 {
		return UploadSession{}, apierr.New(apierr.CodeBadRequest, "uploaded file does not match declared size or sha256")
	}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `UPDATE upload_files SET status=?, received_bytes=?, sha256_verified=1,
		artifact_uri=?, error_code='', error_message='', updated_at=? WHERE upload_id=? AND file_id=?`,
		"verified", sizeBytes, artifactURI, now.UnixNano(), uploadID, fileID); err != nil {
		return UploadSession{}, fmt.Errorf("store: verify upload file: %w", err)
	}
	var pending int
	if err := tx.GetContext(ctx, &pending, `SELECT COUNT(*) FROM upload_files WHERE upload_id=? AND sha256_verified=0`, uploadID); err != nil {
		return UploadSession{}, err
	}
	if jobs.JobState(current.Status) == jobs.JobStateCreated {
		if err := updateJobStateTx(ctx, tx, current, jobs.JobStateUploading, string(jobs.JobStateUploading), current.Attempts, nil, current.ResultRef, current.FactSeq, current.StateVersion+1, current.IndexVersion); err != nil {
			return UploadSession{}, err
		}
		current.Status = string(jobs.JobStateUploading)
		current.StateVersion++
	}
	if pending == 0 && jobs.JobState(current.Status) == jobs.JobStateUploading {
		if err := updateJobStateTx(ctx, tx, current, jobs.JobStateUploaded, string(jobs.JobStateUploaded), current.Attempts, nil, current.ResultRef, current.FactSeq, current.StateVersion+1, current.IndexVersion); err != nil {
			return UploadSession{}, err
		}
	}
	eventPayload, err := json.Marshal(map[string]any{
		"event": "upload.file_verified", "upload_id": uploadID, "file_id": fileID,
		"size_bytes": sizeBytes, "sha256": sha256,
	})
	if err != nil {
		return UploadSession{}, err
	}
	if _, err := AppendEventTx(ctx, tx, session.TenantID, session.Actor, eventPayload); err != nil {
		return UploadSession{}, err
	}
	if _, err := AppendOutboxTx(ctx, tx, session.TenantID, session.JobID, "upload.file_verified", eventPayload); err != nil {
		return UploadSession{}, err
	}
	if err := tx.Commit(); err != nil {
		return UploadSession{}, err
	}
	return s.GetSession(ctx, uploadID)
}

// Commit verifies the complete manifest and advances the reserved job to
// committed. Replays with the same commit key and manifest are idempotent.
func (s *UploadStore) Commit(ctx context.Context, uploadID, commitKey, manifestSHA256 string) (UploadSession, error) {
	if s == nil || s.db == nil {
		return UploadSession{}, errors.New("store: upload store is not configured")
	}
	if strings.TrimSpace(commitKey) == "" {
		return UploadSession{}, apierr.New(apierr.CodeBadRequest, "commit idempotency key is required")
	}
	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return UploadSession{}, err
	}
	defer func() { _ = tx.Rollback() }()
	session, err := loadUploadSessionTx(ctx, tx, uploadID)
	if err != nil {
		return UploadSession{}, err
	}
	if session.Status != jobs.JobStateUploaded {
		if session.Status != jobs.JobStateCancelled && session.Status != jobs.JobStateFailed && session.CommitKey == commitKey && session.ManifestSHA256 == manifestSHA256 {
			session.Files, err = loadUploadFilesTx(ctx, tx, uploadID)
			if err != nil {
				return UploadSession{}, err
			}
			return session, tx.Commit()
		}
		return UploadSession{}, apierr.New(apierr.CodeConflict, "upload session is not ready to commit or commit key conflicts")
	}
	if session.ManifestSHA256 != manifestSHA256 {
		return UploadSession{}, apierr.New(apierr.CodeBadRequest, "manifest_sha256 does not match uploaded manifest")
	}
	files, err := loadUploadFilesTx(ctx, tx, uploadID)
	if err != nil {
		return UploadSession{}, err
	}
	for _, file := range files {
		if !file.SHA256Verified {
			return UploadSession{}, apierr.New(apierr.CodeConflict, "cannot commit upload with unverified files")
		}
	}
	current, err := getJobRow(ctx, tx, `SELECT `+jobColumns+` FROM jobs WHERE id=?`, session.JobID)
	if err != nil {
		return UploadSession{}, err
	}
	if err := updateJobStateTx(ctx, tx, current, jobs.JobStateCommitted, string(jobs.JobStateCommitted), current.Attempts, nil, current.ResultRef, current.FactSeq, current.StateVersion+1, current.IndexVersion); err != nil {
		return UploadSession{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE upload_sessions SET commit_key=?, updated_at=? WHERE id=?`, commitKey, time.Now().UTC().UnixNano(), uploadID); err != nil {
		return UploadSession{}, fmt.Errorf("store: record upload commit key: %w", err)
	}
	eventPayload, err := json.Marshal(map[string]any{
		"event": "upload.committed", "upload_id": uploadID, "job_id": session.JobID,
		"manifest_sha256": manifestSHA256,
	})
	if err != nil {
		return UploadSession{}, err
	}
	if _, err := AppendEventTx(ctx, tx, session.TenantID, session.Actor, eventPayload); err != nil {
		return UploadSession{}, err
	}
	if _, err := AppendOutboxTx(ctx, tx, session.TenantID, session.JobID, "upload.committed", eventPayload); err != nil {
		return UploadSession{}, err
	}
	if err := tx.Commit(); err != nil {
		return UploadSession{}, err
	}
	return s.GetSession(ctx, uploadID)
}

// MarkFileIngested records resumable per-file progress after the ingest fact
// transaction has committed.
func (s *UploadStore) MarkFileIngested(ctx context.Context, uploadID, fileID string, factSeq int64) error {
	if s == nil || s.db == nil {
		return errors.New("store: upload store is not configured")
	}
	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().UnixNano()
	result, err := tx.ExecContext(ctx, `UPDATE upload_files SET status='verified', ingested_at=?, error_code='', error_message='', updated_at=? WHERE upload_id=? AND file_id=?`, now, now, uploadID, fileID)
	if err != nil {
		return fmt.Errorf("store: mark upload file ingested: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return apierr.New(apierr.CodeNotFound, "upload file not found")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE upload_sessions SET fact_seq=CASE WHEN fact_seq<? THEN ? ELSE fact_seq END, updated_at=? WHERE id=?`, factSeq, factSeq, now, uploadID); err != nil {
		return fmt.Errorf("store: advance upload fact_seq: %w", err)
	}
	return tx.Commit()
}

// MarkFileFailed records a per-file processing error without deleting facts.
func (s *UploadStore) MarkFileFailed(ctx context.Context, uploadID, fileID, code, message string) error {
	if s == nil || s.db == nil {
		return errors.New("store: upload store is not configured")
	}
	_, err := s.db.RW().ExecContext(ctx, `UPDATE upload_files SET status=?, error_code=?, error_message=?, updated_at=? WHERE upload_id=? AND file_id=?`,
		"failed", code, message, time.Now().UTC().UnixNano(), uploadID, fileID)
	if err != nil {
		return fmt.Errorf("store: mark upload file failed: %w", err)
	}
	return nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
