package migration

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/store"
)

func TestBackfillFiltersTenantAwareSource(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	source, err := store.OpenRW(sourcePath, 5000)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"entries", "chunks", "vectors", "relations", "events", "projects", "gov_manifest", "feedback_idempotency"} {
		if _, err := source.RW().Exec(`ALTER TABLE ` + quoteIdentifier(table) + ` ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'internal'`); err != nil {
			_ = source.Close()
			t.Fatal(err)
		}
	}
	if _, err := source.RW().Exec(`UPDATE entries SET tenant_id='other-tenant' WHERE id='e_legacy_beta'`); err != nil {
		_ = source.Close()
		t.Fatal(err)
	}
	if _, err := source.RW().Exec(`UPDATE relations SET tenant_id='other-tenant'`); err != nil {
		_ = source.Close()
		t.Fatal(err)
	}
	if _, err := source.RW().Exec(`UPDATE projects SET tenant_id='other-tenant'`); err != nil {
		_ = source.Close()
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}

	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatal(err)
	}
	report, err := Backfill(ctx, options)
	if err != nil {
		t.Fatalf("Backfill: %v\n%+v", err, report)
	}
	for _, table := range report.Tables {
		if table.SourceCount != table.TargetCount || !table.Matched {
			t.Fatalf("table %s not matched: %+v", table.Table, table)
		}
	}
	target, err := store.OpenRO(targetPath, 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = target.Close() }()
	var count int64
	if err := target.RO().Get(&count, `SELECT COUNT(*) FROM entries WHERE tenant_id='internal'`); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("internal entries = %d, want 2", count)
	}
	for _, table := range []string{"relations", "projects"} {
		if err := target.RO().Get(&count, `SELECT COUNT(*) FROM `+quoteIdentifier(table)+` WHERE tenant_id='internal'`); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("other-tenant rows leaked into %s", table)
		}
	}
}

func TestBackfillPreservesExistingSourceRef(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	source, err := store.OpenRW(sourcePath, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.RW().Exec(`ALTER TABLE entries ADD COLUMN source_ref TEXT NOT NULL DEFAULT ''`); err != nil {
		_ = source.Close()
		t.Fatal(err)
	}
	if _, err := source.RW().Exec(`UPDATE entries SET source_ref='ORIGINAL-REF' WHERE id='e_legacy_alpha'`); err != nil {
		_ = source.Close()
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatal(err)
	}
	if _, err := Backfill(ctx, options); err != nil {
		t.Fatal(err)
	}
	target, err := store.OpenRO(targetPath, 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = target.Close() }()
	var sourceRef string
	if err := target.RO().Get(&sourceRef, `SELECT source_ref FROM entries WHERE id='e_legacy_alpha'`); err != nil {
		t.Fatal(err)
	}
	if sourceRef != "ORIGINAL-REF" {
		t.Fatalf("source_ref = %q, want ORIGINAL-REF", sourceRef)
	}
}

func TestExpandRefusesLegacyDatabaseInPlace(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	before := fileChecksum(t, sourcePath)
	_, err := Expand(ctx, Options{TargetPath: sourcePath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000})
	if err == nil || !strings.Contains(err.Error(), "refusing in-place expand") {
		t.Fatalf("Expand error = %v", err)
	}
	if after := fileChecksum(t, sourcePath); after != before {
		t.Fatal("refused expand modified the legacy database")
	}
}

func TestBackfillRejectsNonInternalTenant(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "tenant-b", Actor: "migration-test", BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatal(err)
	}
	if _, err := Backfill(ctx, options); err == nil || !strings.Contains(err.Error(), "only supports the internal tenant") {
		t.Fatalf("Backfill error = %v", err)
	}
}

func TestMigrateRejectsFutureSchemaVersion(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenRW(filepath.Join(t.TempDir(), "future.db"), 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.RW().Exec(`PRAGMA user_version = 9`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx); err == nil {
		t.Fatal("future schema version was downgraded")
	}
	var version int
	if err := db.RO().Get(&version, `PRAGMA user_version`); err != nil {
		t.Fatal(err)
	}
	if version != 9 {
		t.Fatalf("user_version = %d, want 9", version)
	}
}

func TestVerifyRejectsNonInternalTenant(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatal(err)
	}
	options.TenantID = "tenant-b"
	if _, err := Verify(ctx, options); err == nil || !strings.Contains(err.Error(), "only supports the internal tenant") {
		t.Fatalf("Verify error = %v", err)
	}
}

func TestBackfillTreatsEmptySourceTenantAsInternal(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	source, err := store.OpenRW(sourcePath, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.RW().Exec(`ALTER TABLE entries ADD COLUMN tenant_id TEXT NOT NULL DEFAULT ''`); err != nil {
		_ = source.Close()
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatal(err)
	}
	report, err := Backfill(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	if report.Tables[0].SourceCount != 3 || report.Tables[0].TargetCount != 3 {
		t.Fatalf("entries report = %+v", report.Tables[0])
	}
}

func TestExpandRejectsTenantEventsWithWrongPrimaryKey(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	source, err := store.OpenRW(sourcePath, 5000)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"entries", "chunks"} {
		if _, err := source.RW().Exec(`ALTER TABLE ` + quoteIdentifier(table) + ` ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'internal'`); err != nil {
			_ = source.Close()
			t.Fatal(err)
		}
	}
	if _, err := source.RW().Exec(`ALTER TABLE events ADD COLUMN tenant_id TEXT NOT NULL DEFAULT 'internal'`); err != nil {
		_ = source.Close()
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	before := fileChecksum(t, sourcePath)
	_, err = Expand(ctx, Options{TargetPath: sourcePath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000})
	if err == nil || !strings.Contains(err.Error(), "primary key") {
		t.Fatalf("Expand error = %v", err)
	}
	if after := fileChecksum(t, sourcePath); after != before {
		t.Fatal("refused expand modified events")
	}
}
