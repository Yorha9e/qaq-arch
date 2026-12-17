// Package migration implements the physical-separation tenant migration described
// in docs/ADR-TENANT-MIGRATION.md. The legacy database is always opened read-only;
// only the expanded target database is written.
package migration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/jmoiron/sqlx"
)

const (
	// SchemaVersion is the JSON report contract version.
	SchemaVersion = "1"
	// DefaultBatchSize is used when Options.BatchSize is zero.
	DefaultBatchSize = 500
	// DefaultBusyTimeoutMS is used when Options.BusyTimeoutMS is zero.
	DefaultBusyTimeoutMS = 5000

	statusCompleted = "completed"
	statusFailed    = "failed"
	statusSkipped   = "skipped"
)

// Options configures a migration operation. SourcePath is required by Backfill
// and Verify, TargetPath by every operation, and TenantID defaults to "internal".
// Actor is required by audited operations (Expand, Backfill, and Verify); Status
// remains read-only and does not require an actor.
type Options struct {
	SourcePath    string `json:"source_path,omitempty"`
	TargetPath    string `json:"target_path"`
	TenantID      string `json:"tenant_id"`
	Actor         string `json:"actor,omitempty"`
	BatchSize     int    `json:"batch_size"`
	BusyTimeoutMS int    `json:"busy_timeout_ms"`
}

// TableReport describes the source/target comparison for one migrated table.
type TableReport struct {
	Table          string `json:"table"`
	SourceExists   bool   `json:"source_exists"`
	TargetExists   bool   `json:"target_exists"`
	SourceCount    int64  `json:"source_count"`
	TargetCount    int64  `json:"target_count"`
	SourceChecksum string `json:"source_checksum,omitempty"`
	TargetChecksum string `json:"target_checksum,omitempty"`
	Checksum       string `json:"checksum,omitempty"`
	RowsDone       int64  `json:"rows_done"`
	Batches        int    `json:"batches"`
	LastCursor     string `json:"last_cursor,omitempty"`
	Status         string `json:"status"`
	Matched        bool   `json:"matched"`
	Error          string `json:"error,omitempty"`
}

// EventChainReport is the result of store.VerifyChain on the target tenant.
type EventChainReport struct {
	Verified   bool   `json:"verified"`
	EventCount int64  `json:"event_count"`
	Error      string `json:"error,omitempty"`
}

// StateRecord mirrors one migration_state row.
type StateRecord struct {
	ID         int64  `json:"id" db:"id"`
	Stage      string `json:"stage" db:"stage"`
	TenantID   string `json:"tenant_id" db:"tenant_id"`
	ProjectID  string `json:"project_id" db:"project_id"`
	Scope      string `json:"scope" db:"scope"`
	BatchID    string `json:"batch_id" db:"batch_id"`
	LastCursor string `json:"last_cursor" db:"last_cursor"`
	RowsDone   int64  `json:"rows_done" db:"rows_done"`
	Checksum   string `json:"checksum" db:"checksum"`
	Status     string `json:"status" db:"status"`
	Error      string `json:"error" db:"error"`
	StartedAt  int64  `json:"started_at" db:"started_at"`
	UpdatedAt  int64  `json:"updated_at" db:"updated_at"`
}

// Report is returned by every migration API and is also the qaqctl JSON shape.
type Report struct {
	SchemaVersion       string            `json:"schema_version"`
	OK                  bool              `json:"ok"`
	Stage               string            `json:"stage"`
	TenantID            string            `json:"tenant_id"`
	SourcePath          string            `json:"source_path,omitempty"`
	TargetPath          string            `json:"target_path"`
	BatchSize           int               `json:"batch_size"`
	BusyTimeoutMS       int               `json:"busy_timeout_ms"`
	TargetSchemaVersion int               `json:"target_schema_version,omitempty"`
	Initialized         bool              `json:"initialized"`
	StartedAt           int64             `json:"started_at"`
	UpdatedAt           int64             `json:"updated_at"`
	Tables              []TableReport     `json:"tables,omitempty"`
	EventChain          *EventChainReport `json:"event_chain,omitempty"`
	States              []StateRecord     `json:"states,omitempty"`
	IgnoredTables       []string          `json:"ignored_tables,omitempty"`
	Error               string            `json:"error,omitempty"`
}

// Migrator is a stateless migration runner. Each call opens and closes its own
// database handles, so a failed or interrupted call can be retried with a new
// Migrator or the same instance.
type Migrator struct {
	options Options
}

// New validates common options and applies defaults. Paths are validated by the
// individual operation so Status can run without SourcePath.
func New(options Options) (*Migrator, error) {
	if options.TenantID == "" {
		options.TenantID = "internal"
	}
	if strings.TrimSpace(options.TenantID) == "" {
		return nil, errors.New("migration: tenant_id must not be blank")
	}
	if options.BatchSize == 0 {
		options.BatchSize = DefaultBatchSize
	}
	if options.BatchSize < 0 {
		return nil, errors.New("migration: batch_size must be positive")
	}
	if options.BusyTimeoutMS == 0 {
		options.BusyTimeoutMS = DefaultBusyTimeoutMS
	}
	if options.BusyTimeoutMS < 0 {
		return nil, errors.New("migration: busy_timeout_ms must be non-negative")
	}
	return &Migrator{options: options}, nil
}

// Options returns the normalized options.
func (m *Migrator) Options() Options {
	if m == nil {
		return Options{}
	}
	return m.options
}

func (m *Migrator) validateAuditActor() error {
	if strings.TrimSpace(m.options.Actor) == "" {
		return errors.New("migration: actor is required")
	}
	return nil
}

// recordStageAudit writes only to the dedicated qaq-ops chain. It commits the
// audit event itself; callers must abort the staged operation when it fails.
func (m *Migrator) recordStageAudit(ctx context.Context, target *store.DB, stage, status string, details map[string]any) error {
	merged := make(map[string]any, len(details)+5)
	for key, value := range details {
		merged[key] = value
	}
	merged["stage"] = stage
	merged["tenant_id"] = m.options.TenantID
	merged["target_path"] = m.options.TargetPath
	merged["batch_size"] = m.options.BatchSize
	if m.options.SourcePath != "" {
		merged["source_path"] = m.options.SourcePath
	}
	tx, err := target.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("migration: begin %s audit transaction: %w", stage, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := store.AppendOpsEventTx(ctx, tx, "migration."+stage+"_"+status, m.options.Actor, "", merged); err != nil {
		return fmt.Errorf("migration: append %s audit: %w", stage, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migration: commit %s audit: %w", stage, err)
	}
	return nil
}

func (m *Migrator) recordStageFailure(ctx context.Context, target *store.DB, stage string, cause error) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return m.recordStageAudit(recordCtx, target, stage, "failed", map[string]any{"error": cause.Error()})
}

// Expand creates or upgrades the target schema. It never opens SourcePath.
func Expand(ctx context.Context, options Options) (Report, error) {
	runner, err := New(options)
	if err != nil {
		return Report{SchemaVersion: SchemaVersion, OK: false, Stage: "expand", Error: err.Error()}, err
	}
	return runner.Expand(ctx)
}

// Backfill copies the legacy tables into the target in resumable rowid batches.
func Backfill(ctx context.Context, options Options) (Report, error) {
	runner, err := New(options)
	if err != nil {
		return Report{SchemaVersion: SchemaVersion, OK: false, Stage: "backfill", Error: err.Error()}, err
	}
	return runner.Backfill(ctx)
}

// Verify compares every migrated table and verifies the target event chain.
func Verify(ctx context.Context, options Options) (Report, error) {
	runner, err := New(options)
	if err != nil {
		return Report{SchemaVersion: SchemaVersion, OK: false, Stage: "verify", Error: err.Error()}, err
	}
	return runner.Verify(ctx)
}

// Status reads migration_state from the target without opening SourcePath.
func Status(ctx context.Context, options Options) (Report, error) {
	runner, err := New(options)
	if err != nil {
		return Report{SchemaVersion: SchemaVersion, OK: false, Stage: "status", Error: err.Error()}, err
	}
	return runner.Status(ctx)
}

// Expand creates or upgrades the target schema and records the expand stage.
func (m *Migrator) Expand(ctx context.Context) (report Report, err error) {
	report = m.newReport("expand")
	defer func() { finishReport(&report, &err) }()
	if m == nil {
		return report, errors.New("migration: runner required")
	}
	if err = m.validateAuditActor(); err != nil {
		return report, err
	}
	if err = validateTargetPath(m.options.TargetPath); err != nil {
		return report, err
	}
	if strings.TrimSpace(m.options.SourcePath) != "" {
		if err = m.validateSourceTarget(); err != nil {
			return report, err
		}
	}
	if err = validateExpandTarget(ctx, m.options.TargetPath, m.options.BusyTimeoutMS); err != nil {
		return report, err
	}

	target, openErr := store.OpenRW(m.options.TargetPath, m.options.BusyTimeoutMS)
	if openErr != nil {
		return report, fmt.Errorf("migration: open target read-write: %w", openErr)
	}
	defer func() {
		if closeErr := target.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("migration: close target: %w", closeErr))
		}
	}()

	if err = target.Migrate(ctx); err != nil {
		return report, fmt.Errorf("migration: expand target schema: %w", err)
	}
	if err = m.recordStageAudit(ctx, target, "expand", "started", nil); err != nil {
		return report, err
	}
	auditStarted := true
	defer func() {
		if auditStarted && err != nil {
			if auditErr := m.recordStageFailure(ctx, target, "expand", err); auditErr != nil {
				err = errors.Join(err, auditErr)
			}
		}
	}()
	if err = validateTargetSchema(ctx, target); err != nil {
		return report, err
	}
	report.Initialized = true
	if err = m.recordExpand(ctx, target); err != nil {
		return report, err
	}
	if report.TargetSchemaVersion, err = readSchemaVersion(ctx, target); err != nil {
		return report, err
	}
	if report.States, err = loadStates(ctx, target, m.options.TenantID, ""); err != nil {
		return report, err
	}
	if err = m.recordStageAudit(ctx, target, "expand", "completed", map[string]any{
		"target_schema_version": report.TargetSchemaVersion,
		"initialized":           report.Initialized,
	}); err != nil {
		return report, err
	}
	return report, nil
}

// Status returns persisted migration_state rows using a read-only target handle.
func (m *Migrator) Status(ctx context.Context) (report Report, err error) {
	report = m.newReport("status")
	defer func() { finishReport(&report, &err) }()
	if m == nil {
		return report, errors.New("migration: runner required")
	}
	if err = validateTargetPath(m.options.TargetPath); err != nil {
		return report, err
	}
	target, openErr := store.OpenRO(m.options.TargetPath, m.options.BusyTimeoutMS)
	if openErr != nil {
		return report, fmt.Errorf("migration: open target read-only: %w", openErr)
	}
	defer func() {
		if closeErr := target.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("migration: close target: %w", closeErr))
		}
	}()

	var tableCount int
	if err = target.RO().GetContext(ctx, &tableCount, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='migration_state'`); err != nil {
		return report, fmt.Errorf("migration: inspect migration_state: %w", err)
	}
	report.Initialized = tableCount > 0
	if report.TargetSchemaVersion, err = readSchemaVersion(ctx, target); err != nil {
		return report, err
	}
	if !report.Initialized {
		return report, nil
	}
	if report.States, err = loadStates(ctx, target, m.options.TenantID, ""); err != nil {
		return report, err
	}
	return report, nil
}

func (m *Migrator) newReport(stage string) Report {
	now := time.Now().UnixMilli()
	return Report{
		SchemaVersion: SchemaVersion,
		OK:            true,
		Stage:         stage,
		TenantID:      m.options.TenantID,
		SourcePath:    m.options.SourcePath,
		TargetPath:    m.options.TargetPath,
		BatchSize:     m.options.BatchSize,
		BusyTimeoutMS: m.options.BusyTimeoutMS,
		StartedAt:     now,
		UpdatedAt:     now,
		Tables:        make([]TableReport, 0),
		States:        make([]StateRecord, 0),
		IgnoredTables: make([]string, 0),
	}
}

func finishReport(report *Report, err *error) {
	report.UpdatedAt = time.Now().UnixMilli()
	if *err != nil {
		report.OK = false
		report.Error = (*err).Error()
	}
}

func validateExpandTarget(ctx context.Context, path string, busyTimeoutMS int) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("migration: inspect target: %w", err)
	}
	if info.Size() == 0 {
		return nil
	}
	target, err := store.OpenRO(path, busyTimeoutMS)
	if err != nil {
		return fmt.Errorf("migration: inspect existing target read-only: %w", err)
	}
	defer func() { _ = target.Close() }()
	version, err := readSchemaVersion(ctx, target)
	if err != nil {
		return err
	}
	if version > 8 {
		return fmt.Errorf("migration: target schema version %d is newer than supported version 8", version)
	}
	for _, table := range []string{"entries", "chunks", "events"} {
		columns, exists, err := tableColumns(ctx, target.RO(), table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if _, ok := columns["tenant_id"]; !ok {
			return fmt.Errorf("migration: refusing in-place expand of legacy table %s; use a new target path", table)
		}
		if table == "events" {
			primaryKey, err := tablePrimaryKey(ctx, target.RO(), table)
			if err != nil {
				return err
			}
			if strings.Join(primaryKey, ",") != "tenant_id,seq" {
				return fmt.Errorf("migration: refusing in-place expand of events with primary key %v", primaryKey)
			}
		}
	}
	return nil
}

func tablePrimaryKey(ctx context.Context, database *sqlx.DB, table string) ([]string, error) {
	rows, err := database.QueryxContext(ctx, `SELECT name FROM pragma_table_info(?) WHERE pk>0 ORDER BY pk`, table)
	if err != nil {
		return nil, fmt.Errorf("migration: inspect primary key for %s: %w", table, err)
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("migration: scan primary key for %s: %w", table, err)
		}
		columns = append(columns, name)
	}
	return columns, rows.Err()
}

func validateTargetPath(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("migration: target_path is required")
	}
	return nil
}

func (m *Migrator) validateSourceTarget() error {
	if strings.TrimSpace(m.options.SourcePath) == "" {
		return errors.New("migration: source_path is required")
	}
	if err := validateTargetPath(m.options.TargetPath); err != nil {
		return err
	}
	sourceAbs, err := filepath.Abs(m.options.SourcePath)
	if err != nil {
		return fmt.Errorf("migration: resolve source path: %w", err)
	}
	targetAbs, err := filepath.Abs(m.options.TargetPath)
	if err != nil {
		return fmt.Errorf("migration: resolve target path: %w", err)
	}
	equal := filepath.Clean(sourceAbs) == filepath.Clean(targetAbs)
	if runtime.GOOS == "windows" {
		equal = strings.EqualFold(filepath.Clean(sourceAbs), filepath.Clean(targetAbs))
	}
	if equal {
		return errors.New("migration: source and target must be physically separate")
	}
	sourceInfo, sourceErr := os.Stat(m.options.SourcePath)
	targetInfo, targetErr := os.Stat(m.options.TargetPath)
	if sourceErr == nil && targetErr == nil && os.SameFile(sourceInfo, targetInfo) {
		return errors.New("migration: source and target must be physically separate")
	}
	return nil
}

func readSchemaVersion(ctx context.Context, database *store.DB) (int, error) {
	var version int
	if err := database.RO().GetContext(ctx, &version, `PRAGMA user_version`); err != nil {
		return 0, fmt.Errorf("migration: read target schema version: %w", err)
	}
	return version, nil
}

func (m *Migrator) recordExpand(ctx context.Context, target *store.DB) error {
	tx, err := target.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("migration: begin expand state transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UnixMilli()
	state := stateWrite{
		Stage:     "expand",
		TenantID:  m.options.TenantID,
		BatchID:   "expand",
		Status:    statusCompleted,
		StartedAt: now,
		UpdatedAt: now,
	}
	if err := putState(ctx, tx, state); err != nil {
		return fmt.Errorf("migration: record expand state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migration: commit expand state: %w", err)
	}
	return nil
}

type stateWrite struct {
	Stage      string
	TenantID   string
	ProjectID  string
	Scope      string
	BatchID    string
	LastCursor string
	RowsDone   int64
	Checksum   string
	Status     string
	Error      string
	StartedAt  int64
	UpdatedAt  int64
}

func putState(ctx context.Context, tx *sqlx.Tx, state stateWrite) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO migration_state
		(stage, tenant_id, project_id, scope, batch_id, last_cursor, rows_done, checksum, status, error, started_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(stage, tenant_id, project_id, scope, batch_id) DO UPDATE SET
			last_cursor=excluded.last_cursor,
			rows_done=excluded.rows_done,
			checksum=excluded.checksum,
			status=excluded.status,
			error=excluded.error,
			updated_at=excluded.updated_at`,
		state.Stage, state.TenantID, state.ProjectID, state.Scope, state.BatchID,
		state.LastCursor, state.RowsDone, state.Checksum, state.Status, state.Error,
		state.StartedAt, state.UpdatedAt)
	if err != nil {
		return err
	}
	return nil
}

func loadStates(ctx context.Context, database *store.DB, tenantID, stage string) ([]StateRecord, error) {
	query := `SELECT id, stage, tenant_id, project_id, scope, batch_id, last_cursor,
		rows_done, checksum, status, error, started_at, updated_at
		FROM migration_state WHERE tenant_id=?`
	args := []any{tenantID}
	if stage != "" {
		query += ` AND stage=?`
		args = append(args, stage)
	}
	query += ` ORDER BY id`
	rows, err := database.RO().QueryxContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("migration: query state: %w", err)
	}
	defer rows.Close()
	states := make([]StateRecord, 0)
	for rows.Next() {
		var state StateRecord
		if err := rows.Scan(&state.ID, &state.Stage, &state.TenantID, &state.ProjectID,
			&state.Scope, &state.BatchID, &state.LastCursor, &state.RowsDone,
			&state.Checksum, &state.Status, &state.Error, &state.StartedAt, &state.UpdatedAt); err != nil {
			return nil, fmt.Errorf("migration: scan state: %w", err)
		}
		states = append(states, state)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("migration: state rows: %w", err)
	}
	return states, nil
}
