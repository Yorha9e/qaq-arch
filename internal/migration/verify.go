package migration

import (
	"context"
	"errors"
	"fmt"

	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/jmoiron/sqlx"
)

// Verify performs a read-only source count and content-checksum comparison for
// every migrated table, validates the target tenant event chain, and records the
// verification stage in the target's qaq-ops audit chain.
func (m *Migrator) Verify(ctx context.Context) (report Report, err error) {
	report = m.newReport("verify")
	defer func() { finishReport(&report, &err) }()
	if m == nil {
		return report, errors.New("migration: runner required")
	}
	if err = m.validateAuditActor(); err != nil {
		return report, err
	}
	if m.options.TenantID != "internal" {
		return report, errors.New("migration: legacy verify only supports the internal tenant")
	}
	if err = m.validateSourceTarget(); err != nil {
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
	if err = validateTargetSchema(ctx, target); err != nil {
		return report, err
	}
	if report.TargetSchemaVersion, err = readSchemaVersion(ctx, target); err != nil {
		return report, err
	}
	if err = m.recordStageAudit(ctx, target, "verify", "started", nil); err != nil {
		return report, err
	}
	defer func() {
		if err != nil {
			if auditErr := m.recordStageFailure(ctx, target, "verify", err); auditErr != nil {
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

	var failures []error
	for _, spec := range migratedTables {
		tableReport, tableErr := verifyTable(ctx, sourceTx, target, spec, sources[spec.name], m.options.TenantID)
		report.Tables = append(report.Tables, tableReport)
		if tableErr != nil {
			failures = append(failures, tableErr)
		}
	}

	chainReport := &EventChainReport{}
	report.EventChain = chainReport
	if countErr := target.RO().GetContext(ctx, &chainReport.EventCount, `SELECT COUNT(*) FROM events WHERE tenant_id=?`, m.options.TenantID); countErr != nil {
		chainReport.Error = fmt.Sprintf("count target events: %v", countErr)
		failures = append(failures, errors.New(chainReport.Error))
	} else if chainErr := store.VerifyChain(ctx, target, m.options.TenantID); chainErr != nil {
		chainReport.Error = chainErr.Error()
		failures = append(failures, fmt.Errorf("migration: verify event chain: %w", chainErr))
	} else {
		chainReport.Verified = true
	}

	if len(failures) > 0 {
		err = errors.Join(failures...)
		return report, err
	}
	if err = m.recordStageAudit(ctx, target, "verify", "completed", map[string]any{
		"tables":         report.Tables,
		"ignored_tables": report.IgnoredTables,
		"event_chain":    report.EventChain,
	}); err != nil {
		return report, err
	}
	return report, nil
}

func verifyTable(ctx context.Context, sourceTx *sqlx.Tx, target *store.DB, spec tableSpec, source sourceTable, tenantID string) (TableReport, error) {
	report := TableReport{Table: spec.name, SourceExists: source.exists, TargetExists: true}
	targetStats, err := statsForTarget(ctx, target, spec, tenantID)
	if err != nil {
		report.Status = statusFailed
		report.Error = err.Error()
		return report, err
	}
	report.TargetCount = targetStats.count
	report.TargetChecksum = targetStats.checksum
	if !source.exists {
		report.Status = statusSkipped
		report.Error = "source table does not exist"
		return report, nil
	}
	sourceStats, err := statsForSource(ctx, sourceTx, spec, source, tenantID)
	if err != nil {
		report.Status = statusFailed
		report.Error = err.Error()
		return report, err
	}
	report.SourceCount = sourceStats.count
	report.SourceChecksum = sourceStats.checksum
	if sourceStats.count != targetStats.count || sourceStats.checksum != targetStats.checksum {
		report.Status = statusFailed
		report.Error = fmt.Sprintf("source count=%d checksum=%s; target count=%d checksum=%s",
			sourceStats.count, sourceStats.checksum, targetStats.count, targetStats.checksum)
		return report, fmt.Errorf("migration: source/target mismatch for %s: %s", spec.name, report.Error)
	}
	report.Checksum = sourceStats.checksum
	report.RowsDone = targetStats.count
	report.Status = statusCompleted
	report.Matched = true
	return report, nil
}
