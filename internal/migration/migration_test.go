package migration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/tenant"
)

func TestBackfillPreservesLegacyFieldsAndEventChain(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BatchSize: 2, BusyTimeoutMS: 5000}

	expand, err := Expand(ctx, options)
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if !expand.OK || expand.TargetSchemaVersion != 8 {
		t.Fatalf("Expand report = %+v", expand)
	}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatalf("second Expand: %v", err)
	}

	sourceBefore := fileChecksum(t, sourcePath)
	backfill, err := Backfill(ctx, options)
	if err != nil {
		t.Fatalf("Backfill: %v\nreport: %+v", err, backfill)
	}
	if !backfill.OK || len(backfill.Tables) != len(migratedTables) {
		t.Fatalf("Backfill report = %+v", backfill)
	}
	for _, table := range backfill.Tables {
		if table.Status != statusCompleted || !table.Matched || table.SourceCount != table.TargetCount || table.SourceChecksum != table.TargetChecksum {
			t.Fatalf("table report = %+v", table)
		}
	}
	if sourceAfter := fileChecksum(t, sourcePath); sourceAfter != sourceBefore {
		t.Fatalf("source database changed during read-only migration: %s -> %s", sourceBefore, sourceAfter)
	}
	if len(backfill.IgnoredTables) != 1 || backfill.IgnoredTables[0] != "meta" {
		t.Fatalf("ignored tables = %v, want [meta]", backfill.IgnoredTables)
	}

	target, err := store.OpenRO(targetPath, 5000)
	if err != nil {
		t.Fatalf("open target: %v", err)
	}
	defer func() { _ = target.Close() }()

	entry := struct {
		ID             string
		TenantID       string
		ContentHash    string
		Path           string
		Section        string
		BlockIdx       int64
		QuotePrefix    string
		QuoteSuffix    string
		Text           string
		Scope          string
		ProjectID      string
		Status         string
		SourceType     string
		SourceFileHash string
		Version        int64
		SupersedesID   string
		SourceRef      string
		CreatedSeq     int64
		UpdatedSeq     int64
	}{}
	if err := target.RO().QueryRow(`SELECT id, tenant_id, content_hash, path, section, block_idx,
		quote_prefix, quote_suffix, text, scope, project_id, status, source_type, source_file_hash,
		version, supersedes_id, source_ref, created_seq, updated_seq FROM entries WHERE id=?`, "e_legacy_alpha").Scan(
		&entry.ID, &entry.TenantID, &entry.ContentHash, &entry.Path, &entry.Section, &entry.BlockIdx,
		&entry.QuotePrefix, &entry.QuoteSuffix, &entry.Text, &entry.Scope, &entry.ProjectID, &entry.Status,
		&entry.SourceType, &entry.SourceFileHash, &entry.Version, &entry.SupersedesID, &entry.SourceRef,
		&entry.CreatedSeq, &entry.UpdatedSeq); err != nil {
		t.Fatalf("read migrated entry: %v", err)
	}
	if entry.ID != "e_legacy_alpha" || entry.TenantID != "internal" || entry.ContentHash != "historical-hash-alpha" {
		t.Fatalf("identity fields changed: %+v", entry)
	}
	if entry.Path != "docs/历史.md" || entry.Section != "构建~节" || entry.BlockIdx != 2 || entry.SourceRef != "docs/历史.md#构建~节~2" {
		t.Fatalf("source fields changed: %+v", entry)
	}
	if entry.QuotePrefix != "「前缀」" || entry.QuoteSuffix != "」后缀" || entry.Text != "legacy\x00text α" {
		t.Fatalf("text fields changed: %+v", entry)
	}
	if entry.Scope != "project:legacy" || entry.ProjectID != "project-1" || entry.Status != "active" || entry.SourceType != "formal" {
		t.Fatalf("classification fields changed: %+v", entry)
	}
	if entry.SourceFileHash != "file-hash-1" || entry.Version != 7 || entry.SupersedesID != "e_legacy_previous" || entry.CreatedSeq != 41 || entry.UpdatedSeq != 53 {
		t.Fatalf("history fields changed: %+v", entry)
	}

	var chunk struct {
		ID        string
		TenantID  string
		Text      string
		EntryIDs  string
		ProjectID string
		Scope     string
		Status    string
	}
	if err := target.RO().QueryRow(`SELECT chunk_id, tenant_id, text, entry_ids, project_id, scope, status FROM chunks WHERE chunk_id=?`, "c_legacy_alpha").Scan(
		&chunk.ID, &chunk.TenantID, &chunk.Text, &chunk.EntryIDs, &chunk.ProjectID, &chunk.Scope, &chunk.Status); err != nil {
		t.Fatalf("read migrated chunk: %v", err)
	}
	if chunk.ID != "c_legacy_alpha" || chunk.TenantID != "internal" || chunk.Text != "chunk α" || chunk.EntryIDs != `["e_legacy_alpha","e_legacy_alias"]` || chunk.ProjectID != "project-1" || chunk.Scope != "project:legacy" || chunk.Status != "active" {
		t.Fatalf("chunk changed: %+v", chunk)
	}

	var vectorChunk, vectorTenant string
	var embedding []byte
	var dimension int64
	if err := target.RO().QueryRow(`SELECT chunk_id, tenant_id, embedding, dim FROM vectors WHERE chunk_id=?`, "c_legacy_alpha").Scan(&vectorChunk, &vectorTenant, &embedding, &dimension); err != nil {
		t.Fatalf("read migrated vector: %v", err)
	}
	if vectorChunk != "c_legacy_alpha" || vectorTenant != "internal" || !bytes.Equal(embedding, []byte{0, 1, 2, 255}) || dimension != 4 {
		t.Fatalf("vector changed: chunk=%s tenant=%s embedding=%v dim=%d", vectorChunk, vectorTenant, embedding, dimension)
	}

	var relationTenant, fromID, relation, toID string
	var createdSeq int64
	if err := target.RO().QueryRow(`SELECT tenant_id, from_id, relation, to_id, created_seq FROM relations WHERE from_id=?`, "e_legacy_beta").Scan(&relationTenant, &fromID, &relation, &toID, &createdSeq); err != nil {
		t.Fatalf("read migrated relation: %v", err)
	}
	if relationTenant != "internal" || fromID != "e_legacy_beta" || relation != "alias" || toID != "e_legacy_alpha" || createdSeq != 77 {
		t.Fatalf("relation changed: %s %s %s %s %d", relationTenant, fromID, relation, toID, createdSeq)
	}

	var projectTenant, projectName, projectScope string
	if err := target.RO().QueryRow(`SELECT tenant_id, name, scope FROM projects WHERE id=?`, "project-1").Scan(&projectTenant, &projectName, &projectScope); err != nil {
		t.Fatalf("read migrated project: %v", err)
	}
	if projectTenant != "internal" || projectName != "Legacy 项目" || projectScope != "project:legacy" {
		t.Fatalf("project changed: %q %q %q", projectTenant, projectName, projectScope)
	}

	var manifestTenant, manifestKey, manifestBody string
	var manifestProject, manifestDoc, manifestHead, manifestSchema sql.NullString
	var manifestUpdated sql.NullInt64
	if err := target.RO().QueryRow(`SELECT tenant_id, manifest_key, project_id, doc_id, head_commit, schema_version, body, updated_at FROM gov_manifest WHERE manifest_key=?`, "manifest-1").Scan(
		&manifestTenant, &manifestKey, &manifestProject, &manifestDoc, &manifestHead, &manifestSchema, &manifestBody, &manifestUpdated); err != nil {
		t.Fatalf("read migrated manifest: %v", err)
	}
	if manifestTenant != "internal" || manifestKey != "manifest-1" || !manifestProject.Valid || manifestProject.String != "project-1" || !manifestDoc.Valid || manifestDoc.String != "doc-1" || !manifestHead.Valid || manifestHead.String != "commit-1" || !manifestSchema.Valid || manifestSchema.String != "gov-v1" || manifestBody != `{"legacy":true}` || !manifestUpdated.Valid || manifestUpdated.Int64 != 123456 {
		t.Fatalf("manifest changed: tenant=%q key=%q", manifestTenant, manifestKey)
	}

	var feedbackTenant, feedbackScope, feedbackKey string
	var feedbackSeq int64
	if err := target.RO().QueryRow(`SELECT tenant_id, scope, key, seq FROM feedback_idempotency WHERE scope=? AND key=?`, "project:legacy", "feedback-1").Scan(&feedbackTenant, &feedbackScope, &feedbackKey, &feedbackSeq); err != nil {
		t.Fatalf("read migrated feedback: %v", err)
	}
	if feedbackTenant != "internal" || feedbackScope != "project:legacy" || feedbackKey != "feedback-1" || feedbackSeq != 99 {
		t.Fatalf("feedback changed: %q %q %q %d", feedbackTenant, feedbackScope, feedbackKey, feedbackSeq)
	}

	rows, err := target.RO().Query(`SELECT tenant_id, seq, wall_ts, actor, payload, prev_hash, hash FROM events WHERE tenant_id=? ORDER BY seq`, "internal")
	if err != nil {
		t.Fatalf("query events: %v", err)
	}
	type eventRow struct {
		tenantID string
		seq      int64
		wallTS   int64
		actor    string
		payload  []byte
		prevHash string
		hash     string
	}
	var events []eventRow
	for rows.Next() {
		var event eventRow
		if err := rows.Scan(&event.tenantID, &event.seq, &event.wallTS, &event.actor, &event.payload, &event.prevHash, &event.hash); err != nil {
			_ = rows.Close()
			t.Fatalf("scan event: %v", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		t.Fatalf("event rows: %v", err)
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("close event rows: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("event count = %d, want 2 (migration must not append events)", len(events))
	}
	if events[0].seq != 1 || events[0].wallTS != 1000 || events[0].actor != "legacy-actor" || string(events[0].payload) != "payload-one" || events[0].prevHash != "" || events[0].hash != eventHash([]byte("payload-one"), "") {
		t.Fatalf("first event changed: %+v", events[0])
	}
	if events[1].seq != 2 || events[1].wallTS != 2000 || events[1].actor != "legacy-actor-2" || string(events[1].payload) != "payload-two" || events[1].prevHash != events[0].hash || events[1].hash != eventHash([]byte("payload-two"), events[0].hash) {
		t.Fatalf("second event changed: %+v", events[1])
	}
	if err := store.VerifyChain(ctx, target, "internal"); err != nil {
		t.Fatalf("VerifyChain internal: %v", err)
	}

	verify, err := Verify(ctx, options)
	if err != nil {
		t.Fatalf("Verify: %v\nreport: %+v", err, verify)
	}
	if !verify.OK || verify.EventChain == nil || !verify.EventChain.Verified || verify.EventChain.EventCount != 2 {
		t.Fatalf("Verify report = %+v", verify)
	}
	for _, table := range verify.Tables {
		if !table.Matched || table.Status != statusCompleted {
			t.Fatalf("Verify table = %+v", table)
		}
	}
}

func TestBackfillIdempotentAndStatusReadOnly(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BatchSize: 1, BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatalf("Expand: %v", err)
	}
	first, err := Backfill(ctx, options)
	if err != nil {
		t.Fatalf("first Backfill: %v", err)
	}
	second, err := Backfill(ctx, options)
	if err != nil {
		t.Fatalf("second Backfill: %v", err)
	}
	if !second.OK {
		t.Fatalf("second Backfill report = %+v", second)
	}
	for index := range first.Tables {
		if first.Tables[index].Checksum != second.Tables[index].Checksum || first.Tables[index].TargetCount != second.Tables[index].TargetCount {
			t.Fatalf("idempotent backfill changed table %s: first=%+v second=%+v", first.Tables[index].Table, first.Tables[index], second.Tables[index])
		}
		if second.Tables[index].Batches != 0 {
			t.Fatalf("completed table %s was recopied: %+v", second.Tables[index].Table, second.Tables[index])
		}
	}

	before := fileChecksum(t, targetPath)
	status, err := Status(ctx, Options{TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.OK || !status.Initialized || len(status.States) == 0 {
		t.Fatalf("Status report = %+v", status)
	}
	foundCheckpoint := false
	for _, state := range status.States {
		if state.Stage == "backfill" && state.BatchID == "entries:checkpoint" {
			foundCheckpoint = true
			if state.Status != statusCompleted || state.RowsDone != 3 || state.LastCursor == "" || state.Checksum == "" {
				t.Fatalf("entries checkpoint = %+v", state)
			}
		}
	}
	if !foundCheckpoint {
		t.Fatal("Status did not include entries checkpoint")
	}
	if after := fileChecksum(t, targetPath); after != before {
		t.Fatalf("Status modified target database: %s -> %s", before, after)
	}
}

func TestBackfillResumesAfterFailedBatch(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BatchSize: 1, BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatalf("Expand: %v", err)
	}
	target, err := store.OpenRW(targetPath, 5000)
	if err != nil {
		t.Fatalf("open target: %v", err)
	}
	if _, err := target.RW().Exec(`INSERT INTO entries
		(id, tenant_id, content_hash, path, section, block_idx, text, scope, project_id, status, source_type, source_file_hash, version, supersedes_id, source_ref, created_seq, updated_seq)
		VALUES('e_legacy_beta', 'internal', 'conflicting-hash', 'conflict.md', '', 0, 'must not be overwritten', 'project:legacy', 'project-1', 'active', '', '', 1, '', 'conflict.md#~0', 0, 0)`); err != nil {
		_ = target.Close()
		t.Fatalf("insert conflicting target row: %v", err)
	}
	if err := target.Close(); err != nil {
		t.Fatalf("close target: %v", err)
	}

	failed, err := Backfill(ctx, options)
	if err == nil || !strings.Contains(err.Error(), "existing target row differs") {
		t.Fatalf("Backfill error = %v, want conflicting row failure; report=%+v", err, failed)
	}
	if len(failed.Tables) == 0 || failed.Tables[0].Status != statusFailed {
		t.Fatalf("failed report = %+v", failed)
	}
	checkpoint := readState(t, targetPath, "backfill", "entries:checkpoint")
	if checkpoint.Status != statusFailed || checkpoint.RowsDone != 1 || checkpoint.LastCursor != "1" {
		t.Fatalf("checkpoint after failed batch = %+v", checkpoint)
	}

	target, err = store.OpenRW(targetPath, 5000)
	if err != nil {
		t.Fatalf("reopen target: %v", err)
	}
	if _, err := target.RW().Exec(`DELETE FROM entries WHERE id='e_legacy_beta' AND tenant_id='internal'`); err != nil {
		_ = target.Close()
		t.Fatalf("remove conflicting row: %v", err)
	}
	if err := target.Close(); err != nil {
		t.Fatalf("close target: %v", err)
	}

	resumed, err := Backfill(ctx, options)
	if err != nil {
		t.Fatalf("resumed Backfill: %v\nreport=%+v", err, resumed)
	}
	if !resumed.OK || resumed.Tables[0].RowsDone != 3 || resumed.Tables[0].Batches != 2 {
		t.Fatalf("resumed entries report = %+v", resumed.Tables[0])
	}
	checkpoint = readState(t, targetPath, "backfill", "entries:checkpoint")
	if checkpoint.Status != statusCompleted || checkpoint.RowsDone != 3 || checkpoint.LastCursor != "3" {
		t.Fatalf("checkpoint after resume = %+v", checkpoint)
	}
	for _, batchID := range []string{"entries:rowid:1", "entries:rowid:2", "entries:rowid:3"} {
		state := readState(t, targetPath, "backfill", batchID)
		if state.Status != statusCompleted {
			t.Fatalf("batch %s = %+v", batchID, state)
		}
	}
}

func TestBackfillFailsOnCountOrChecksumMismatch(t *testing.T) {
	t.Run("extra target row fails count and checksum", func(t *testing.T) {
		ctx := context.Background()
		sourcePath := newLegacyDatabase(t, legacyOptions{})
		targetPath := filepath.Join(t.TempDir(), "target.db")
		options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000}
		if _, err := Expand(ctx, options); err != nil {
			t.Fatalf("Expand: %v", err)
		}
		target, err := store.OpenRW(targetPath, 5000)
		if err != nil {
			t.Fatalf("open target: %v", err)
		}
		if _, err := target.RW().Exec(`INSERT INTO entries
			(id, tenant_id, content_hash, path, text, scope, status, source_ref)
			VALUES('e_extra', 'internal', 'extra-hash', 'extra.md', 'extra', 'project:legacy', 'active', 'extra.md#~0')`); err != nil {
			_ = target.Close()
			t.Fatalf("insert extra row: %v", err)
		}
		if err := target.Close(); err != nil {
			t.Fatalf("close target: %v", err)
		}
		report, err := Backfill(ctx, options)
		if err == nil || !strings.Contains(err.Error(), "source/target mismatch for entries") {
			t.Fatalf("Backfill error = %v, report=%+v", err, report)
		}
		if len(report.Tables) == 0 || report.Tables[0].SourceCount == report.Tables[0].TargetCount || report.Tables[0].SourceChecksum == report.Tables[0].TargetChecksum {
			t.Fatalf("mismatch report = %+v", report.Tables)
		}
	})

	t.Run("verify detects same-count value change", func(t *testing.T) {
		ctx := context.Background()
		sourcePath := newLegacyDatabase(t, legacyOptions{})
		targetPath := filepath.Join(t.TempDir(), "target.db")
		options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000}
		if _, err := Expand(ctx, options); err != nil {
			t.Fatalf("Expand: %v", err)
		}
		if _, err := Backfill(ctx, options); err != nil {
			t.Fatalf("Backfill: %v", err)
		}
		target, err := store.OpenRW(targetPath, 5000)
		if err != nil {
			t.Fatalf("open target: %v", err)
		}
		if _, err := target.RW().Exec(`UPDATE entries SET text='tampered' WHERE id='e_legacy_alpha'`); err != nil {
			_ = target.Close()
			t.Fatalf("tamper entry: %v", err)
		}
		if err := target.Close(); err != nil {
			t.Fatalf("close target: %v", err)
		}
		report, err := Verify(ctx, options)
		if err == nil || !strings.Contains(err.Error(), "source/target mismatch for entries") {
			t.Fatalf("Verify error = %v, report=%+v", err, report)
		}
		if report.Tables[0].SourceCount != report.Tables[0].TargetCount || report.Tables[0].SourceChecksum == report.Tables[0].TargetChecksum {
			t.Fatalf("same-count checksum mismatch not reported: %+v", report.Tables[0])
		}
		if report.EventChain == nil || !report.EventChain.Verified {
			t.Fatalf("event chain should still be verified: %+v", report.EventChain)
		}
	})

	t.Run("verify detects row count change", func(t *testing.T) {
		ctx := context.Background()
		sourcePath := newLegacyDatabase(t, legacyOptions{})
		targetPath := filepath.Join(t.TempDir(), "target.db")
		options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000}
		if _, err := Expand(ctx, options); err != nil {
			t.Fatalf("Expand: %v", err)
		}
		if _, err := Backfill(ctx, options); err != nil {
			t.Fatalf("Backfill: %v", err)
		}
		target, err := store.OpenRW(targetPath, 5000)
		if err != nil {
			t.Fatalf("open target: %v", err)
		}
		if _, err := target.RW().Exec(`DELETE FROM chunks WHERE chunk_id='c_legacy_alpha'`); err != nil {
			_ = target.Close()
			t.Fatalf("delete chunk: %v", err)
		}
		if err := target.Close(); err != nil {
			t.Fatalf("close target: %v", err)
		}
		report, err := Verify(ctx, options)
		if err == nil {
			t.Fatalf("Verify accepted missing chunk: %+v", report)
		}
		for _, table := range report.Tables {
			if table.Table == "chunks" && (table.Status != statusFailed || table.SourceCount == table.TargetCount) {
				t.Fatalf("chunks mismatch = %+v", table)
			}
		}
	})
}

func TestMissingSourceTablesAreSkippedAndRecorded(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{omitLegacyTables: true})
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatalf("Expand: %v", err)
	}
	report, err := Backfill(ctx, options)
	if err != nil {
		t.Fatalf("Backfill: %v\nreport=%+v", err, report)
	}
	if !report.OK {
		t.Fatalf("Backfill report = %+v", report)
	}
	for _, table := range report.Tables {
		if table.Table == "gov_manifest" || table.Table == "feedback_idempotency" {
			if table.SourceExists || table.Status != statusSkipped || table.TargetCount != 0 {
				t.Fatalf("missing table report = %+v", table)
			}
			state := readState(t, targetPath, "backfill", table.Table+":checkpoint")
			if state.Status != statusSkipped || state.RowsDone != 0 {
				t.Fatalf("missing table state = %+v", state)
			}
		}
	}
	verify, err := Verify(ctx, options)
	if err != nil {
		t.Fatalf("Verify: %v\nreport=%+v", err, verify)
	}
	if !verify.OK || verify.EventChain == nil || !verify.EventChain.Verified {
		t.Fatalf("Verify report = %+v", verify)
	}
}

func TestVerifyReportsTamperedEventChain(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if _, err := Backfill(ctx, options); err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	target, err := store.OpenRW(targetPath, 5000)
	if err != nil {
		t.Fatalf("open target: %v", err)
	}
	if _, err := target.RW().Exec(`UPDATE events SET payload='tampered' WHERE tenant_id='internal' AND seq=2`); err != nil {
		_ = target.Close()
		t.Fatalf("tamper event: %v", err)
	}
	if err := target.Close(); err != nil {
		t.Fatalf("close target: %v", err)
	}
	report, err := Verify(ctx, options)
	if err == nil {
		t.Fatalf("Verify accepted tampered chain: %+v", report)
	}
	if report.EventChain == nil || report.EventChain.Verified || !strings.Contains(report.EventChain.Error, "hash mismatch") {
		t.Fatalf("event chain report = %+v", report.EventChain)
	}
}

func TestNewTenantV2IDsCoexistWithInternalLegacyIDs(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatalf("Expand: %v", err)
	}

	const text = "legacy\x00text α"
	contentHash := tenant.ContentHash("tenant-b", "project:legacy", "project-1", "docs/历史.md", "构建~节", 2, text)
	entryID := tenant.EntryID(contentHash)
	chunkID := tenant.ChunkID(entryID)
	if entryID == "e_legacy_alpha" || chunkID == "c_legacy_alpha" {
		t.Fatal("test fixture produced colliding v1/v2 IDs")
	}
	target, err := store.OpenRW(targetPath, 5000)
	if err != nil {
		t.Fatalf("open target: %v", err)
	}
	if _, err := target.RW().Exec(`INSERT INTO entries
		(id, tenant_id, content_hash, path, section, block_idx, text, scope, project_id, status, source_ref)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, entryID, "tenant-b", contentHash, "docs/历史.md", "构建~节", 2, text, "project:legacy", "project-1", "active", "docs/历史.md#构建~节~2"); err != nil {
		_ = target.Close()
		t.Fatalf("insert tenant-b entry: %v", err)
	}
	if _, err := target.RW().Exec(`INSERT INTO chunks(chunk_id, tenant_id, text, entry_ids, project_id, scope, status) VALUES(?,?,?,?,?,?,?)`,
		chunkID, "tenant-b", text, entryID, "project-1", "project:legacy", "active"); err != nil {
		_ = target.Close()
		t.Fatalf("insert tenant-b chunk: %v", err)
	}
	if _, err := target.RW().Exec(`INSERT INTO vectors(chunk_id, tenant_id, embedding, dim) VALUES(?,?,?,?)`, chunkID, "tenant-b", []byte{9, 8, 7}, 3); err != nil {
		_ = target.Close()
		t.Fatalf("insert tenant-b vector: %v", err)
	}
	if err := target.Close(); err != nil {
		t.Fatalf("close target: %v", err)
	}

	if _, err := Backfill(ctx, options); err != nil {
		t.Fatalf("Backfill internal: %v", err)
	}
	target, err = store.OpenRO(targetPath, 5000)
	if err != nil {
		t.Fatalf("reopen target: %v", err)
	}
	defer func() { _ = target.Close() }()
	var internalID, internalHash, tenantBID, tenantBHash string
	if err := target.RO().QueryRow(`SELECT id, content_hash FROM entries WHERE tenant_id='internal' AND text=?`, text).Scan(&internalID, &internalHash); err != nil {
		t.Fatalf("read internal entry: %v", err)
	}
	if err := target.RO().QueryRow(`SELECT id, content_hash FROM entries WHERE tenant_id='tenant-b' AND text=?`, text).Scan(&tenantBID, &tenantBHash); err != nil {
		t.Fatalf("read tenant-b entry: %v", err)
	}
	if internalID != "e_legacy_alpha" || internalHash != "historical-hash-alpha" || tenantBID != entryID || tenantBHash != contentHash || internalID == tenantBID {
		t.Fatalf("tenant IDs not isolated: internal=%s/%s tenant-b=%s/%s", internalID, internalHash, tenantBID, tenantBHash)
	}
	var internalVectors, tenantBVectors int
	if err := target.RO().QueryRow(`SELECT COUNT(*) FROM vectors WHERE tenant_id='internal'`).Scan(&internalVectors); err != nil {
		t.Fatalf("count internal vectors: %v", err)
	}
	if err := target.RO().QueryRow(`SELECT COUNT(*) FROM vectors WHERE tenant_id='tenant-b'`).Scan(&tenantBVectors); err != nil {
		t.Fatalf("count tenant-b vectors: %v", err)
	}
	if internalVectors != 1 || tenantBVectors != 1 {
		t.Fatalf("vector isolation failed: internal=%d tenant-b=%d", internalVectors, tenantBVectors)
	}
	if err := store.VerifyChain(ctx, target, "internal"); err != nil {
		t.Fatalf("internal chain: %v", err)
	}
	if err := store.VerifyChain(ctx, target, "tenant-b"); err != nil {
		t.Fatalf("tenant-b chain: %v", err)
	}
}

func TestOptionalLegacyColumnsReceiveSchemaDefaults(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{omitOptionalColumns: true})
	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if _, err := Backfill(ctx, options); err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	target, err := store.OpenRO(targetPath, 5000)
	if err != nil {
		t.Fatalf("open target: %v", err)
	}
	defer func() { _ = target.Close() }()
	var quotePrefix, quoteSuffix string
	if err := target.RO().QueryRow(`SELECT quote_prefix, quote_suffix FROM entries WHERE id='e_legacy_alpha'`).Scan(&quotePrefix, &quoteSuffix); err != nil {
		t.Fatalf("read quote defaults: %v", err)
	}
	if quotePrefix != "" || quoteSuffix != "" {
		t.Fatalf("quote defaults = %q, %q", quotePrefix, quoteSuffix)
	}
	var createdSeq int64
	if err := target.RO().QueryRow(`SELECT created_seq FROM relations WHERE from_id='e_legacy_beta'`).Scan(&createdSeq); err != nil {
		t.Fatalf("read relation default: %v", err)
	}
	if createdSeq != 0 {
		t.Fatalf("relation created_seq = %d, want 0", createdSeq)
	}
}

func TestConcurrentBackfillFailsClosedAndConverges(t *testing.T) {
	ctx := context.Background()
	sourcePath := newLegacyDatabase(t, legacyOptions{})
	source, err := sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatalf("open source for bulk fixture: %v", err)
	}
	tx, err := source.Begin()
	if err != nil {
		_ = source.Close()
		t.Fatalf("begin source fixture: %v", err)
	}
	for index := 0; index < 50; index++ {
		if _, err := tx.Exec(`INSERT INTO entries(id, content_hash, path, text, scope, status) VALUES(?,?,?,?,?,?)`,
			fmt.Sprintf("e_bulk_%03d", index), fmt.Sprintf("bulk-hash-%03d", index), fmt.Sprintf("bulk/%03d.md", index), fmt.Sprintf("bulk text %d", index), "project:legacy", "active"); err != nil {
			_ = tx.Rollback()
			_ = source.Close()
			t.Fatalf("insert bulk entry %d: %v", index, err)
		}
	}
	if err := tx.Commit(); err != nil {
		_ = source.Close()
		t.Fatalf("commit source fixture: %v", err)
	}
	if err := source.Close(); err != nil {
		t.Fatalf("close source fixture: %v", err)
	}

	targetPath := filepath.Join(t.TempDir(), "target.db")
	options := Options{SourcePath: sourcePath, TargetPath: targetPath, TenantID: "internal", Actor: "migration-test", BatchSize: 1, BusyTimeoutMS: 5000}
	if _, err := Expand(ctx, options); err != nil {
		t.Fatalf("Expand: %v", err)
	}
	start := make(chan struct{})
	errorsCh := make(chan error, 2)
	var workers sync.WaitGroup
	for index := 0; index < 2; index++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			_, err := Backfill(ctx, options)
			errorsCh <- err
		}()
	}
	close(start)
	workers.Wait()
	close(errorsCh)
	for err := range errorsCh {
		if err != nil {
			t.Logf("concurrent backfill failed closed: %v", err)
		}
	}

	converged, err := Backfill(ctx, options)
	if err != nil {
		t.Fatalf("converging Backfill: %v\nreport=%+v", err, converged)
	}
	if !converged.OK {
		t.Fatalf("converging report = %+v", converged)
	}
	verified, err := Verify(ctx, options)
	if err != nil {
		t.Fatalf("Verify after concurrent backfill: %v\nreport=%+v", err, verified)
	}
	target, err := store.OpenRO(targetPath, 5000)
	if err != nil {
		t.Fatalf("open target: %v", err)
	}
	defer func() { _ = target.Close() }()
	var count int64
	if err := target.RO().QueryRow(`SELECT COUNT(*) FROM entries WHERE tenant_id='internal'`).Scan(&count); err != nil {
		t.Fatalf("count entries: %v", err)
	}
	if count != 53 {
		t.Fatalf("entry count = %d, want 53", count)
	}
	if err := store.VerifyChain(ctx, target, store.OpsTenantID); err != nil {
		t.Fatalf("concurrent ops audit chain: %v", err)
	}
	if err := store.VerifyChain(ctx, target, "internal"); err != nil {
		t.Fatalf("concurrent internal chain: %v", err)
	}
}

type legacyOptions struct {
	omitLegacyTables    bool
	omitOptionalColumns bool
}

func newLegacyDatabase(t *testing.T, options legacyOptions) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy.db")
	database, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open legacy database: %v", err)
	}
	defer func() { _ = database.Close() }()
	if _, err := database.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatalf("set legacy journal mode: %v", err)
	}
	quoteColumns := ""
	if !options.omitOptionalColumns {
		quoteColumns = "  quote_prefix TEXT NOT NULL DEFAULT '',\n  quote_suffix TEXT NOT NULL DEFAULT '',\n"
	}
	relationSeqColumns := ""
	relationSeqValues := ""
	if !options.omitOptionalColumns {
		relationSeqColumns = ", created_seq INTEGER NOT NULL DEFAULT 0"
		relationSeqValues = ", created_seq"
	}
	_, err = database.Exec(fmt.Sprintf(`
CREATE TABLE entries(
  id TEXT PRIMARY KEY,
  content_hash TEXT NOT NULL,
  path TEXT NOT NULL,
  section TEXT NOT NULL DEFAULT '',
  block_idx INTEGER NOT NULL DEFAULT 0,
%s  text TEXT NOT NULL,
  scope TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  source_type TEXT NOT NULL DEFAULT '',
  source_file_hash TEXT NOT NULL DEFAULT '',
  version INTEGER NOT NULL DEFAULT 1,
  supersedes_id TEXT NOT NULL DEFAULT '',
  created_seq INTEGER NOT NULL DEFAULT 0,
  updated_seq INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE chunks(
  chunk_id TEXT PRIMARY KEY,
  text TEXT NOT NULL,
  entry_ids TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  scope TEXT NOT NULL,
  status TEXT NOT NULL
);
CREATE TABLE vectors(
  chunk_id TEXT PRIMARY KEY,
  embedding BLOB NOT NULL,
  dim INTEGER NOT NULL
);
CREATE TABLE relations(
  from_id TEXT NOT NULL,
  relation TEXT NOT NULL,
  to_id TEXT NOT NULL%s,
  PRIMARY KEY(from_id, relation, to_id)
);
CREATE TABLE events(
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  wall_ts INTEGER NOT NULL,
  actor TEXT NOT NULL,
  payload TEXT NOT NULL,
  prev_hash TEXT NOT NULL,
  hash TEXT NOT NULL
);
CREATE TABLE projects(
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL DEFAULT '',
  scope TEXT NOT NULL DEFAULT ''
);
CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT NOT NULL);
`, quoteColumns, relationSeqColumns))
	if err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}
	if !options.omitLegacyTables {
		if _, err := database.Exec(`
CREATE TABLE gov_manifest(
  manifest_key TEXT PRIMARY KEY,
  project_id TEXT,
  doc_id TEXT,
  head_commit TEXT,
  schema_version TEXT,
  body TEXT,
  updated_at INTEGER
);
CREATE TABLE feedback_idempotency(
  scope TEXT NOT NULL,
  key TEXT NOT NULL,
  seq INTEGER NOT NULL,
  PRIMARY KEY(scope, key)
);`); err != nil {
			t.Fatalf("create legacy governance schema: %v", err)
		}
	}

	entryInsert := `INSERT INTO entries(id, content_hash, path, section, block_idx, text, scope, project_id, status, source_type, source_file_hash, version, supersedes_id, created_seq, updated_seq) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	if !options.omitOptionalColumns {
		entryInsert = `INSERT INTO entries(id, content_hash, path, section, block_idx, quote_prefix, quote_suffix, text, scope, project_id, status, source_type, source_file_hash, version, supersedes_id, created_seq, updated_seq) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	}
	if _, err := database.Exec(entryInsert, legacyEntryArguments(options,
		"e_legacy_alpha", "historical-hash-alpha", "docs/历史.md", "构建~节", 2, "「前缀」", "」后缀",
		"legacy\x00text α", "project:legacy", "project-1", "active", "formal", "file-hash-1", 7, "e_legacy_previous", 41, 53)...); err != nil {
		t.Fatalf("insert legacy alpha: %v", err)
	}
	if _, err := database.Exec(entryInsert, legacyEntryArguments(options,
		"e_legacy_beta", "historical-hash-beta", "docs/beta.md", "", 0, "", "",
		"beta text", "project:legacy", "project-1", "active", "meeting", "file-hash-2", 1, "", 54, 54)...); err != nil {
		t.Fatalf("insert legacy beta: %v", err)
	}
	if _, err := database.Exec(entryInsert, legacyEntryArguments(options,
		"e_legacy_alias", "historical-hash-alias", "docs/beta.md", "alias", 1, "", "",
		"beta alias", "project:legacy", "project-1", "superseded", "meeting", "file-hash-2", 1, "e_legacy_beta", 55, 55)...); err != nil {
		t.Fatalf("insert legacy alias: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO chunks(chunk_id, text, entry_ids, project_id, scope, status) VALUES(?,?,?,?,?,?)`,
		"c_legacy_alpha", "chunk α", `["e_legacy_alpha","e_legacy_alias"]`, "project-1", "project:legacy", "active"); err != nil {
		t.Fatalf("insert legacy chunk: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO vectors(chunk_id, embedding, dim) VALUES(?,?,?)`, "c_legacy_alpha", []byte{0, 1, 2, 255}, 4); err != nil {
		t.Fatalf("insert legacy vector: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO relations(from_id, relation, to_id`+relationSeqValues+`) VALUES(?,?,?`+relationSeqPlaceholders(options)+`)`,
		relationArguments(options)...); err != nil {
		t.Fatalf("insert legacy relation: %v", err)
	}
	firstHash := eventHash([]byte("payload-one"), "")
	secondHash := eventHash([]byte("payload-two"), firstHash)
	if _, err := database.Exec(`INSERT INTO events(seq, wall_ts, actor, payload, prev_hash, hash) VALUES(?,?,?,?,?,?)`,
		1, 1000, "legacy-actor", "payload-one", "", firstHash); err != nil {
		t.Fatalf("insert first legacy event: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO events(seq, wall_ts, actor, payload, prev_hash, hash) VALUES(?,?,?,?,?,?)`,
		2, 2000, "legacy-actor-2", []byte("payload-two"), firstHash, secondHash); err != nil {
		t.Fatalf("insert second legacy event: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO projects(id, name, scope) VALUES(?,?,?)`, "project-1", "Legacy 项目", "project:legacy"); err != nil {
		t.Fatalf("insert legacy project: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO meta(key, value) VALUES('schema_version', 'legacy-v1')`); err != nil {
		t.Fatalf("insert meta: %v", err)
	}
	if !options.omitLegacyTables {
		if _, err := database.Exec(`INSERT INTO gov_manifest(manifest_key, project_id, doc_id, head_commit, schema_version, body, updated_at) VALUES(?,?,?,?,?,?,?)`,
			"manifest-1", "project-1", "doc-1", "commit-1", "gov-v1", `{"legacy":true}`, 123456); err != nil {
			t.Fatalf("insert legacy manifest: %v", err)
		}
		if _, err := database.Exec(`INSERT INTO feedback_idempotency(scope, key, seq) VALUES(?,?,?)`, "project:legacy", "feedback-1", 99); err != nil {
			t.Fatalf("insert legacy feedback: %v", err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatalf("close legacy database: %v", err)
	}
	return path
}

func legacyEntryArguments(options legacyOptions, id, contentHash, path, section string, blockIdx int64, quotePrefix, quoteSuffix, text, scope, projectID, status, sourceType, sourceFileHash string, version int64, supersedesID string, createdSeq, updatedSeq int64) []any {
	args := []any{id, contentHash, path, section, blockIdx}
	if !options.omitOptionalColumns {
		args = append(args, quotePrefix, quoteSuffix)
	}
	return append(args, text, scope, projectID, status, sourceType, sourceFileHash, version, supersedesID, createdSeq, updatedSeq)
}

func relationSeqPlaceholders(options legacyOptions) string {
	if options.omitOptionalColumns {
		return ""
	}
	return ",?"
}

func relationArguments(options legacyOptions) []any {
	args := []any{"e_legacy_beta", "alias", "e_legacy_alpha"}
	if !options.omitOptionalColumns {
		args = append(args, int64(77))
	}
	return args
}

func eventHash(payload []byte, prevHash string) string {
	digest := sha256.New()
	_, _ = digest.Write(payload)
	_, _ = digest.Write([]byte{0x1f})
	_, _ = digest.Write([]byte(prevHash))
	return hex.EncodeToString(digest.Sum(nil))
}

func fileChecksum(t *testing.T, path string) string {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read file %s: %v", path, err)
	}
	digest := sha256.Sum256(contents)
	return hex.EncodeToString(digest[:])
}

func readState(t *testing.T, targetPath, stage, batchID string) StateRecord {
	t.Helper()
	database, err := store.OpenRO(targetPath, 5000)
	if err != nil {
		t.Fatalf("open target for state: %v", err)
	}
	defer func() { _ = database.Close() }()
	var state StateRecord
	if err := database.RO().QueryRow(`SELECT id, stage, tenant_id, project_id, scope, batch_id, last_cursor,
		rows_done, checksum, status, error, started_at, updated_at
		FROM migration_state WHERE stage=? AND tenant_id='internal' AND batch_id=?`, stage, batchID).Scan(
		&state.ID, &state.Stage, &state.TenantID, &state.ProjectID, &state.Scope, &state.BatchID,
		&state.LastCursor, &state.RowsDone, &state.Checksum, &state.Status, &state.Error, &state.StartedAt, &state.UpdatedAt); err != nil {
		t.Fatalf("read state %s/%s: %v", stage, batchID, err)
	}
	return state
}
