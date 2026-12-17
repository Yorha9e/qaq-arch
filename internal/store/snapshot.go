package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SnapshotManifest 描述一个已构建索引快照的不可变元数据。
type SnapshotManifest struct {
	TenantID       string
	IndexVersion   string
	FactSeq        int64
	SchemaVersion  string
	Checksum       string
	ArtifactURI    string
	CreatedAt      time.Time
	EmbeddingModel string
	Dimension      int
}

// SaveSnapshotManifest 幂等保存 manifest；同键不同内容返回冲突。
func SaveSnapshotManifest(ctx context.Context, db *DB, manifest SnapshotManifest) error {
	if db == nil || db.rw == nil {
		return ErrReadOnly
	}
	if strings.TrimSpace(manifest.TenantID) == "" || strings.TrimSpace(manifest.IndexVersion) == "" ||
		strings.TrimSpace(manifest.SchemaVersion) == "" || strings.TrimSpace(manifest.Checksum) == "" ||
		strings.TrimSpace(manifest.ArtifactURI) == "" {
		return errors.New("store: save snapshot manifest: required fields missing")
	}
	if manifest.FactSeq < 0 || manifest.Dimension < 0 {
		return errors.New("store: save snapshot manifest: fact_seq and dimension must be non-negative")
	}
	if manifest.CreatedAt.IsZero() {
		manifest.CreatedAt = time.Now().UTC()
	}
	tx, err := db.WriteTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	existing, err := getSnapshotManifestTx(ctx, tx, manifest.TenantID, manifest.IndexVersion)
	if err == nil {
		if !sameSnapshotContent(existing, manifest) {
			return fmt.Errorf("store: snapshot manifest conflict for tenant=%q index_version=%q", manifest.TenantID, manifest.IndexVersion)
		}
		return tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO snapshot_manifests
		(tenant_id, index_version, fact_seq, schema_version, checksum, artifact_uri,
		created_at, embedding_model, dimension) VALUES(?,?,?,?,?,?,?,?,?)`,
		manifest.TenantID, manifest.IndexVersion, manifest.FactSeq, manifest.SchemaVersion,
		manifest.Checksum, manifest.ArtifactURI, manifest.CreatedAt.UnixNano(),
		manifest.EmbeddingModel, manifest.Dimension); err != nil {
		return fmt.Errorf("store: save snapshot manifest: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit snapshot manifest: %w", err)
	}
	return nil
}

// GetSnapshotManifest 按 tenant 和 index version 读取 manifest。
func GetSnapshotManifest(ctx context.Context, db *DB, tenantID, indexVersion string) (SnapshotManifest, error) {
	if db == nil {
		return SnapshotManifest{}, errors.New("store: get snapshot manifest: database required")
	}
	readDB := db.ro
	if readDB == nil {
		readDB = db.rw
	}
	if readDB == nil {
		return SnapshotManifest{}, ErrNoRW
	}
	return getSnapshotManifestTx(ctx, readDB, tenantID, indexVersion)
}

func getSnapshotManifestTx(ctx context.Context, q rowGetter, tenantID, indexVersion string) (SnapshotManifest, error) {
	var row snapshotManifestRow
	if err := q.GetContext(ctx, &row, `SELECT tenant_id, index_version, fact_seq,
		schema_version, checksum, artifact_uri, created_at, embedding_model, dimension
		FROM snapshot_manifests WHERE tenant_id=? AND index_version=?`, tenantID, indexVersion); err != nil {
		return SnapshotManifest{}, err
	}
	return row.toManifest(), nil
}

// ListSnapshotManifests 按创建时间倒序列出一个 tenant 的 manifest。
func ListSnapshotManifests(ctx context.Context, db *DB, tenantID string) ([]SnapshotManifest, error) {
	if db == nil {
		return nil, errors.New("store: list snapshot manifests: database required")
	}
	readDB := db.ro
	if readDB == nil {
		readDB = db.rw
	}
	if readDB == nil {
		return nil, ErrNoRW
	}
	var rows []snapshotManifestRow
	if err := readDB.SelectContext(ctx, &rows, `SELECT tenant_id, index_version, fact_seq,
		schema_version, checksum, artifact_uri, created_at, embedding_model, dimension
		FROM snapshot_manifests WHERE tenant_id=? ORDER BY created_at DESC, index_version DESC`, tenantID); err != nil {
		return nil, fmt.Errorf("store: list snapshot manifests: %w", err)
	}
	manifests := make([]SnapshotManifest, 0, len(rows))
	for _, row := range rows {
		manifests = append(manifests, row.toManifest())
	}
	return manifests, nil
}

type snapshotManifestRow struct {
	TenantID       string `db:"tenant_id"`
	IndexVersion   string `db:"index_version"`
	FactSeq        int64  `db:"fact_seq"`
	SchemaVersion  string `db:"schema_version"`
	Checksum       string `db:"checksum"`
	ArtifactURI    string `db:"artifact_uri"`
	CreatedAt      int64  `db:"created_at"`
	EmbeddingModel string `db:"embedding_model"`
	Dimension      int    `db:"dimension"`
}

func (r snapshotManifestRow) toManifest() SnapshotManifest {
	return SnapshotManifest{
		TenantID: r.TenantID, IndexVersion: r.IndexVersion, FactSeq: r.FactSeq,
		SchemaVersion: r.SchemaVersion, Checksum: r.Checksum, ArtifactURI: r.ArtifactURI,
		CreatedAt: time.Unix(0, r.CreatedAt).UTC(), EmbeddingModel: r.EmbeddingModel,
		Dimension: r.Dimension,
	}
}

func sameSnapshotContent(a, b SnapshotManifest) bool {
	return a.TenantID == b.TenantID && a.IndexVersion == b.IndexVersion &&
		a.FactSeq == b.FactSeq && a.SchemaVersion == b.SchemaVersion &&
		a.Checksum == b.Checksum && a.ArtifactURI == b.ArtifactURI &&
		a.EmbeddingModel == b.EmbeddingModel && a.Dimension == b.Dimension
}

func sameSnapshotManifest(a, b SnapshotManifest) bool {
	return sameSnapshotContent(a, b) && a.CreatedAt.Equal(b.CreatedAt)
}
