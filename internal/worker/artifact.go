package worker

import (
	"context"

	"github.com/Yorha9e/qaq-arch/internal/index"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

// buildArtifact delegates to the authoritative index builder. Keeping the
// wrapper lets worker tests inject the same package-level seam without duplicating
// snapshot semantics in the worker.
func (s *Service) buildArtifact(ctx context.Context, tenantID, indexVersion, artifactURI, embeddingModel string, dimension int, factSeq int64) (index.SnapshotManifest, []byte, error) {
	return index.BuildArtifact(ctx, s.db, tenantID, indexVersion, artifactURI, embeddingModel, dimension, factSeq)
}

// buildCurrentArtifact selects the tenant water level atomically for upload publication.
func (s *Service) buildCurrentArtifact(ctx context.Context, tenantID, artifactURI, embeddingModel string, dimension int) (index.SnapshotManifest, []byte, error) {
	return index.BuildCurrentArtifact(ctx, s.db, tenantID, artifactURI, embeddingModel, dimension)
}

// prepareCurrentSnapshot builds and stores the immutable snapshot before the
// job enters indexing, so JobStatus.index_version always names a real manifest.
func (s *Service) prepareCurrentSnapshot(ctx context.Context, job *jobs.Job) (index.SnapshotManifest, error) {
	manifest, artifact, err := s.buildCurrentArtifact(ctx, job.TenantID, "", s.embeddingModel, s.dimension)
	if err != nil {
		return index.SnapshotManifest{}, err
	}
	manifest.ArtifactURI, err = s.writeArtifact(manifest, artifact)
	if err != nil {
		return index.SnapshotManifest{}, err
	}
	if err := s.saveSnapshotManifest(ctx, manifest); err != nil {
		return index.SnapshotManifest{}, err
	}
	return manifest, nil
}

// activateStoredSnapshot activates the manifest already recorded on a retry.
func (s *Service) activateStoredSnapshot(ctx context.Context, job *jobs.Job) error {
	stored, err := store.GetSnapshotManifest(ctx, s.db, job.TenantID, job.IndexVersion)
	if err != nil {
		return err
	}
	_, err = s.activateSnapshot(ctx, jobRequestContext(*job), indexManifestFromStore(stored), nil)
	return err
}
