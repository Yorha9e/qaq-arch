package worker

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/index"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (s *Service) saveSnapshotManifest(ctx context.Context, manifest index.SnapshotManifest) error {
	return store.SaveSnapshotManifest(ctx, s.db, store.SnapshotManifest{
		TenantID:       manifest.TenantID,
		IndexVersion:   manifest.IndexVersion,
		FactSeq:        manifest.FactSeq,
		SchemaVersion:  manifest.SchemaVersion,
		Checksum:       manifest.Checksum,
		ArtifactURI:    manifest.ArtifactURI,
		CreatedAt:      manifest.CreatedAt,
		EmbeddingModel: manifest.EmbeddingModel,
		Dimension:      manifest.Dimension,
	})
}

func indexManifestFromStore(manifest store.SnapshotManifest) index.SnapshotManifest {
	return index.SnapshotManifest{
		TenantID:       manifest.TenantID,
		IndexVersion:   manifest.IndexVersion,
		FactSeq:        manifest.FactSeq,
		SchemaVersion:  manifest.SchemaVersion,
		Checksum:       manifest.Checksum,
		ArtifactURI:    manifest.ArtifactURI,
		CreatedAt:      manifest.CreatedAt,
		EmbeddingModel: manifest.EmbeddingModel,
		Dimension:      manifest.Dimension,
	}
}

func storeManifestFromIndex(manifest index.SnapshotManifest) store.SnapshotManifest {
	return store.SnapshotManifest{
		TenantID:       manifest.TenantID,
		IndexVersion:   manifest.IndexVersion,
		FactSeq:        manifest.FactSeq,
		SchemaVersion:  manifest.SchemaVersion,
		Checksum:       manifest.Checksum,
		ArtifactURI:    manifest.ArtifactURI,
		CreatedAt:      manifest.CreatedAt,
		EmbeddingModel: manifest.EmbeddingModel,
		Dimension:      manifest.Dimension,
	}
}

// ListSnapshotManifests returns the persisted snapshot history for one tenant.
func (s *Service) ListSnapshotManifests(ctx context.Context, req *workerv1.ListSnapshotManifestsRequest) (*workerv1.ListSnapshotManifestsResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "ListSnapshotManifests request is required")
	}
	requestCtx, err := s.normalizeRequestContext(ctx, req.GetContext(), req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	if err := s.requireJobAdmin(ctx, requestCtx.GetRequestId()); err != nil {
		return nil, err
	}
	manifests, err := store.ListSnapshotManifests(ctx, s.db, requestCtx.GetTenantId())
	if err != nil {
		return nil, mapStoreError(err, requestCtx.GetRequestId())
	}
	response := &workerv1.ListSnapshotManifestsResponse{
		Manifests:     make([]*indexv1.SnapshotManifest, 0, len(manifests)),
		SchemaVersion: serviceSchemaVersion,
	}
	for _, manifest := range manifests {
		response.Manifests = append(response.Manifests, manifestToProto(indexManifestFromStore(manifest)))
	}
	return response, nil
}

func (s *Service) writeArtifact(manifest index.SnapshotManifest, artifact []byte) (string, error) {
	path, err := s.snapshotArtifactPath(manifest.TenantID, manifest.IndexVersion)
	if err != nil {
		return "", apierr.New(apierr.CodeIndexUnavailable, err.Error())
	}
	relativeURI := filepath.ToSlash(filepath.Join(manifest.TenantID, manifest.IndexVersion+".json"))
	if existing, err := os.ReadFile(path); err == nil {
		if !bytes.Equal(existing, artifact) {
			return "", apierr.New(apierr.CodeConflict, "snapshot artifact already exists with different content")
		}
		return relativeURI, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", apierr.New(apierr.CodeIndexUnavailable, fmt.Sprintf("read snapshot artifact: %v", err))
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", apierr.New(apierr.CodeIndexUnavailable, fmt.Sprintf("create snapshot directory: %v", err))
	}
	file, err := os.CreateTemp(dir, ".index-*.tmp")
	if err != nil {
		return "", apierr.New(apierr.CodeIndexUnavailable, fmt.Sprintf("create snapshot artifact: %v", err))
	}
	tempPath := file.Name()
	defer func() {
		_ = file.Close()
		_ = os.Remove(tempPath)
	}()
	if err := file.Chmod(0o600); err != nil {
		return "", apierr.New(apierr.CodeIndexUnavailable, fmt.Sprintf("chmod snapshot artifact: %v", err))
	}
	if _, err := file.Write(artifact); err != nil {
		return "", apierr.New(apierr.CodeIndexUnavailable, fmt.Sprintf("write snapshot artifact: %v", err))
	}
	if err := file.Sync(); err != nil {
		return "", apierr.New(apierr.CodeIndexUnavailable, fmt.Sprintf("sync snapshot artifact: %v", err))
	}
	if err := file.Close(); err != nil {
		return "", apierr.New(apierr.CodeIndexUnavailable, fmt.Sprintf("close snapshot artifact: %v", err))
	}
	if err := os.Rename(tempPath, path); err != nil {
		// A concurrent retry may have published the same immutable artifact.
		if existing, readErr := os.ReadFile(path); readErr == nil && bytes.Equal(existing, artifact) {
			return relativeURI, nil
		}
		return "", apierr.New(apierr.CodeIndexUnavailable, fmt.Sprintf("publish snapshot artifact: %v", err))
	}
	return relativeURI, nil
}

func (s *Service) snapshotArtifactPath(tenantID, indexVersion string) (string, error) {
	if err := validateSnapshotComponent("tenant_id", tenantID); err != nil {
		return "", err
	}
	if err := validateSnapshotComponent("index_version", indexVersion); err != nil {
		return "", err
	}
	path, err := filepath.Abs(filepath.Join(s.snapshotRoot, tenantID, indexVersion+".json"))
	if err != nil {
		return "", fmt.Errorf("worker: resolve snapshot artifact path: %w", err)
	}
	return path, nil
}

func (s *Service) readSnapshotArtifact(manifest store.SnapshotManifest) ([]byte, error) {
	if strings.TrimSpace(manifest.ArtifactURI) == "" {
		return nil, fmt.Errorf("worker: snapshot artifact URI is empty")
	}
	path := manifest.ArtifactURI
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.snapshotRoot, filepath.FromSlash(path))
	}
	path = filepath.Clean(path)
	root, err := filepath.Abs(s.snapshotRoot)
	if err != nil {
		return nil, err
	}
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		return nil, fmt.Errorf("worker: snapshot artifact escapes snapshot root")
	}
	rootResolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("worker: resolve snapshot root: %w", err)
	}
	pathResolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("worker: resolve snapshot artifact: %w", err)
	}
	relative, err = filepath.Rel(rootResolved, pathResolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		return nil, fmt.Errorf("worker: snapshot artifact resolves outside snapshot root")
	}
	info, err := os.Stat(pathResolved)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("worker: snapshot artifact is not a regular file")
	}
	return os.ReadFile(pathResolved)
}

func validateSnapshotComponent(field, value string) error {
	if strings.TrimSpace(value) == "" || value == "." || value == ".." || strings.ContainsAny(value, "/\\:\x00") {
		return fmt.Errorf("worker: invalid snapshot %s %q", field, value)
	}
	return nil
}

func (s *Service) activateSnapshot(
	ctx context.Context,
	requestCtx *commonv1.RequestContext,
	manifest index.SnapshotManifest,
	expectedActiveIndexVersion *string,
) (*indexv1.ActivateSnapshotResponse, error) {
	if s.indexClient == nil {
		return nil, apierr.New(apierr.CodeIndexUnavailable, "index client is not configured").WithRequestID(requestCtx.GetRequestId())
	}
	auditDetails := map[string]any{
		"tenant_id":               manifest.TenantID,
		"index_version":           manifest.IndexVersion,
		"fact_seq":                manifest.FactSeq,
		"snapshot_schema_version": manifest.SchemaVersion,
		"checksum":                manifest.Checksum,
		"artifact_uri":            manifest.ArtifactURI,
		"embedding_model":         manifest.EmbeddingModel,
		"dimension":               manifest.Dimension,
	}
	if expectedActiveIndexVersion != nil {
		auditDetails["expected_active_index_version"] = *expectedActiveIndexVersion
	}
	if err := s.appendSnapshotAudit(ctx, requestCtx, "snapshot.activation_requested", auditDetails); err != nil {
		if auditErr := s.recordSnapshotActivationFailure(ctx, requestCtx, auditDetails, "requested_audit", err); auditErr != nil {
			return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("record snapshot activation audit: %v; record activation failure audit: %v", err, auditErr)).WithRequestID(requestCtx.GetRequestId())
		}
		return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("record snapshot activation audit: %v", err)).WithRequestID(requestCtx.GetRequestId())
	}
	request := &indexv1.ActivateSnapshotRequest{
		Context:                    activationContext(requestCtx),
		Manifest:                   manifestToProto(manifest),
		ExpectedActiveIndexVersion: expectedActiveIndexVersion,
		SchemaVersion:              serviceSchemaVersion,
	}
	response, err := s.indexClient.ActivateSnapshot(ctx, request)
	if err != nil {
		mappedErr := mapIndexError(err, requestCtx.GetRequestId())
		if auditErr := s.recordSnapshotActivationFailure(ctx, requestCtx, auditDetails, "index_call", mappedErr); auditErr != nil {
			return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("snapshot activation failed: %v; record activation failure audit: %v", mappedErr, auditErr)).WithRequestID(requestCtx.GetRequestId())
		}
		return nil, mappedErr
	}
	if err := validateActivationResponse(response, manifest); err != nil {
		if auditErr := s.recordSnapshotActivationFailure(ctx, requestCtx, auditDetails, "response_validation", err); auditErr != nil {
			return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("snapshot activation failed: %v; record activation failure audit: %v", err, auditErr)).WithRequestID(requestCtx.GetRequestId())
		}
		return nil, err.WithRequestID(requestCtx.GetRequestId())
	}
	if err := store.SetActiveSnapshot(ctx, s.db, storeManifestFromIndex(manifest)); err != nil {
		mappedErr := apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("persist active snapshot pointer: %v", err)).WithRequestID(requestCtx.GetRequestId())
		if auditErr := s.recordSnapshotActivationFailure(ctx, requestCtx, auditDetails, "active_pointer", mappedErr); auditErr != nil {
			return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("persist active snapshot pointer: %v; record activation failure audit: %v", err, auditErr)).WithRequestID(requestCtx.GetRequestId())
		}
		return nil, mappedErr
	}
	completedDetails := make(map[string]any, len(auditDetails)+2)
	for key, value := range auditDetails {
		completedDetails[key] = value
	}
	completedDetails["previous_active_index_version"] = response.GetPreviousActiveIndexVersion()
	completedDetails["active_index_version"] = manifest.IndexVersion
	if err := s.appendSnapshotAudit(ctx, requestCtx, "snapshot.activation_completed", completedDetails); err != nil {
		return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("record snapshot activation completion audit: %v", err)).WithRequestID(requestCtx.GetRequestId())
	}
	return response, nil
}

func activationContext(requestCtx *commonv1.RequestContext) *commonv1.RequestContext {
	cloned := proto.Clone(requestCtx).(*commonv1.RequestContext)
	cloned.ActorOrServiceIdentity = workerServiceIdentity
	if cloned.GetSchemaVersion() == "" {
		cloned.SchemaVersion = serviceSchemaVersion
	}
	return cloned
}

func manifestToProto(manifest index.SnapshotManifest) *indexv1.SnapshotManifest {
	return &indexv1.SnapshotManifest{
		TenantId:       manifest.TenantID,
		IndexVersion:   manifest.IndexVersion,
		FactSeq:        manifest.FactSeq,
		SchemaVersion:  manifest.SchemaVersion,
		Checksum:       manifest.Checksum,
		ArtifactUri:    manifest.ArtifactURI,
		CreatedAt:      timestamppb.New(manifest.CreatedAt),
		EmbeddingModel: manifest.EmbeddingModel,
		Dimension:      int32(manifest.Dimension),
	}
}

func validateActivationResponse(response *indexv1.ActivateSnapshotResponse, manifest index.SnapshotManifest) *apierr.Error {
	if response == nil || response.GetStatus() == nil {
		return apierr.New(apierr.CodeIndexUnavailable, "index returned an empty activation response")
	}
	status := response.GetStatus()
	if status.GetState() != indexv1.SnapshotState_SNAPSHOT_STATE_ACTIVE || !status.GetIsActive() {
		return apierr.New(apierr.CodeIndexUnavailable, "index did not activate the snapshot")
	}
	active := status.GetManifest()
	if active == nil || active.GetTenantId() != manifest.TenantID || active.GetIndexVersion() != manifest.IndexVersion || active.GetChecksum() != manifest.Checksum {
		return apierr.New(apierr.CodeIndexUnavailable, "index activated a different snapshot manifest")
	}
	return nil
}

func mapIndexError(err error, requestID string) error {
	var known *apierr.Error
	if errors.As(err, &known) {
		return known.WithRequestID(requestID)
	}
	return apierr.New(apierr.CodeIndexUnavailable, err.Error()).WithRequestID(requestID)
}

func (s *Service) appendSnapshotAudit(ctx context.Context, requestCtx *commonv1.RequestContext, event string, details map[string]any) error {
	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := store.AppendOpsEventTx(ctx, tx, event, requestCtx.GetActorOrServiceIdentity(), requestCtx.GetRequestId(), details); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) recordSnapshotActivationFailure(ctx context.Context, requestCtx *commonv1.RequestContext, details map[string]any, phase string, cause error) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	failureDetails := make(map[string]any, len(details)+2)
	for key, value := range details {
		failureDetails[key] = value
	}
	failureDetails["phase"] = phase
	failureDetails["error"] = cause.Error()
	return s.appendSnapshotAudit(recordCtx, requestCtx, "snapshot.activation_failed", failureDetails)
}

func (s *Service) recordSnapshotRebuildFailure(ctx context.Context, requestCtx *commonv1.RequestContext, details map[string]any, phase string, cause error) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	failureDetails := make(map[string]any, len(details)+2)
	for key, value := range details {
		failureDetails[key] = value
	}
	failureDetails["phase"] = phase
	failureDetails["error"] = cause.Error()
	return s.appendSnapshotAudit(recordCtx, requestCtx, "snapshot.rebuild_failed", failureDetails)
}

// RebuildIndex synchronously builds and activates an immutable snapshot.
func (s *Service) RebuildIndex(ctx context.Context, req *workerv1.RebuildIndexRequest) (*workerv1.RebuildIndexResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "RebuildIndex request is required")
	}
	requestCtx, err := s.normalizeRequestContext(ctx, req.GetContext(), req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	if err := s.requireAdmin(ctx, requestCtx.GetRequestId()); err != nil {
		return nil, err
	}
	if req.GetFactSeq() < 0 {
		return nil, apierr.New(apierr.CodeBadRequest, "fact_seq must be non-negative").WithRequestID(requestCtx.GetRequestId())
	}
	if _, err := s.snapshotArtifactPath(requestCtx.GetTenantId(), req.GetIndexVersion()); err != nil {
		return nil, apierr.New(apierr.CodeBadRequest, err.Error()).WithRequestID(requestCtx.GetRequestId())
	}
	schemaVersion := req.GetSnapshotSchemaVersion()
	if schemaVersion == "" {
		schemaVersion = index.SnapshotSchemaVersion
	}
	if schemaVersion != index.SnapshotSchemaVersion {
		return nil, apierr.New(apierr.CodeUnsupportedFormat, "unsupported snapshot schema_version").WithRequestID(requestCtx.GetRequestId())
	}
	auditDetails := map[string]any{
		"tenant_id":               requestCtx.GetTenantId(),
		"index_version":           req.GetIndexVersion(),
		"fact_seq":                req.GetFactSeq(),
		"snapshot_schema_version": schemaVersion,
		"embedding_model":         s.embeddingModel,
		"dimension":               s.dimension,
	}
	if err := s.appendSnapshotAudit(ctx, requestCtx, "snapshot.rebuild_requested", auditDetails); err != nil {
		return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("record snapshot rebuild audit: %v", err)).WithRequestID(requestCtx.GetRequestId())
	}
	manifest, artifact, err := s.buildArtifact(ctx, requestCtx.GetTenantId(), req.GetIndexVersion(), "", s.embeddingModel, s.dimension, req.GetFactSeq())
	if err != nil {
		mappedErr := apierr.New(apierr.CodeIndexUnavailable, err.Error()).WithRequestID(requestCtx.GetRequestId())
		if auditErr := s.recordSnapshotRebuildFailure(ctx, requestCtx, auditDetails, "build", err); auditErr != nil {
			return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("snapshot rebuild failed: %v; record rebuild failure audit: %v", err, auditErr)).WithRequestID(requestCtx.GetRequestId())
		}
		return nil, mappedErr
	}
	manifest.ArtifactURI, err = s.writeArtifact(manifest, artifact)
	if err != nil {
		if auditErr := s.recordSnapshotRebuildFailure(ctx, requestCtx, auditDetails, "write_artifact", err); auditErr != nil {
			return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("snapshot rebuild failed: %v; record rebuild failure audit: %v", err, auditErr)).WithRequestID(requestCtx.GetRequestId())
		}
		return nil, err
	}
	if err := s.saveSnapshotManifest(ctx, manifest); err != nil {
		mappedErr := apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(requestCtx.GetRequestId())
		if auditErr := s.recordSnapshotRebuildFailure(ctx, requestCtx, auditDetails, "save_manifest", err); auditErr != nil {
			return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("snapshot rebuild failed: %v; record rebuild failure audit: %v", err, auditErr)).WithRequestID(requestCtx.GetRequestId())
		}
		return nil, mappedErr
	}
	if _, err := s.activateSnapshot(ctx, requestCtx, manifest, nil); err != nil {
		return nil, err
	}
	return &workerv1.RebuildIndexResponse{
		IndexVersion:  manifest.IndexVersion,
		FactSeq:       manifest.FactSeq,
		State:         workerv1.SnapshotPublishState_SNAPSHOT_PUBLISH_STATE_ACTIVE,
		ArtifactUri:   manifest.ArtifactURI,
		SchemaVersion: serviceSchemaVersion,
	}, nil
}

// RollbackSnapshot activates a previously saved manifest without deleting facts.
func (s *Service) RollbackSnapshot(ctx context.Context, req *workerv1.RollbackSnapshotRequest) (*workerv1.RollbackSnapshotResponse, error) {
	if req == nil {
		return nil, apierr.New(apierr.CodeBadRequest, "RollbackSnapshot request is required")
	}
	requestCtx, err := s.normalizeRequestContext(ctx, req.GetContext(), req.GetSchemaVersion())
	if err != nil {
		return nil, err
	}
	if err := s.requireAdmin(ctx, requestCtx.GetRequestId()); err != nil {
		return nil, err
	}
	return s.rollbackSnapshot(ctx, requestCtx, req.GetTargetIndexVersion(), req.ExpectedActiveIndexVersion, req.GetReason())
}

func (s *Service) rollbackSnapshot(
	ctx context.Context,
	requestCtx *commonv1.RequestContext,
	targetIndexVersion string,
	expectedActiveIndexVersion *string,
	reason string,
) (*workerv1.RollbackSnapshotResponse, error) {
	if strings.TrimSpace(targetIndexVersion) == "" {
		return nil, apierr.New(apierr.CodeBadRequest, "target_index_version is required").WithRequestID(requestCtx.GetRequestId())
	}
	if s.indexClient == nil {
		return nil, apierr.New(apierr.CodeIndexUnavailable, "index client is not configured").WithRequestID(requestCtx.GetRequestId())
	}
	expectedActive := ""
	if expectedActiveIndexVersion != nil {
		expectedActive = *expectedActiveIndexVersion
	}
	auditDetails := map[string]any{
		"tenant_id":                     requestCtx.GetTenantId(),
		"target_index_version":          targetIndexVersion,
		"expected_active_index_version": expectedActive,
	}
	if reason != "" {
		auditDetails["reason"] = reason
	}
	if err := s.appendSnapshotAudit(ctx, requestCtx, "snapshot.rollback_requested", auditDetails); err != nil {
		return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("record snapshot rollback audit: %v", err)).WithRequestID(requestCtx.GetRequestId())
	}
	manifest, err := store.GetSnapshotManifest(ctx, s.db, requestCtx.GetTenantId(), targetIndexVersion)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, apierr.New(apierr.CodeNotFound, "snapshot manifest not found").WithRequestID(requestCtx.GetRequestId())
		}
		return nil, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(requestCtx.GetRequestId())
	}
	artifact, err := s.readSnapshotArtifact(manifest)
	if err != nil {
		return nil, apierr.New(apierr.CodeIndexUnavailable, fmt.Sprintf("read snapshot artifact: %v", err)).WithRequestID(requestCtx.GetRequestId())
	}
	if index.Checksum(artifact) != manifest.Checksum {
		return nil, apierr.New(apierr.CodeIndexUnavailable, "snapshot artifact checksum mismatch").WithRequestID(requestCtx.GetRequestId())
	}

	// A retry may reach this point after activation succeeded but before the job
	// recorded success. Treat an already-active target as an idempotent success.
	if current, readErr := s.indexClient.GetSnapshot(ctx, &indexv1.GetSnapshotRequest{
		Context:       activationContext(requestCtx),
		SchemaVersion: serviceSchemaVersion,
	}); readErr == nil && current != nil && current.GetStatus() != nil &&
		current.GetStatus().GetIsActive() && current.GetStatus().GetManifest() != nil &&
		current.GetStatus().GetManifest().GetTenantId() == requestCtx.GetTenantId() &&
		current.GetStatus().GetManifest().GetIndexVersion() == targetIndexVersion {
		if err := store.SetActiveSnapshot(ctx, s.db, manifest); err != nil {
			return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("persist active snapshot pointer: %v", err)).WithRequestID(requestCtx.GetRequestId())
		}
		completedDetails := map[string]any{
			"tenant_id":                     requestCtx.GetTenantId(),
			"target_index_version":          targetIndexVersion,
			"previous_active_index_version": targetIndexVersion,
			"active_index_version":          targetIndexVersion,
			"fact_seq":                      manifest.FactSeq,
			"idempotent":                    true,
		}
		if err := s.appendSnapshotAudit(ctx, requestCtx, "snapshot.rollback_completed", completedDetails); err != nil {
			return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("record snapshot rollback completion audit: %v", err)).WithRequestID(requestCtx.GetRequestId())
		}
		return &workerv1.RollbackSnapshotResponse{
			ActiveIndexVersion:         targetIndexVersion,
			PreviousActiveIndexVersion: targetIndexVersion,
			FactSeq:                    manifest.FactSeq,
			State:                      workerv1.SnapshotPublishState_SNAPSHOT_PUBLISH_STATE_ACTIVE,
			SchemaVersion:              serviceSchemaVersion,
		}, nil
	}

	response, err := s.activateSnapshot(ctx, requestCtx, indexManifestFromStore(manifest), expectedActiveIndexVersion)
	if err != nil {
		return nil, err
	}
	completedDetails := map[string]any{
		"tenant_id":                     requestCtx.GetTenantId(),
		"target_index_version":          targetIndexVersion,
		"previous_active_index_version": response.GetPreviousActiveIndexVersion(),
		"active_index_version":          targetIndexVersion,
		"fact_seq":                      manifest.FactSeq,
		"idempotent":                    false,
	}
	if err := s.appendSnapshotAudit(ctx, requestCtx, "snapshot.rollback_completed", completedDetails); err != nil {
		return nil, apierr.New(apierr.CodeFactStoreUnavailable, fmt.Sprintf("record snapshot rollback completion audit: %v", err)).WithRequestID(requestCtx.GetRequestId())
	}
	return &workerv1.RollbackSnapshotResponse{
		ActiveIndexVersion:         manifest.IndexVersion,
		PreviousActiveIndexVersion: response.GetPreviousActiveIndexVersion(),
		FactSeq:                    manifest.FactSeq,
		State:                      workerv1.SnapshotPublishState_SNAPSHOT_PUBLISH_STATE_ACTIVE,
		SchemaVersion:              serviceSchemaVersion,
	}, nil
}
