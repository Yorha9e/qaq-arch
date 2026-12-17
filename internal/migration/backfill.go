package migration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/jmoiron/sqlx"
)

var errCheckpointConflict = errors.New("migration: checkpoint changed concurrently; retry backfill")

type checkpoint struct {
	lastCursor string
	rowsDone   int64
	checksum   string
	status     string
}

type sourceBatchRow struct {
	rowid  int64
	values []any
}

// Backfill copies all supported legacy tables. The source read transaction gives
// the whole run one consistent snapshot; every target data batch is committed in
// its own write transaction together with its checkpoint.
func (m *Migrator) Backfill(ctx context.Context) (report Report, err error) {
	report = m.newReport("backfill")
	defer func() { finishReport(&report, &err) }()
	if m == nil {
		return report, errors.New("migration: runner required")
	}
	if err = m.validateAuditActor(); err != nil {
		return report, err
	}
	if m.options.TenantID != "internal" {
		return report, errors.New("migration: legacy backfill only supports the internal tenant; create new tenants through tenant-aware ingest")
	}
	if err = m.validateSourceTarget(); err != nil {
		return report, err
	}
	if _, statErr := os.Stat(m.options.TargetPath); statErr != nil {
		if os.IsNotExist(statErr) {
			return report, errors.New("migration: target does not exist; run expand first")
		}
		return report, fmt.Errorf("migration: inspect target: %w", statErr)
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
	if err = validateTargetSchema(ctx, target); err != nil {
		return report, err
	}
	if err = m.recordStageAudit(ctx, target, "backfill", "started", nil); err != nil {
		return report, err
	}
	defer func() {
		if err != nil {
			if auditErr := m.recordStageFailure(ctx, target, "backfill", err); auditErr != nil {
				err = errors.Join(err, auditErr)
			}
		}
	}()

	source, openErr := store.OpenRO(m.options.SourcePath, m.options.BusyTimeoutMS)
	if openErr != nil {
		return report, fmt.Errorf("migration: open source read-only: %w", openErr)
	}
	defer func() {
		if closeErr := source.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("migration: close source: %w", closeErr))
		}
	}()
	sourceTx, err := source.ReadTx(ctx)
	if err != nil {
		return report, fmt.Errorf("migration: begin source snapshot: %w", err)
	}
	defer func() { _ = sourceTx.Rollback() }()
	sources, err := inspectSourceTables(ctx, sourceTx)
	if err != nil {
		return report, err
	}
	report.IgnoredTables = ignoredSourceTables(ctx, sourceTx)

	for _, spec := range migratedTables {
		tableReport, tableErr := m.backfillTable(ctx, sourceTx, target, spec, sources[spec.name])
		report.Tables = append(report.Tables, tableReport)
		if tableErr != nil {
			return report, tableErr
		}
	}
	if report.States, err = loadStates(ctx, target, m.options.TenantID, "backfill"); err != nil {
		return report, err
	}
	if err = m.recordStageAudit(ctx, target, "backfill", "completed", map[string]any{
		"tables":         report.Tables,
		"ignored_tables": report.IgnoredTables,
	}); err != nil {
		return report, err
	}
	return report, nil
}

func (m *Migrator) backfillTable(ctx context.Context, sourceTx *sqlx.Tx, target *store.DB, spec tableSpec, source sourceTable) (report TableReport, err error) {
	report = TableReport{Table: spec.name, SourceExists: source.exists, TargetExists: true}
	cp, _, err := loadCheckpoint(ctx, target, m.options.TenantID, spec.name)
	if err != nil {
		report.Status = statusFailed
		report.Error = err.Error()
		return report, err
	}
	checkpointLoaded := true
	batchID := spec.name + ":checkpoint"
	defer func() {
		if err == nil {
			return
		}
		report.Status = statusFailed
		report.Error = err.Error()
		if checkpointLoaded && !errors.Is(err, errCheckpointConflict) {
			if recordErr := m.recordBackfillFailure(ctx, target, spec.name, batchID, cp, err); recordErr != nil {
				err = errors.Join(err, recordErr)
				report.Error = err.Error()
			}
		}
	}()

	targetStats, err := statsForTarget(ctx, target, spec, m.options.TenantID)
	if err != nil {
		batchID = spec.name + ":verify"
		return report, err
	}
	report.TargetCount = targetStats.count
	report.TargetChecksum = targetStats.checksum
	if !source.exists {
		if cp.lastCursor != "" || cp.rowsDone != 0 {
			return report, fmt.Errorf("source table %s disappeared after %d rows were migrated", spec.name, cp.rowsDone)
		}
		if err := m.recordSkippedTable(ctx, target, spec.name, cp); err != nil {
			return report, err
		}
		report.Status = statusSkipped
		report.Error = "source table does not exist"
		return report, nil
	}

	cursor, hasCursor, err := decodeCheckpointCursor(cp)
	if err != nil {
		return report, err
	}
	for {
		batchID = spec.name + ":checkpoint"
		rows, batchChecksum, err := readSourceBatch(ctx, sourceTx, spec, source, m.options.TenantID, m.options.BatchSize, cursor, hasCursor)
		if err != nil {
			return report, err
		}
		if len(rows) == 0 {
			batchID = spec.name + ":verify"
			break
		}
		batchID = spec.name + ":rowid:" + strconv.FormatInt(rows[len(rows)-1].rowid, 10)
		updated, err := m.writeBatch(ctx, target, spec, rows, batchChecksum, cp, batchID)
		if err != nil {
			return report, err
		}
		cp = updated
		cursor = rows[len(rows)-1].rowid
		hasCursor = true
		report.Batches++
	}

	targetStats, err = statsForTarget(ctx, target, spec, m.options.TenantID)
	if err != nil {
		batchID = spec.name + ":verify"
		return report, err
	}
	report.TargetCount = targetStats.count
	report.TargetChecksum = targetStats.checksum
	report.RowsDone = cp.rowsDone
	report.LastCursor = cp.lastCursor
	sourceStats, err := statsForSource(ctx, sourceTx, spec, source, m.options.TenantID)
	if err != nil {
		batchID = spec.name + ":verify"
		return report, err
	}
	report.SourceCount = sourceStats.count
	report.SourceChecksum = sourceStats.checksum
	if cp.rowsDone != sourceStats.count {
		batchID = spec.name + ":verify"
		return report, fmt.Errorf("source table %s checkpoint rows_done = %d, source count = %d", spec.name, cp.rowsDone, sourceStats.count)
	}
	if sourceStats.count != targetStats.count || sourceStats.checksum != targetStats.checksum {
		batchID = spec.name + ":verify"
		return report, fmt.Errorf("source/target mismatch for %s: source count=%d checksum=%s; target count=%d checksum=%s",
			spec.name, sourceStats.count, sourceStats.checksum, targetStats.count, targetStats.checksum)
	}
	if err := m.recordTableVerified(ctx, target, spec.name, cp, sourceStats.count, sourceStats.checksum); err != nil {
		batchID = spec.name + ":verify"
		return report, err
	}
	report.Checksum = sourceStats.checksum
	report.Status = statusCompleted
	report.Matched = true
	return report, nil
}

func readSourceBatch(ctx context.Context, sourceTx *sqlx.Tx, spec tableSpec, source sourceTable, tenantID string, batchSize int, cursor int64, hasCursor bool) ([]sourceBatchRow, string, error) {
	queryText := `SELECT rowid, ` + strings.Join(source.projection, ", ") + ` FROM ` + quoteIdentifier(spec.name)
	where, filterArgs := sourceTenantFilter(source, tenantID)
	args := make([]any, 0, 4)
	args = append(args, tenantID)
	if where != "" {
		queryText += where
		args = append(args, filterArgs[1:]...)
	}
	if hasCursor {
		if where == "" {
			queryText += ` WHERE`
		} else {
			queryText += ` AND`
		}
		queryText += ` rowid>?`
		args = append(args, cursor)
	}
	queryText += ` ORDER BY rowid LIMIT ?`
	args = append(args, batchSize)
	rows, err := sourceTx.QueryxContext(ctx, queryText, args...)
	if err != nil {
		return nil, "", fmt.Errorf("migration: read source batch %s: %w", spec.name, err)
	}
	defer rows.Close()

	digest := newTableHash(spec)
	batch := make([]sourceBatchRow, 0)
	for rows.Next() {
		row := sourceBatchRow{values: make([]any, len(spec.columns))}
		destinations := make([]any, 0, len(spec.columns)+1)
		destinations = append(destinations, &row.rowid)
		destinations = append(destinations, valueDestinations(row.values)...)
		if err := rows.Scan(destinations...); err != nil {
			return nil, "", fmt.Errorf("migration: scan source batch %s: %w", spec.name, err)
		}
		row.values = cloneValues(row.values)
		if err := hashValueRow(digest, row.values); err != nil {
			return nil, "", fmt.Errorf("migration: checksum source batch %s: %w", spec.name, err)
		}
		batch = append(batch, row)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("migration: source batch rows %s: %w", spec.name, err)
	}
	return batch, finishTableHash(digest, int64(len(batch))), nil
}

func (m *Migrator) writeBatch(ctx context.Context, target *store.DB, spec tableSpec, rows []sourceBatchRow, batchChecksum string, cp checkpoint, batchID string) (checkpoint, error) {
	tx, err := target.WriteTx(ctx)
	if err != nil {
		return cp, fmt.Errorf("migration: begin target batch %s: %w", spec.name, err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, row := range rows {
		if err := ensureTargetRow(ctx, tx, spec, row.values); err != nil {
			return cp, fmt.Errorf("migration: import %s rowid=%d: %w", spec.name, row.rowid, err)
		}
	}
	lastCursor := strconv.FormatInt(rows[len(rows)-1].rowid, 10)
	updated := checkpoint{
		lastCursor: lastCursor,
		rowsDone:   cp.rowsDone + int64(len(rows)),
		checksum:   batchChecksum,
		status:     statusCompleted,
	}
	now := time.Now().UnixMilli()
	batchState := stateWrite{
		Stage:      "backfill",
		TenantID:   m.options.TenantID,
		BatchID:    batchID,
		LastCursor: lastCursor,
		RowsDone:   updated.rowsDone,
		Checksum:   batchChecksum,
		Status:     statusCompleted,
		StartedAt:  now,
		UpdatedAt:  now,
	}
	if err := putState(ctx, tx, batchState); err != nil {
		return cp, fmt.Errorf("migration: record batch %s: %w", batchID, err)
	}
	checkpointState := batchState
	checkpointState.BatchID = spec.name + ":checkpoint"
	if err := putCheckpointState(ctx, tx, checkpointState, cp); err != nil {
		return cp, fmt.Errorf("migration: update checkpoint %s: %w", spec.name, err)
	}
	if err := tx.Commit(); err != nil {
		return cp, fmt.Errorf("migration: commit batch %s: %w", batchID, err)
	}
	return updated, nil
}

func ensureTargetRow(ctx context.Context, tx *sqlx.Tx, spec tableSpec, values []any) error {
	where := quoteIdentifier("tenant_id") + `=?`
	args := make([]any, 0, len(spec.keys)+1)
	tenantIndex := columnIndex(spec, "tenant_id")
	if tenantIndex < 0 {
		return errors.New("target specification has no tenant_id")
	}
	args = append(args, values[tenantIndex])
	for _, key := range spec.keys {
		index := columnIndex(spec, key)
		if index < 0 {
			return fmt.Errorf("target specification has no key column %s", key)
		}
		where += ` AND ` + quoteIdentifier(key) + `=?`
		args = append(args, values[index])
	}
	projection := make([]string, 0, len(spec.columns))
	for _, column := range spec.columns {
		projection = append(projection, quoteIdentifier(column))
	}
	existing := make([]any, len(spec.columns))
	err := tx.QueryRowxContext(ctx, `SELECT `+strings.Join(projection, ", ")+` FROM `+quoteIdentifier(spec.name)+` WHERE `+where, args...).Scan(valueDestinations(existing)...)
	if err == nil {
		equal, difference, compareErr := equalValueRows(spec, existing, values)
		if compareErr != nil {
			return compareErr
		}
		if !equal {
			return fmt.Errorf("existing target row differs at %s; refusing to overwrite", difference)
		}
		return nil
	}
	if !isNoRows(err) {
		return fmt.Errorf("inspect existing target row: %w", err)
	}

	placeholders := make([]string, 0, len(spec.columns))
	for range spec.columns {
		placeholders = append(placeholders, "?")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+quoteIdentifier(spec.name)+` (`+strings.Join(projection, ", ")+`) VALUES(`+strings.Join(placeholders, ", ")+`)`, values...)
	if err != nil {
		return fmt.Errorf("insert target row: %w", err)
	}
	return nil
}

func columnIndex(spec tableSpec, name string) int {
	for index, column := range spec.columns {
		if column == name {
			return index
		}
	}
	return -1
}

func cloneValues(values []any) []any {
	cloned := make([]any, len(values))
	for index, value := range values {
		if blob, ok := value.([]byte); ok {
			cloned[index] = append([]byte(nil), blob...)
		} else {
			cloned[index] = value
		}
	}
	return cloned
}

func loadCheckpoint(ctx context.Context, target *store.DB, tenantID, table string) (checkpoint, bool, error) {
	var state struct {
		LastCursor string `db:"last_cursor"`
		RowsDone   int64  `db:"rows_done"`
		Checksum   string `db:"checksum"`
		Status     string `db:"status"`
	}
	err := target.RO().GetContext(ctx, &state, `SELECT last_cursor, rows_done, checksum, status
		FROM migration_state
		WHERE stage='backfill' AND tenant_id=? AND project_id='' AND scope='' AND batch_id=?`,
		tenantID, table+":checkpoint")
	if isNoRows(err) {
		return checkpoint{}, false, nil
	}
	if err != nil {
		return checkpoint{}, false, fmt.Errorf("migration: load checkpoint %s: %w", table, err)
	}
	if state.RowsDone < 0 {
		return checkpoint{}, true, fmt.Errorf("migration: checkpoint %s has negative rows_done", table)
	}
	if state.LastCursor == "" && state.RowsDone != 0 {
		return checkpoint{}, true, fmt.Errorf("migration: checkpoint %s has rows_done without a cursor", table)
	}
	if state.LastCursor != "" && state.RowsDone == 0 {
		return checkpoint{}, true, fmt.Errorf("migration: checkpoint %s has a cursor without rows_done", table)
	}
	switch state.Status {
	case statusCompleted, statusFailed, statusSkipped:
	default:
		return checkpoint{}, true, fmt.Errorf("migration: checkpoint %s has invalid status %q", table, state.Status)
	}
	return checkpoint{lastCursor: state.LastCursor, rowsDone: state.RowsDone, checksum: state.Checksum, status: state.Status}, true, nil
}

func decodeCheckpointCursor(cp checkpoint) (int64, bool, error) {
	if cp.lastCursor == "" {
		return 0, false, nil
	}
	cursor, err := strconv.ParseInt(cp.lastCursor, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("migration: invalid checkpoint cursor %q: %w", cp.lastCursor, err)
	}
	return cursor, true, nil
}

func putCheckpointState(ctx context.Context, tx *sqlx.Tx, state stateWrite, expected checkpoint) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO migration_state
		(stage, tenant_id, project_id, scope, batch_id, last_cursor, rows_done, checksum, status, error, started_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(stage, tenant_id, project_id, scope, batch_id) DO UPDATE SET
			last_cursor=excluded.last_cursor,
			rows_done=excluded.rows_done,
			checksum=excluded.checksum,
			status=excluded.status,
			error=excluded.error,
			updated_at=excluded.updated_at
		WHERE migration_state.last_cursor=? AND migration_state.rows_done=?`,
		state.Stage, state.TenantID, state.ProjectID, state.Scope, state.BatchID,
		state.LastCursor, state.RowsDone, state.Checksum, state.Status, state.Error,
		state.StartedAt, state.UpdatedAt, expected.lastCursor, expected.rowsDone)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return errCheckpointConflict
	}
	return nil
}

func (m *Migrator) recordSkippedTable(ctx context.Context, target *store.DB, table string, cp checkpoint) error {
	tx, err := target.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("migration: begin skipped state transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UnixMilli()
	state := stateWrite{
		Stage:      "backfill",
		TenantID:   m.options.TenantID,
		BatchID:    table + ":checkpoint",
		LastCursor: cp.lastCursor,
		RowsDone:   cp.rowsDone,
		Checksum:   cp.checksum,
		Status:     statusSkipped,
		Error:      "source table does not exist",
		StartedAt:  now,
		UpdatedAt:  now,
	}
	if err := putCheckpointState(ctx, tx, state, cp); err != nil {
		return fmt.Errorf("migration: record skipped table %s: %w", table, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migration: commit skipped table %s: %w", table, err)
	}
	return nil
}

func (m *Migrator) recordTableVerified(ctx context.Context, target *store.DB, table string, cp checkpoint, rowsDone int64, checksum string) error {
	tx, err := target.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("migration: begin verification state transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UnixMilli()
	checkpointState := stateWrite{
		Stage:      "backfill",
		TenantID:   m.options.TenantID,
		BatchID:    table + ":checkpoint",
		LastCursor: cp.lastCursor,
		RowsDone:   rowsDone,
		Checksum:   checksum,
		Status:     statusCompleted,
		StartedAt:  now,
		UpdatedAt:  now,
	}
	if err := putCheckpointState(ctx, tx, checkpointState, cp); err != nil {
		return fmt.Errorf("migration: finalize checkpoint %s: %w", table, err)
	}
	verifyState := checkpointState
	verifyState.BatchID = table + ":verify"
	if err := putState(ctx, tx, verifyState); err != nil {
		return fmt.Errorf("migration: record verified table %s: %w", table, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migration: commit verified table %s: %w", table, err)
	}
	return nil
}

func (m *Migrator) recordBackfillFailure(ctx context.Context, target *store.DB, table, batchID string, cp checkpoint, cause error) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tx, err := target.WriteTx(recordCtx)
	if err != nil {
		return fmt.Errorf("migration: record failure state: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UnixMilli()
	state := stateWrite{
		Stage:      "backfill",
		TenantID:   m.options.TenantID,
		BatchID:    table + ":checkpoint",
		LastCursor: cp.lastCursor,
		RowsDone:   cp.rowsDone,
		Checksum:   cp.checksum,
		Status:     statusFailed,
		Error:      cause.Error(),
		StartedAt:  now,
		UpdatedAt:  now,
	}
	if err := putCheckpointState(recordCtx, tx, state, cp); err != nil {
		if errors.Is(err, errCheckpointConflict) {
			return nil
		}
		return fmt.Errorf("migration: record failure checkpoint %s: %w", table, err)
	}
	if batchID != "" && batchID != table+":checkpoint" {
		batchState := state
		batchState.BatchID = batchID
		if err := putState(recordCtx, tx, batchState); err != nil {
			return fmt.Errorf("migration: record failed batch %s: %w", batchID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migration: commit failure state %s: %w", table, err)
	}
	return nil
}

func ignoredSourceTables(ctx context.Context, sourceTx *sqlx.Tx) []string {
	migrated := make(map[string]bool, len(migratedTables))
	for _, spec := range migratedTables {
		migrated[spec.name] = true
	}
	rows, err := sourceTx.QueryxContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return []string{}
	}
	defer rows.Close()
	var ignored []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return []string{}
		}
		if !migrated[name] {
			ignored = append(ignored, name)
		}
	}
	return ignored
}
