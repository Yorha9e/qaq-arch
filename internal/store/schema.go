package store

import (
	"context"
	"fmt"

	"github.com/jmoiron/sqlx"
)

const schema = `
CREATE TABLE IF NOT EXISTS jobs(
  id                 TEXT PRIMARY KEY,
  tenant_id          TEXT NOT NULL,
  actor              TEXT NOT NULL,
  job_type           TEXT NOT NULL,
  idempotency_key    TEXT NOT NULL,
  request_hash       TEXT NOT NULL,
  status             TEXT NOT NULL,
  stage              TEXT NOT NULL DEFAULT '',
  attempts           INTEGER NOT NULL DEFAULT 0,
  last_error_code    TEXT NOT NULL DEFAULT '',
  last_error_message TEXT NOT NULL DEFAULT '',
  result_ref         TEXT NOT NULL DEFAULT '',
  result             BLOB NOT NULL DEFAULT X'',
  fact_seq           INTEGER NOT NULL DEFAULT 0,
  state_version      INTEGER NOT NULL DEFAULT 0,
  revision           INTEGER NOT NULL DEFAULT 0,
  index_version      TEXT NOT NULL DEFAULT '',
  request_id         TEXT NOT NULL DEFAULT '',
  trace_id           TEXT NOT NULL DEFAULT '',
  policy_id          TEXT NOT NULL DEFAULT '',
  policy_version     TEXT NOT NULL DEFAULT '',
  config_hash        TEXT NOT NULL DEFAULT '',
  project_id         TEXT NOT NULL DEFAULT '',
  org_id             TEXT NOT NULL DEFAULT '',
  payload            BLOB NOT NULL,
  expected_state_version INTEGER,
  expected_entry_version INTEGER,
  expected_seq          INTEGER,
  created_at         INTEGER NOT NULL,
  updated_at         INTEGER NOT NULL,
  finished_at        INTEGER,
  dead_lettered      INTEGER NOT NULL DEFAULT 0,
  lease_owner        TEXT NOT NULL DEFAULT '',
  lease_until        INTEGER,
  UNIQUE(tenant_id, actor, job_type, idempotency_key)
);
CREATE INDEX IF NOT EXISTS idx_jobs_claim
  ON jobs(status, lease_until, created_at);
CREATE INDEX IF NOT EXISTS idx_jobs_tenant_created
  ON jobs(tenant_id, created_at);

CREATE TABLE IF NOT EXISTS outbox(
  id           TEXT PRIMARY KEY,
  tenant_id    TEXT NOT NULL,
  job_id       TEXT NOT NULL,
  topic        TEXT NOT NULL,
  payload      BLOB NOT NULL,
  created_at   INTEGER NOT NULL,
  published_at INTEGER,
  attempts     INTEGER NOT NULL DEFAULT 0,
  last_error   TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_outbox_pending
  ON outbox(tenant_id, created_at) WHERE published_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_outbox_job ON outbox(job_id);

CREATE TABLE IF NOT EXISTS entries(
  id              TEXT PRIMARY KEY,
  tenant_id       TEXT NOT NULL,
  content_hash    TEXT NOT NULL,
  path            TEXT NOT NULL,
  section         TEXT NOT NULL DEFAULT '',
  block_idx       INTEGER NOT NULL DEFAULT 0,
  quote_prefix    TEXT NOT NULL DEFAULT '',
  quote_suffix    TEXT NOT NULL DEFAULT '',
  text            TEXT NOT NULL,
  scope           TEXT NOT NULL,
  project_id      TEXT NOT NULL DEFAULT '',
  status          TEXT NOT NULL,
  source_type     TEXT NOT NULL DEFAULT '',
  source_file_hash TEXT NOT NULL DEFAULT '',
  version         INTEGER NOT NULL DEFAULT 1,
  supersedes_id   TEXT NOT NULL DEFAULT '',
  source_ref      TEXT NOT NULL,
  created_seq     INTEGER NOT NULL DEFAULT 0,
  updated_seq     INTEGER NOT NULL DEFAULT 0,
  UNIQUE(tenant_id, content_hash)
);
CREATE INDEX IF NOT EXISTS idx_entries_tenant_path
  ON entries(tenant_id, path, version);
CREATE INDEX IF NOT EXISTS idx_entries_tenant_project_status
  ON entries(tenant_id, project_id, status);
CREATE INDEX IF NOT EXISTS idx_entries_tenant_source_hash
  ON entries(tenant_id, source_file_hash);

CREATE TABLE IF NOT EXISTS chunks(
  chunk_id   TEXT PRIMARY KEY,
  tenant_id  TEXT NOT NULL,
  text       TEXT NOT NULL,
  entry_ids  TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  scope      TEXT NOT NULL,
  status     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chunks_tenant_project_status
  ON chunks(tenant_id, project_id, status);

CREATE TABLE IF NOT EXISTS vectors(
  chunk_id  TEXT PRIMARY KEY,
  tenant_id TEXT NOT NULL DEFAULT 'internal',
  embedding BLOB NOT NULL,
  dim       INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_vectors_tenant ON vectors(tenant_id, chunk_id);

CREATE TABLE IF NOT EXISTS projects(
  id        TEXT NOT NULL,
  tenant_id TEXT NOT NULL,
  name      TEXT NOT NULL DEFAULT '',
  scope     TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(tenant_id, id)
);

CREATE TABLE IF NOT EXISTS relations(
  tenant_id TEXT NOT NULL,
  from_id    TEXT NOT NULL,
  relation   TEXT NOT NULL,
  to_id      TEXT NOT NULL,
  created_seq INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(tenant_id, from_id, relation, to_id)
);
CREATE INDEX IF NOT EXISTS idx_relations_tenant_from
  ON relations(tenant_id, from_id, relation);

CREATE TABLE IF NOT EXISTS events(
  tenant_id TEXT NOT NULL,
  seq       INTEGER NOT NULL,
  wall_ts   INTEGER NOT NULL,
  actor     TEXT NOT NULL,
  payload   BLOB NOT NULL,
  prev_hash TEXT NOT NULL,
  hash      TEXT NOT NULL,
  PRIMARY KEY(tenant_id, seq)
);
CREATE INDEX IF NOT EXISTS idx_events_tenant_seq ON events(tenant_id, seq);

CREATE TABLE IF NOT EXISTS snapshot_manifests(
  tenant_id       TEXT NOT NULL,
  index_version   TEXT NOT NULL,
  fact_seq        INTEGER NOT NULL,
  schema_version  TEXT NOT NULL,
  checksum        TEXT NOT NULL,
  artifact_uri    TEXT NOT NULL,
  created_at      INTEGER NOT NULL,
  embedding_model TEXT NOT NULL DEFAULT '',
  dimension       INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(tenant_id, index_version),
  UNIQUE(tenant_id, fact_seq, index_version)
);
CREATE INDEX IF NOT EXISTS idx_snapshot_manifests_tenant_created
  ON snapshot_manifests(tenant_id, created_at);

CREATE TABLE IF NOT EXISTS active_snapshots(
  tenant_id     TEXT PRIMARY KEY,
  index_version TEXT NOT NULL,
  fact_seq      INTEGER NOT NULL,
  checksum      TEXT NOT NULL,
  artifact_uri  TEXT NOT NULL,
  activated_at  INTEGER NOT NULL,
  UNIQUE(tenant_id, index_version)
);

CREATE TABLE IF NOT EXISTS feedback_states(
  tenant_id       TEXT NOT NULL,
  scope           TEXT NOT NULL,
  state_version   INTEGER NOT NULL,
  max_version     INTEGER NOT NULL,
  state_hash      TEXT NOT NULL,
  derived_from_seq INTEGER NOT NULL DEFAULT 0,
  state_json      BLOB NOT NULL,
  stale_binding   INTEGER NOT NULL DEFAULT 0,
  updated_at      INTEGER NOT NULL,
  PRIMARY KEY(tenant_id, scope)
);

CREATE TABLE IF NOT EXISTS job_effects(
  job_id        TEXT PRIMARY KEY,
  tenant_id     TEXT NOT NULL,
  job_type      TEXT NOT NULL,
  scope         TEXT NOT NULL DEFAULT '',
  fact_seq      INTEGER NOT NULL DEFAULT 0,
  index_version TEXT NOT NULL DEFAULT '',
  result_json   BLOB NOT NULL,
  created_at    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_job_effects_tenant
  ON job_effects(tenant_id, created_at);

CREATE TABLE IF NOT EXISTS upload_sessions(
  id                TEXT PRIMARY KEY,
  tenant_id         TEXT NOT NULL,
  actor             TEXT NOT NULL,
  job_id            TEXT NOT NULL UNIQUE,
  project_id        TEXT NOT NULL DEFAULT '',
  org_id            TEXT NOT NULL DEFAULT '',
  policy_id         TEXT NOT NULL DEFAULT '',
  policy_version    TEXT NOT NULL DEFAULT '',
  config_hash       TEXT NOT NULL DEFAULT '',
  idempotency_key   TEXT NOT NULL,
  commit_key        TEXT NOT NULL DEFAULT '',
  package_format    TEXT NOT NULL,
  manifest_sha256   TEXT NOT NULL,
  metadata          BLOB NOT NULL DEFAULT X'',
  status            TEXT NOT NULL,
  max_file_bytes    INTEGER NOT NULL,
  max_total_bytes   INTEGER NOT NULL,
  fact_seq          INTEGER NOT NULL DEFAULT 0,
  index_version     TEXT NOT NULL DEFAULT '',
  created_at        INTEGER NOT NULL,
  updated_at        INTEGER NOT NULL,
  expires_at        INTEGER NOT NULL,
  UNIQUE(tenant_id, actor, idempotency_key)
);
CREATE INDEX IF NOT EXISTS idx_upload_sessions_tenant_created
  ON upload_sessions(tenant_id, created_at);
CREATE INDEX IF NOT EXISTS idx_upload_sessions_status_expiry
  ON upload_sessions(status, expires_at);

CREATE TABLE IF NOT EXISTS upload_files(
  upload_id       TEXT NOT NULL,
  tenant_id       TEXT NOT NULL DEFAULT 'internal',
  file_id         TEXT NOT NULL,
  path            TEXT NOT NULL,
  format          TEXT NOT NULL,
  size_bytes      INTEGER NOT NULL,
  sha256          TEXT NOT NULL,
  status          TEXT NOT NULL,
  received_bytes  INTEGER NOT NULL DEFAULT 0,
  sha256_verified  INTEGER NOT NULL DEFAULT 0,
  artifact_uri    TEXT NOT NULL DEFAULT '',
  ingested_at     INTEGER,
  error_code      TEXT NOT NULL DEFAULT '',
  error_message   TEXT NOT NULL DEFAULT '',
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL,
  PRIMARY KEY(upload_id, file_id),
  UNIQUE(upload_id, path)
);
CREATE INDEX IF NOT EXISTS idx_upload_files_upload_status
  ON upload_files(upload_id, status);
CREATE INDEX IF NOT EXISTS idx_upload_files_tenant_upload
  ON upload_files(tenant_id, upload_id, status);

CREATE TABLE IF NOT EXISTS gov_manifest(
  tenant_id      TEXT NOT NULL DEFAULT 'internal',
  manifest_key   TEXT NOT NULL,
  project_id     TEXT,
  doc_id         TEXT,
  head_commit    TEXT,
  schema_version TEXT,
  body           TEXT,
  updated_at     INTEGER,
  PRIMARY KEY(tenant_id, manifest_key)
);
CREATE INDEX IF NOT EXISTS idx_gov_manifest_tenant_project
  ON gov_manifest(tenant_id, project_id, doc_id);

CREATE TABLE IF NOT EXISTS feedback_idempotency(
  tenant_id TEXT NOT NULL DEFAULT 'internal',
  scope     TEXT NOT NULL,
  key       TEXT NOT NULL,
  seq       INTEGER NOT NULL,
  PRIMARY KEY(tenant_id, scope, key)
);
CREATE INDEX IF NOT EXISTS idx_feedback_idempotency_tenant_seq
  ON feedback_idempotency(tenant_id, seq);

CREATE TABLE IF NOT EXISTS migration_state(
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  stage       TEXT NOT NULL,
  tenant_id   TEXT NOT NULL,
  project_id  TEXT NOT NULL DEFAULT '',
  scope       TEXT NOT NULL DEFAULT '',
  batch_id    TEXT NOT NULL,
  last_cursor TEXT NOT NULL DEFAULT '',
  rows_done   INTEGER NOT NULL DEFAULT 0,
  checksum    TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL,
  error       TEXT NOT NULL DEFAULT '',
  started_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL,
  UNIQUE(stage, tenant_id, project_id, scope, batch_id)
);
CREATE INDEX IF NOT EXISTS idx_migration_state_tenant_stage
  ON migration_state(tenant_id, stage, project_id, scope);
`

const eventsTenantSchema = `
CREATE TABLE events__tenant_migration(
  tenant_id TEXT NOT NULL,
  seq       INTEGER NOT NULL,
  wall_ts   INTEGER NOT NULL,
  actor     TEXT NOT NULL,
  payload   BLOB NOT NULL,
  prev_hash TEXT NOT NULL,
  hash      TEXT NOT NULL,
  PRIMARY KEY(tenant_id, seq)
)`

// migrateLegacyEvents 将旧版全局 events 表扩容为 tenant 事件链。
// internal 历史行只新增 tenant_id='internal'，seq/payload/prev_hash/hash 原样复制。
func migrateLegacyEvents(ctx context.Context, tx *sqlx.Tx) error {
	var tableCount int
	if err := tx.GetContext(ctx, &tableCount, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='events'`); err != nil {
		return fmt.Errorf("store: inspect events table: %w", err)
	}
	if tableCount == 0 {
		return nil
	}

	var tenantColumns int
	if err := tx.GetContext(ctx, &tenantColumns, `SELECT COUNT(*) FROM pragma_table_info('events') WHERE name='tenant_id'`); err != nil {
		return fmt.Errorf("store: inspect events tenant column: %w", err)
	}
	var chainPKColumns int
	if err := tx.GetContext(ctx, &chainPKColumns, `SELECT COUNT(*) FROM pragma_table_info('events') WHERE name IN ('tenant_id','seq') AND pk > 0`); err != nil {
		return fmt.Errorf("store: inspect events primary key: %w", err)
	}
	if tenantColumns == 1 {
		if chainPKColumns == 2 {
			return nil
		}
		return fmt.Errorf("store: events has tenant_id but unexpected primary key; refusing in-place rebuild")
	}

	if _, err := tx.ExecContext(ctx, eventsTenantSchema); err != nil {
		return fmt.Errorf("store: create tenant events table: %w", err)
	}
	tenantExpr := "'internal'"
	copySQL := `INSERT INTO events__tenant_migration
		(tenant_id, seq, wall_ts, actor, payload, prev_hash, hash)
		SELECT ` + tenantExpr + `, seq, wall_ts, actor, payload, prev_hash, hash FROM events`
	if _, err := tx.ExecContext(ctx, copySQL); err != nil {
		return fmt.Errorf("store: copy legacy events: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE events`); err != nil {
		return fmt.Errorf("store: drop legacy events table: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE events__tenant_migration RENAME TO events`); err != nil {
		return fmt.Errorf("store: activate tenant events table: %w", err)
	}
	return nil
}
