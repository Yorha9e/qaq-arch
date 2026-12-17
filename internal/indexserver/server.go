// Package indexserver implements the qaq.index.v1 gRPC service.
package indexserver

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/index"
	"github.com/Yorha9e/qaq-arch/internal/observability"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Config configures the index service.
type Config struct {
	SnapshotRoot string
	Telemetry    *observability.Telemetry
}

// Backend is the storage and recall boundary used by the service.
type Backend = index.Backend

type tenantActiveBackend interface {
	ActiveForTenant(string) *index.Snapshot
}

func activeForTenant(backend Backend, tenantID string) *index.Snapshot {
	if scoped, ok := backend.(tenantActiveBackend); ok {
		return scoped.ActiveForTenant(tenantID)
	}
	active := backend.Active()
	if active != nil && active.Manifest.TenantID == tenantID {
		return active
	}
	return nil
}

type snapshotKey struct {
	tenantID     string
	indexVersion string
}

type snapshotRecord struct {
	manifest    index.SnapshotManifest
	activatedAt time.Time
}

// Service implements indexv1.IndexServiceServer.
type Service struct {
	indexv1.UnimplementedIndexServiceServer

	backend      Backend
	snapshotRoot string
	telemetry    *observability.Telemetry

	activateMu sync.Mutex
	loadedMu   sync.RWMutex
	loaded     map[snapshotKey]snapshotRecord
}

var _ indexv1.IndexServiceServer = (*Service)(nil)

// New constructs an index service with an injectable backend.
func New(config Config, backend Backend) (*Service, error) {
	if backend == nil {
		return nil, fmt.Errorf("indexserver: backend is required")
	}
	if strings.TrimSpace(config.SnapshotRoot) == "" {
		return nil, fmt.Errorf("indexserver: snapshot.root is required")
	}
	root, err := filepath.Abs(config.SnapshotRoot)
	if err != nil {
		return nil, fmt.Errorf("indexserver: resolve snapshot.root: %w", err)
	}
	return &Service{
		backend:      backend,
		snapshotRoot: root,
		telemetry:    config.Telemetry,
		loaded:       make(map[snapshotKey]snapshotRecord),
	}, nil
}

// Search delegates recall to the backend and fails closed on every error.
func (s *Service) Search(ctx context.Context, req *indexv1.SearchRequest) (response *indexv1.SearchResponse, err error) {
	ctx, trace := s.startIndexTrace(ctx, "index_search", req.GetContext())
	defer func() { trace.finish(err, searchTraceFields(response)) }()
	defer s.observeRecallCache()
	if req == nil {
		return nil, requestError(ctx, apierr.CodeBadRequest, "search request is required")
	}
	response, err = s.backend.Search(ctx, req)
	if err != nil {
		return nil, readError(ctx, err)
	}
	if response == nil {
		return nil, requestError(ctx, apierr.CodeIndexUnavailable, "index backend returned no search response")
	}
	return response, nil
}

// FetchEvidence delegates evidence lookup to the backend and fails closed.
func (s *Service) FetchEvidence(ctx context.Context, req *indexv1.FetchEvidenceRequest) (response *indexv1.FetchEvidenceResponse, err error) {
	ctx, trace := s.startIndexTrace(ctx, "fetch_evidence", req.GetContext())
	defer func() { trace.finish(err, fetchEvidenceTraceFields(response)) }()
	if req == nil {
		return nil, requestError(ctx, apierr.CodeBadRequest, "fetch evidence request is required")
	}
	response, err = s.backend.FetchEvidence(ctx, req)
	if err != nil {
		return nil, readError(ctx, err)
	}
	if response == nil {
		return nil, requestError(ctx, apierr.CodeIndexUnavailable, "index backend returned no evidence response")
	}
	return response, nil
}

// FetchDocument delegates document lookup to the backend and fails closed.
func (s *Service) FetchDocument(ctx context.Context, req *indexv1.FetchDocumentRequest) (response *indexv1.FetchDocumentResponse, err error) {
	ctx, trace := s.startIndexTrace(ctx, "fetch_document", req.GetContext())
	defer func() { trace.finish(err, fetchDocumentTraceFields(response)) }()
	if req == nil {
		return nil, requestError(ctx, apierr.CodeBadRequest, "fetch document request is required")
	}
	response, err = s.backend.FetchDocument(ctx, req)
	if err != nil {
		return nil, readError(ctx, err)
	}
	if response == nil {
		return nil, requestError(ctx, apierr.CodeIndexUnavailable, "index backend returned no document response")
	}
	return response, nil
}

// GetSnapshot returns the requested loaded snapshot and the current active snapshot.
func (s *Service) GetSnapshot(ctx context.Context, req *indexv1.GetSnapshotRequest) (response *indexv1.GetSnapshotResponse, err error) {
	ctx, trace := s.startIndexTrace(ctx, "admin_snapshot", req.GetContext())
	defer func() { trace.finish(err, getSnapshotTraceFields(response)) }()
	if req == nil || req.GetContext() == nil || strings.TrimSpace(req.GetContext().GetTenantId()) == "" {
		return nil, requestError(ctx, apierr.CodeBadRequest, "request context tenant_id is required")
	}
	if strings.TrimSpace(req.GetContext().GetTenantId()) == store.OpsTenantID {
		return nil, requestError(ctx, apierr.CodeForbidden, "tenant_id qaq-ops is reserved for operational audit")
	}
	tenantID := req.GetContext().GetTenantId()
	active := activeForTenant(s.backend, tenantID)
	activeStatus := s.statusForSnapshot(active, active)

	var status *indexv1.SnapshotStatus
	if req.IndexVersion != nil {
		version := *req.IndexVersion
		if strings.TrimSpace(version) == "" {
			return nil, requestError(ctx, apierr.CodeBadRequest, "index_version must not be empty")
		}
		if active != nil && active.Manifest.IndexVersion == version {
			status = activeStatus
		} else {
			record, ok := s.record(snapshotKey{tenantID: tenantID, indexVersion: version})
			if !ok {
				return nil, requestError(ctx, apierr.CodeNotFound, "snapshot not found")
			}
			status = s.statusForRecord(record, active)
		}
	} else {
		if active == nil {
			return nil, requestError(ctx, apierr.CodeNotFound, "no active snapshot")
		}
		status = activeStatus
	}

	return &indexv1.GetSnapshotResponse{
		Status:        status,
		Active:        activeStatus,
		SchemaVersion: responseSchemaVersion(req.GetSchemaVersion()),
	}, nil
}

// ActivateSnapshot validates and atomically activates a snapshot artifact.
func (s *Service) ActivateSnapshot(ctx context.Context, req *indexv1.ActivateSnapshotRequest) (response *indexv1.ActivateSnapshotResponse, err error) {
	ctx, trace := s.startIndexTrace(ctx, "admin_snapshot", req.GetContext())
	defer func() { trace.finish(err, activateSnapshotTraceFields(response)) }()
	identity, ok := transport.ServiceIdentityFromContext(ctx)
	if !ok {
		return nil, requestError(ctx, apierr.CodeUnauthorized, "service identity is required")
	}
	if identity != transport.ServiceQAQWorker {
		return nil, requestError(ctx, apierr.CodeForbidden, "only qaq-worker may activate snapshots")
	}
	if req == nil || req.GetContext() == nil || strings.TrimSpace(req.GetContext().GetTenantId()) == "" {
		return nil, requestError(ctx, apierr.CodeBadRequest, "request context tenant_id is required")
	}
	if strings.TrimSpace(req.GetContext().GetTenantId()) == store.OpsTenantID {
		return nil, requestError(ctx, apierr.CodeForbidden, "tenant_id qaq-ops is reserved for operational audit")
	}
	if req.GetManifest() == nil {
		return nil, requestError(ctx, apierr.CodeBadRequest, "snapshot manifest is required")
	}
	manifest, err := manifestFromProto(req.GetManifest())
	if err != nil {
		return nil, requestError(ctx, apierr.CodeValidationFailed, err.Error())
	}
	if manifest.TenantID != req.GetContext().GetTenantId() {
		return nil, requestError(ctx, apierr.CodeValidationFailed, "manifest tenant_id does not match request context")
	}

	s.activateMu.Lock()
	defer s.activateMu.Unlock()

	previousActive := activeForTenant(s.backend, manifest.TenantID)
	previousVersion := ""
	if previousActive != nil {
		previousVersion = previousActive.Manifest.IndexVersion
	}
	if req.ExpectedActiveIndexVersion != nil && previousVersion != *req.ExpectedActiveIndexVersion {
		return nil, requestError(ctx, apierr.CodeVersionConflict, "active snapshot version does not match expected version").
			WithDetail("current_active_index_version", previousVersion)
	}

	artifactPath, err := resolveArtifactPath(s.snapshotRoot, manifest.ArtifactURI)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, requestError(ctx, apierr.CodeNotFound, "snapshot artifact not found")
		}
		return nil, requestError(ctx, apierr.CodeBadRequest, "snapshot artifact path is invalid")
	}
	data, err := os.ReadFile(artifactPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, requestError(ctx, apierr.CodeNotFound, "snapshot artifact not found")
		}
		return nil, requestError(ctx, apierr.CodeIndexUnavailable, "snapshot artifact could not be read")
	}
	if !strings.EqualFold(index.Checksum(data), manifest.Checksum) {
		return nil, requestError(ctx, apierr.CodeValidationFailed, "snapshot checksum mismatch")
	}
	if err := s.backend.Activate(ctx, manifest, data); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, apierr.FromError(err, transport.RequestIDFromContext(ctx))
		}
		return nil, requestError(ctx, apierr.CodeValidationFailed, "snapshot schema or dimension validation failed")
	}

	active := activeForTenant(s.backend, manifest.TenantID)
	if active == nil {
		return nil, requestError(ctx, apierr.CodeIndexUnavailable, "index backend did not expose an active snapshot")
	}
	record := snapshotRecord{manifest: manifest, activatedAt: time.Now().UTC()}
	s.loadedMu.Lock()
	s.loaded[snapshotKey{tenantID: manifest.TenantID, indexVersion: manifest.IndexVersion}] = record
	s.loadedMu.Unlock()

	return &indexv1.ActivateSnapshotResponse{
		Status:                     s.statusForRecord(record, active),
		PreviousActiveIndexVersion: previousVersion,
		SchemaVersion:              responseSchemaVersion(req.GetSchemaVersion()),
	}, nil
}

// RestoreActiveSnapshot loads a durable active pointer during process startup.
// It uses the same backend validation as normal activation but does not require
// a service identity because no gRPC request is involved.
func (s *Service) RestoreActiveSnapshot(ctx context.Context, manifest index.SnapshotManifest, data []byte) error {
	if s == nil || s.backend == nil {
		return fmt.Errorf("indexserver: backend is required")
	}
	if strings.TrimSpace(manifest.TenantID) == "" || strings.TrimSpace(manifest.IndexVersion) == "" {
		return fmt.Errorf("indexserver: snapshot tenant_id and index_version are required")
	}
	if manifest.SchemaVersion != index.SnapshotSchemaVersion {
		return fmt.Errorf("indexserver: unsupported snapshot schema %q", manifest.SchemaVersion)
	}
	if manifest.Dimension <= 0 || strings.TrimSpace(manifest.Checksum) == "" || strings.TrimSpace(manifest.ArtifactURI) == "" || manifest.FactSeq < 0 {
		return fmt.Errorf("indexserver: invalid snapshot manifest")
	}
	s.activateMu.Lock()
	defer s.activateMu.Unlock()
	if err := s.backend.Activate(ctx, manifest, data); err != nil {
		return fmt.Errorf("indexserver: restore active snapshot: %w", err)
	}
	active := activeForTenant(s.backend, manifest.TenantID)
	if active == nil || active.Manifest.IndexVersion != manifest.IndexVersion || active.Manifest.Checksum != manifest.Checksum {
		return fmt.Errorf("indexserver: restored active snapshot is not visible")
	}
	record := snapshotRecord{manifest: manifest, activatedAt: time.Now().UTC()}
	s.loadedMu.Lock()
	s.loaded[snapshotKey{tenantID: manifest.TenantID, indexVersion: manifest.IndexVersion}] = record
	s.loadedMu.Unlock()
	return nil
}

// RestoreActiveSnapshots loads all durable active pointers from their
// snapshot-root artifacts and fails closed on the first invalid record.
func (s *Service) RestoreActiveSnapshots(ctx context.Context, manifests []index.SnapshotManifest) error {
	for _, manifest := range manifests {
		path, err := resolveArtifactPath(s.snapshotRoot, manifest.ArtifactURI)
		if err != nil {
			return fmt.Errorf("indexserver: resolve active snapshot artifact: %w", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("indexserver: read active snapshot artifact: %w", err)
		}
		if !strings.EqualFold(index.Checksum(data), manifest.Checksum) {
			return fmt.Errorf("indexserver: active snapshot checksum mismatch")
		}
		if err := s.RestoreActiveSnapshot(ctx, manifest, data); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) record(key snapshotKey) (snapshotRecord, bool) {
	s.loadedMu.RLock()
	defer s.loadedMu.RUnlock()
	record, ok := s.loaded[key]
	return record, ok
}

func (s *Service) statusForSnapshot(snapshot, active *index.Snapshot) *indexv1.SnapshotStatus {
	if snapshot == nil {
		return nil
	}
	record, ok := s.record(snapshotKey{
		tenantID:     snapshot.Manifest.TenantID,
		indexVersion: snapshot.Manifest.IndexVersion,
	})
	if !ok {
		record.manifest = snapshot.Manifest
	}
	return s.statusForRecord(record, active)
}

func (s *Service) statusForRecord(record snapshotRecord, active *index.Snapshot) *indexv1.SnapshotStatus {
	isActive := active != nil &&
		active.Manifest.TenantID == record.manifest.TenantID &&
		active.Manifest.IndexVersion == record.manifest.IndexVersion
	state := indexv1.SnapshotState_SNAPSHOT_STATE_LOADED
	if isActive {
		state = indexv1.SnapshotState_SNAPSHOT_STATE_ACTIVE
	}
	status := &indexv1.SnapshotStatus{
		Manifest: manifestToProto(record.manifest),
		State:    state,
		IsActive: isActive,
	}
	if !record.activatedAt.IsZero() {
		status.ActivatedAt = timestamppb.New(record.activatedAt)
	}
	return status
}

func manifestFromProto(manifest *indexv1.SnapshotManifest) (index.SnapshotManifest, error) {
	if strings.TrimSpace(manifest.GetTenantId()) == "" {
		return index.SnapshotManifest{}, fmt.Errorf("manifest tenant_id is required")
	}
	if strings.TrimSpace(manifest.GetIndexVersion()) == "" {
		return index.SnapshotManifest{}, fmt.Errorf("manifest index_version is required")
	}
	if manifest.GetSchemaVersion() != index.SnapshotSchemaVersion {
		return index.SnapshotManifest{}, fmt.Errorf("unsupported snapshot schema %q", manifest.GetSchemaVersion())
	}
	if manifest.GetDimension() <= 0 {
		return index.SnapshotManifest{}, fmt.Errorf("manifest dimension must be positive")
	}
	checksum := manifest.GetChecksum()
	if len(checksum) != 64 {
		return index.SnapshotManifest{}, fmt.Errorf("manifest checksum must be a SHA-256 hex digest")
	}
	if _, err := hex.DecodeString(checksum); err != nil {
		return index.SnapshotManifest{}, fmt.Errorf("manifest checksum must be a SHA-256 hex digest")
	}
	if strings.TrimSpace(manifest.GetArtifactUri()) == "" {
		return index.SnapshotManifest{}, fmt.Errorf("manifest artifact_uri is required")
	}
	if manifest.GetFactSeq() < 0 {
		return index.SnapshotManifest{}, fmt.Errorf("manifest fact_seq must not be negative")
	}

	var createdAt time.Time
	if manifest.GetCreatedAt() != nil {
		if err := manifest.GetCreatedAt().CheckValid(); err != nil {
			return index.SnapshotManifest{}, fmt.Errorf("manifest created_at is invalid")
		}
		createdAt = manifest.GetCreatedAt().AsTime().UTC()
	}
	return index.SnapshotManifest{
		TenantID:       manifest.GetTenantId(),
		IndexVersion:   manifest.GetIndexVersion(),
		FactSeq:        manifest.GetFactSeq(),
		SchemaVersion:  manifest.GetSchemaVersion(),
		Checksum:       checksum,
		ArtifactURI:    manifest.GetArtifactUri(),
		CreatedAt:      createdAt,
		EmbeddingModel: manifest.GetEmbeddingModel(),
		Dimension:      int(manifest.GetDimension()),
	}, nil
}

func manifestToProto(manifest index.SnapshotManifest) *indexv1.SnapshotManifest {
	result := &indexv1.SnapshotManifest{
		TenantId:       manifest.TenantID,
		IndexVersion:   manifest.IndexVersion,
		FactSeq:        manifest.FactSeq,
		SchemaVersion:  manifest.SchemaVersion,
		Checksum:       manifest.Checksum,
		ArtifactUri:    manifest.ArtifactURI,
		EmbeddingModel: manifest.EmbeddingModel,
		Dimension:      int32(manifest.Dimension),
	}
	if !manifest.CreatedAt.IsZero() {
		result.CreatedAt = timestamppb.New(manifest.CreatedAt)
	}
	return result
}

func resolveArtifactPath(root, artifactURI string) (string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	candidate := artifactURI
	if strings.Contains(artifactURI, "://") || strings.HasPrefix(strings.ToLower(artifactURI), "file:") {
		parsed, err := url.Parse(artifactURI)
		if err != nil {
			return "", err
		}
		if !strings.EqualFold(parsed.Scheme, "file") || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return "", fmt.Errorf("artifact_uri must be a local file path or file URI")
		}
		if parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost") {
			return "", fmt.Errorf("artifact_uri host is not allowed")
		}
		candidate = parsed.Path
		if runtime.GOOS == "windows" && len(candidate) >= 3 && candidate[0] == '/' && candidate[2] == ':' {
			candidate = candidate[1:]
		}
	}
	if candidate == "" {
		return "", fmt.Errorf("artifact_uri path is empty")
	}
	candidate = filepath.FromSlash(candidate)
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(rootAbs, candidate)
	}
	candidate = filepath.Clean(candidate)
	if !pathWithinRoot(rootAbs, candidate) {
		return "", fmt.Errorf("artifact_uri escapes snapshot.root")
	}

	rootResolved, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", err
	}
	candidateResolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", err
	}
	if !pathWithinRoot(rootResolved, candidateResolved) {
		return "", fmt.Errorf("artifact_uri resolves outside snapshot.root")
	}
	info, err := os.Stat(candidateResolved)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("artifact_uri must reference a regular file")
	}
	return candidateResolved, nil
}

func pathWithinRoot(root, candidate string) bool {
	relative, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	if relative == "." {
		return true
	}
	return relative != ".." &&
		!strings.HasPrefix(relative, ".."+string(filepath.Separator)) &&
		!filepath.IsAbs(relative)
}

func readError(ctx context.Context, err error) error {
	var known *apierr.Error
	if errors.As(err, &known) && known != nil {
		return known
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return apierr.FromError(err, transport.RequestIDFromContext(ctx))
	}
	if errors.Is(err, index.ErrNotFound) {
		return requestError(ctx, apierr.CodeNotFound, "index object not found")
	}
	if errors.Is(err, index.ErrAmbiguousSourceRef) {
		return requestError(ctx, apierr.CodeAmbiguousSourceRef, "source reference is ambiguous")
	}
	return requestError(ctx, apierr.CodeIndexUnavailable, "index backend unavailable")
}

func requestError(ctx context.Context, code apierr.Code, message string) *apierr.Error {
	return apierr.New(code, message).WithRequestID(transport.RequestIDFromContext(ctx))
}

func responseSchemaVersion(requested string) string {
	if requested == "" {
		return index.SnapshotSchemaVersion
	}
	return requested
}
