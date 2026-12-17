package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// SetActiveSnapshot atomically publishes the durable active pointer after the
// corresponding immutable manifest exists.
func SetActiveSnapshot(ctx context.Context, db *DB, manifest SnapshotManifest) error {
	if db == nil || db.rw == nil {
		return ErrReadOnly
	}
	if manifest.TenantID == "" || manifest.IndexVersion == "" {
		return errors.New("store: set active snapshot: tenant_id and index_version are required")
	}
	tx, err := db.WriteTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stored, err := getSnapshotManifestTx(ctx, tx, manifest.TenantID, manifest.IndexVersion)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: set active snapshot: manifest not found")
		}
		return err
	}
	if !sameSnapshotContent(stored, manifest) {
		return fmt.Errorf("store: set active snapshot: manifest content mismatch")
	}
	activatedAt := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `INSERT INTO active_snapshots
		(tenant_id, index_version, fact_seq, checksum, artifact_uri, activated_at)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(tenant_id) DO UPDATE SET
			index_version=excluded.index_version,
			fact_seq=excluded.fact_seq,
			checksum=excluded.checksum,
			artifact_uri=excluded.artifact_uri,
			activated_at=excluded.activated_at`,
		manifest.TenantID, manifest.IndexVersion, manifest.FactSeq, manifest.Checksum,
		manifest.ArtifactURI, activatedAt.UnixNano()); err != nil {
		return fmt.Errorf("store: set active snapshot: %w", err)
	}
	return tx.Commit()
}

const activeSnapshotSelect = `SELECT
	a.tenant_id, a.index_version, a.fact_seq, a.checksum, a.artifact_uri,
	COALESCE(m.index_version,''), COALESCE(m.fact_seq,-1), COALESCE(m.schema_version,''),
	COALESCE(m.checksum,''), COALESCE(m.artifact_uri,''), COALESCE(m.created_at,0),
	COALESCE(m.embedding_model,''), COALESCE(m.dimension,0)
	FROM active_snapshots a
	LEFT JOIN snapshot_manifests m
	  ON m.tenant_id=a.tenant_id AND m.index_version=a.index_version`

type activeSnapshotScan struct {
	tenantID          string
	indexVersion      string
	factSeq           int64
	checksum          string
	artifactURI       string
	manifestIndex     string
	manifestFactSeq   int64
	manifestSchema    string
	manifestChecksum  string
	manifestURI       string
	manifestCreatedAt int64
	manifestModel     string
	manifestDimension int
}

func (s *activeSnapshotScan) manifest(tenantID string) (SnapshotManifest, error) {
	if s.manifestIndex == "" {
		return SnapshotManifest{}, fmt.Errorf("store: active pointer for tenant %q has no snapshot manifest", tenantID)
	}
	if s.indexVersion != s.manifestIndex || s.factSeq != s.manifestFactSeq ||
		s.checksum != s.manifestChecksum || s.artifactURI != s.manifestURI {
		return SnapshotManifest{}, fmt.Errorf("store: active pointer for tenant %q does not match its snapshot manifest", tenantID)
	}
	return SnapshotManifest{
		TenantID:       tenantID,
		IndexVersion:   s.manifestIndex,
		FactSeq:        s.manifestFactSeq,
		SchemaVersion:  s.manifestSchema,
		Checksum:       s.manifestChecksum,
		ArtifactURI:    s.manifestURI,
		CreatedAt:      time.Unix(0, s.manifestCreatedAt).UTC(),
		EmbeddingModel: s.manifestModel,
		Dimension:      s.manifestDimension,
	}, nil
}

// GetActiveSnapshot returns the durable active pointer for one tenant.
func GetActiveSnapshot(ctx context.Context, db *DB, tenantID string) (SnapshotManifest, error) {
	if db == nil {
		return SnapshotManifest{}, errors.New("store: get active snapshot: database required")
	}
	readDB := db.ro
	if readDB == nil {
		readDB = db.rw
	}
	if readDB == nil {
		return SnapshotManifest{}, ErrNoRW
	}
	var scan activeSnapshotScan
	if err := readDB.QueryRowxContext(ctx, activeSnapshotSelect+` WHERE a.tenant_id=?`, tenantID).Scan(
		&scan.tenantID, &scan.indexVersion, &scan.factSeq, &scan.checksum, &scan.artifactURI,
		&scan.manifestIndex, &scan.manifestFactSeq, &scan.manifestSchema, &scan.manifestChecksum,
		&scan.manifestURI, &scan.manifestCreatedAt, &scan.manifestModel, &scan.manifestDimension,
	); err != nil {
		return SnapshotManifest{}, err
	}
	return scan.manifest(scan.tenantID)
}

// ListActiveSnapshots returns all durable active pointers ordered by tenant.
func ListActiveSnapshots(ctx context.Context, db *DB) ([]SnapshotManifest, error) {
	if db == nil {
		return nil, errors.New("store: list active snapshots: database required")
	}
	readDB := db.ro
	if readDB == nil {
		readDB = db.rw
	}
	if readDB == nil {
		return nil, ErrNoRW
	}
	rows, err := readDB.QueryxContext(ctx, activeSnapshotSelect+` ORDER BY a.tenant_id`)
	if err != nil {
		return nil, fmt.Errorf("store: list active snapshots: %w", err)
	}
	defer func() { _ = rows.Close() }()
	manifests := make([]SnapshotManifest, 0)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var scan activeSnapshotScan
		if err := rows.Scan(
			&scan.tenantID, &scan.indexVersion, &scan.factSeq, &scan.checksum, &scan.artifactURI,
			&scan.manifestIndex, &scan.manifestFactSeq, &scan.manifestSchema, &scan.manifestChecksum,
			&scan.manifestURI, &scan.manifestCreatedAt, &scan.manifestModel, &scan.manifestDimension,
		); err != nil {
			return nil, fmt.Errorf("store: list active snapshots: %w", err)
		}
		manifest, err := scan.manifest(scan.tenantID)
		if err != nil {
			return nil, err
		}
		manifests = append(manifests, manifest)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list active snapshots: %w", err)
	}
	return manifests, nil
}
