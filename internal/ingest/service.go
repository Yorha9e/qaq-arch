package ingest

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/jmoiron/sqlx"
)

// Result 是一次 ingest 提交后的可审计结果。
type Result struct {
	EntryIDs     []string
	ChunkCount   int
	FactSeq      int64
	IndexVersion string
	Idempotent   bool
}

// Service 执行 Markdown normalize、embedding 与事实事务写入。
type Service struct {
	db           *store.DB
	embedder     embed.Embedder
	indexVersion string
}

// NewService 创建 ingest 服务；indexVersion 非空时作为本次发布的固定版本。
func NewService(db *store.DB, embedder embed.Embedder, indexVersion string) *Service {
	return &Service{db: db, embedder: embedder, indexVersion: strings.TrimSpace(indexVersion)}
}

type ingestPayload struct {
	SchemaVersion string         `json:"schema_version"`
	Path          string         `json:"path"`
	Format        string         `json:"format"`
	Content       string         `json:"content"`
	Scope         string         `json:"scope"`
	ProjectID     string         `json:"project_id"`
	SourceType    string         `json:"source_type"`
	SourceRef     string         `json:"source_ref"`
	Ingest        *ingestPayload `json:"ingest"`
}

type ingestEvent struct {
	Op           string             `json:"op"`
	Path         string             `json:"path"`
	Format       string             `json:"format"`
	Scope        string             `json:"scope"`
	ProjectID    string             `json:"project_id"`
	TenantID     string             `json:"tenant_id"`
	Status       string             `json:"status"`
	Version      int64              `json:"version"`
	SourceType   string             `json:"source_type"`
	AliasOf      string             `json:"alias_of"`
	ConflictWith []string           `json:"conflict_with"`
	EntryIDs     []string           `json:"entry_ids"`
	ChunkCount   int                `json:"chunk_count"`
	Entries      []ingestEventEntry `json:"entries"`
}

type ingestEventEntry struct {
	EntryID      string   `json:"entry_id"`
	Status       string   `json:"status"`
	Version      int64    `json:"version"`
	SourceType   string   `json:"source_type"`
	AliasOf      string   `json:"alias_of"`
	ConflictWith []string `json:"conflict_with"`
}

// HandleIngest 规范化并嵌入文档，然后在同一写事务内写事实与事件。
func (s *Service) HandleIngest(ctx context.Context, job jobs.Job) (Result, error) {
	if s == nil || s.db == nil || s.embedder == nil {
		return Result{}, apierr.New(apierr.CodeWorkerUnavailable, "ingest service is not configured")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, apierr.FromError(err, job.RequestID)
	}
	if job.JobType != "" && job.JobType != jobs.JobTypeIngest {
		return Result{}, apierr.New(apierr.CodeBadRequest, "job type must be ingest")
	}
	if job.TenantID == "" || job.Actor == "" {
		return Result{}, apierr.New(apierr.CodeBadRequest, "job tenant_id and actor are required")
	}
	payload, err := decodeIngestPayload(job.Payload)
	if err != nil {
		return Result{}, err
	}
	if payload.Path == "" {
		return Result{}, apierr.New(apierr.CodeBadRequest, "ingest path is required")
	}
	format := strings.ToLower(strings.TrimSpace(payload.Format))
	if format == "" {
		format = "md"
	}
	if format != "md" && format != "markdown" {
		return Result{}, apierr.New(apierr.CodeUnsupportedFormat, "only Markdown ingest is supported")
	}
	projectID := job.ProjectID
	if payload.ProjectID != "" {
		if projectID != "" && payload.ProjectID != projectID {
			return Result{}, apierr.New(apierr.CodeBadRequest, "payload project_id does not match job project_id")
		}
		projectID = payload.ProjectID
	}
	scope := strings.TrimSpace(payload.Scope)
	if scope == "" {
		if projectID != "" {
			scope = "project:" + projectID
		} else {
			scope = "global"
		}
	}
	requestedSourceType := strings.TrimSpace(payload.SourceType)
	entries, err := NormalizeMarkdown(payload.Path, payload.Content, scope, projectID, job.TenantID, requestedSourceType)
	if err != nil {
		return Result{}, apierr.New(apierr.CodeBadRequest, err.Error())
	}
	sourceType := requestedSourceType
	if sourceType == "" {
		sourceType = "formal"
	}
	if len(entries) > 0 {
		sourceType = entries[0].SourceType
	}
	texts := make([]string, len(entries))
	for i := range entries {
		texts[i] = entries[i].Text
	}
	var vectors [][]float32
	if len(texts) > 0 {
		vectors, err = s.embedder.EmbedBatch(ctx, texts)
		if err != nil {
			return Result{}, mapEmbeddingError(err, job.RequestID)
		}
		if len(vectors) != len(entries) {
			return Result{}, apierr.New(apierr.CodeEmbeddingUnavailable, "embedding provider returned an unexpected batch size")
		}
		dimension := s.embedder.Dimension()
		if dimension <= 0 {
			return Result{}, apierr.New(apierr.CodeEmbeddingUnavailable, "embedding provider has an invalid dimension")
		}
		for i, vec := range vectors {
			if len(vec) != dimension {
				return Result{}, apierr.New(apierr.CodeEmbeddingUnavailable, fmt.Sprintf("embedding dimension %d does not match %d for entry %s", len(vec), dimension, entries[i].ID))
			}
		}
	}

	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return Result{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	defer func() { _ = tx.Rollback() }()
	entryIDs, existing, allExist, err := resolveExistingEntries(ctx, tx, job.TenantID, entries)
	if err != nil {
		return Result{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	if err := validateIngestWrite(ctx, tx, job.TenantID, projectID, scope, payload.Path, entries, existing, job.ExpectedEntryVersion); err != nil {
		return Result{}, mapIngestWriteError(err)
	}
	unchanged, err := documentUnchanged(ctx, tx, job.TenantID, projectID, scope, payload.Path, entries)
	if err != nil {
		return Result{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	if allExist && unchanged {
		var factSeq int64
		if err := tx.GetContext(ctx, &factSeq, `SELECT COALESCE(MAX(created_seq), 0) FROM entries WHERE tenant_id = ?`, job.TenantID); err != nil {
			return Result{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
		}
		if err := tx.Commit(); err != nil {
			return Result{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
		}
		indexVersion := s.indexVersion
		if indexVersion == "" {
			indexVersion = fmt.Sprintf("idx-%d", factSeq)
		}
		return Result{EntryIDs: entryIDs, ChunkCount: len(entries), FactSeq: factSeq, IndexVersion: indexVersion, Idempotent: true}, nil
	}
	plan, err := planIngestEntries(ctx, tx, job.TenantID, projectID, scope, payload.Path, entries, existing)
	if err != nil {
		return Result{}, mapIngestWriteError(err)
	}
	eventPayload, err := json.Marshal(buildIngestEvent(format, payload.Path, scope, projectID, job.TenantID, sourceType, entryIDs, entries))
	if err != nil {
		return Result{}, apierr.New(apierr.CodeInternal, err.Error())
	}
	event, err := store.AppendEventTx(ctx, tx, job.TenantID, job.Actor, eventPayload)
	if err != nil {
		return Result{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	if job.ID != "" {
		if _, err := store.AppendOutboxTx(ctx, tx, job.TenantID, job.ID, "ingest", eventPayload); err != nil {
			return Result{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
		}
	}
	if err := applyIngestPlan(ctx, tx, job.TenantID, entries, vectors, plan, event.Seq); err != nil {
		return Result{}, mapIngestWriteError(err)
	}
	if err := tx.Commit(); err != nil {
		return Result{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	indexVersion := s.indexVersion
	if indexVersion == "" {
		indexVersion = fmt.Sprintf("idx-%d", event.Seq)
	}
	return Result{EntryIDs: entryIDs, ChunkCount: len(entries), FactSeq: event.Seq, IndexVersion: indexVersion}, nil
}

func resolveExistingEntries(ctx context.Context, tx *sqlx.Tx, tenantID string, entries []Entry) ([]string, map[string]existingEntry, bool, error) {
	ids := make([]string, len(entries))
	existingByID := make(map[string]existingEntry, len(entries))
	allExist := true
	for i, entry := range entries {
		ids[i] = entry.ID
		var existing existingEntry
		err := tx.GetContext(ctx, &existing, `SELECT id, content_hash, section, block_idx, text, scope,
			project_id, status, source_type, version FROM entries WHERE tenant_id=? AND content_hash=?`, tenantID, entry.ContentHash)
		if err == nil {
			ids[i] = existing.ID
			existingByID[entry.ID] = existing
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, false, err
		}
		allExist = false
	}
	return ids, existingByID, allExist, nil
}

type existingEntry struct {
	ID          string `db:"id"`
	ContentHash string `db:"content_hash"`
	Section     string `db:"section"`
	BlockIdx    int    `db:"block_idx"`
	Text        string `db:"text"`
	Scope       string `db:"scope"`
	ProjectID   string `db:"project_id"`
	Status      string `db:"status"`
	SourceType  string `db:"source_type"`
	Version     int64  `db:"version"`
}

type entryBlockKey struct {
	section  string
	blockIdx int
}

type entryRelations struct {
	AliasOf      string
	ConflictWith []string
}

type ingestEntryUpdate struct {
	ID         string
	Status     string
	SourceType string
}

type ingestPlan struct {
	Insert     []bool
	Updates    []ingestEntryUpdate
	Historical []string
}

func loadDocumentEntriesTx(ctx context.Context, tx *sqlx.Tx, tenantID, projectID, scope, path string) ([]existingEntry, error) {
	var existing []existingEntry
	if err := tx.SelectContext(ctx, &existing, `SELECT id, content_hash, section, block_idx, text, scope,
		project_id, status, source_type, version FROM entries
		WHERE tenant_id=? AND project_id=? AND scope=? AND path=? ORDER BY version, block_idx, id`, tenantID, projectID, scope, path); err != nil {
		return nil, fmt.Errorf("load document entries: %w", err)
	}
	return existing, nil
}

func documentUnchanged(ctx context.Context, tx *sqlx.Tx, tenantID, projectID, scope, path string, entries []Entry) (bool, error) {
	all, err := loadDocumentEntriesTx(ctx, tx, tenantID, projectID, scope, path)
	if err != nil {
		return false, err
	}
	existing := make([]existingEntry, 0, len(all))
	for _, entry := range all {
		if entry.Status == "active" || entry.Status == "pending" {
			existing = append(existing, entry)
		}
	}
	if len(existing) != len(entries) {
		return false, nil
	}
	byKey := make(map[entryBlockKey]existingEntry, len(existing))
	for _, entry := range existing {
		byKey[entryBlockKey{section: entry.Section, blockIdx: entry.BlockIdx}] = entry
	}
	for _, entry := range entries {
		current, ok := byKey[entryBlockKey{section: entry.Section, blockIdx: entry.BlockIdx}]
		if !ok || current.Text != entry.Text || current.Status != entry.Status || current.SourceType != entry.SourceType {
			return false, nil
		}
	}
	return true, nil
}

func validateIngestWrite(ctx context.Context, tx *sqlx.Tx, tenantID, projectID, scope, path string, entries []Entry, existingByID map[string]existingEntry, expectedEntryVersion *int64) error {
	document, err := loadDocumentEntriesTx(ctx, tx, tenantID, projectID, scope, path)
	if err != nil {
		return err
	}
	active := make(map[entryBlockKey]existingEntry)
	for _, entry := range document {
		if entry.Status == "active" || entry.Status == "pending" {
			active[entryBlockKey{section: entry.Section, blockIdx: entry.BlockIdx}] = entry
		}
	}
	if expectedEntryVersion != nil {
		if len(active) == 0 {
			return apierr.New(apierr.CodeVersionConflict, "expected_entry_version target was not found").
				WithDetail("expected_entry_version", *expectedEntryVersion)
		}
		var currentEntry existingEntry
		for _, current := range active {
			if current.Version > currentEntry.Version {
				currentEntry = current
			}
		}
		if currentEntry.Version != *expectedEntryVersion {
			return apierr.New(apierr.CodeVersionConflict, "expected_entry_version does not match current document entry version").
				WithDetail("entry_id", currentEntry.ID).
				WithDetail("expected_entry_version", *expectedEntryVersion).
				WithDetail("current_entry_version", currentEntry.Version)
		}
	}
	for _, entry := range entries {
		key := entryBlockKey{section: entry.Section, blockIdx: entry.BlockIdx}
		current, hasCurrent := active[key]
		if existing, ok := existingByID[entry.ID]; ok {
			if existing.Status == "historical" {
				if hasCurrent && current.ID != existing.ID {
					return apierr.New(apierr.CodeConflict, "historical entry content cannot replace a different active anchor").
						WithDetail("entry_id", existing.ID).
						WithDetail("active_entry_id", current.ID)
				}
				if entry.Status == "active" || entry.Status == "pending" {
					return apierr.New(apierr.CodeConflict, "historical entry content cannot be reactivated").
						WithDetail("entry_id", existing.ID)
				}
			}
			stored, err := loadEntryRelationsTx(ctx, tx, tenantID, existing.ID)
			if err != nil {
				return err
			}
			if stored.AliasOf != entry.AliasOf || !sameStringSet(stored.ConflictWith, entry.ConflictWith) {
				return apierr.New(apierr.CodeConflict, "alias_of/conflict_with are immutable for an existing entry").
					WithDetail("entry_id", existing.ID)
			}
			if hasCurrent && current.ID != existing.ID && (existing.Status == "active" || existing.Status == "pending") {
				return apierr.New(apierr.CodeConflict, "entry content is already bound to another active anchor").
					WithDetail("entry_id", existing.ID)
			}
		}
	}
	if err := validateRelationTargets(ctx, tx, tenantID, projectID, scope, entries); err != nil {
		return apierr.New(apierr.CodeBadRequest, err.Error())
	}
	return nil
}

func planIngestEntries(ctx context.Context, tx *sqlx.Tx, tenantID, projectID, scope, path string, entries []Entry, existingByID map[string]existingEntry) (ingestPlan, error) {
	document, err := loadDocumentEntriesTx(ctx, tx, tenantID, projectID, scope, path)
	if err != nil {
		return ingestPlan{}, err
	}
	plan := ingestPlan{Insert: make([]bool, len(entries))}
	maxVersion := int64(0)
	active := make(map[entryBlockKey]existingEntry)
	for _, entry := range document {
		if entry.Version > maxVersion {
			maxVersion = entry.Version
		}
		if entry.Status == "active" || entry.Status == "pending" {
			active[entryBlockKey{section: entry.Section, blockIdx: entry.BlockIdx}] = entry
		}
	}
	seen := make(map[entryBlockKey]bool, len(entries))
	for i := range entries {
		entry := &entries[i]
		key := entryBlockKey{section: entry.Section, blockIdx: entry.BlockIdx}
		seen[key] = true
		if existing, ok := existingByID[entry.ID]; ok {
			entry.ID = existing.ID
			entry.Version = existing.Version
			if existing.Status != entry.Status || existing.SourceType != entry.SourceType {
				plan.Updates = append(plan.Updates, ingestEntryUpdate{ID: existing.ID, Status: entry.Status, SourceType: entry.SourceType})
			}
			continue
		}
		plan.Insert[i] = true
		if current, ok := active[key]; ok {
			entry.Version = maxVersion + 1
			entry.SupersedesID = current.ID
			plan.Historical = append(plan.Historical, current.ID)
		} else if len(document) > 0 {
			entry.Version = maxVersion + 1
		}
	}
	for _, entry := range document {
		if entry.Status != "active" && entry.Status != "pending" {
			continue
		}
		key := entryBlockKey{section: entry.Section, blockIdx: entry.BlockIdx}
		if seen[key] {
			continue
		}
		plan.Historical = append(plan.Historical, entry.ID)
	}
	plan.Historical = uniqueStrings(plan.Historical)
	return plan, nil
}

func applyIngestPlan(ctx context.Context, tx *sqlx.Tx, tenantID string, entries []Entry, vectors [][]float32, plan ingestPlan, eventSeq int64) error {
	for _, entryID := range plan.Historical {
		if err := markHistorical(ctx, tx, tenantID, entryID, eventSeq); err != nil {
			return err
		}
	}
	for _, update := range plan.Updates {
		if _, err := tx.ExecContext(ctx, `UPDATE entries SET status=?, source_type=?, updated_seq=? WHERE tenant_id=? AND id=?`,
			update.Status, update.SourceType, eventSeq, tenantID, update.ID); err != nil {
			return fmt.Errorf("update entry %s governance: %w", update.ID, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE chunks SET status=? WHERE tenant_id=? AND chunk_id='c_' || substr(?, 3)`,
			update.Status, tenantID, update.ID); err != nil {
			return fmt.Errorf("update chunk %s status: %w", update.ID, err)
		}
	}
	for i, entry := range entries {
		if !plan.Insert[i] {
			continue
		}
		if err := insertEntry(ctx, tx, entry, eventSeq); err != nil {
			return err
		}
		chunkID := ChunkID(entry.ID)
		entryIDsJSON, _ := json.Marshal([]string{entry.ID})
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO chunks
			(chunk_id, tenant_id, text, entry_ids, project_id, scope, status)
			VALUES(?,?,?,?,?,?,?)`, chunkID, entry.TenantID, entry.Text, string(entryIDsJSON), entry.ProjectID, entry.Scope, entry.Status); err != nil {
			return fmt.Errorf("insert chunk %s: %w", chunkID, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO vectors(chunk_id, tenant_id, embedding, dim) VALUES(?,?,?,?)`,
			chunkID, entry.TenantID, encodeFloat32LE(vectors[i]), len(vectors[i])); err != nil {
			return fmt.Errorf("insert vector %s: %w", chunkID, err)
		}
		if entry.AliasOf != "" {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO relations(tenant_id, from_id, relation, to_id, created_seq) VALUES(?,?,?,?,?)`,
				entry.TenantID, entry.ID, "alias", entry.AliasOf, eventSeq); err != nil {
				return fmt.Errorf("insert alias relation: %w", err)
			}
		}
		for _, targetID := range entry.ConflictWith {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO relations(tenant_id, from_id, relation, to_id, created_seq) VALUES(?,?,?,?,?)`,
				entry.TenantID, entry.ID, "conflict", targetID, eventSeq); err != nil {
				return fmt.Errorf("insert conflict relation: %w", err)
			}
		}
	}
	return nil
}

func buildIngestEvent(format, path, scope, projectID, tenantID, sourceType string, entryIDs []string, entries []Entry) ingestEvent {
	event := ingestEvent{
		Op: "ingest", Path: path, Format: format, Scope: scope, ProjectID: projectID,
		TenantID: tenantID, SourceType: sourceType, EntryIDs: append([]string{}, entryIDs...), ChunkCount: len(entries),
		ConflictWith: []string{}, Entries: make([]ingestEventEntry, 0, len(entries)),
	}
	for _, entry := range entries {
		conflicts := append([]string{}, entry.ConflictWith...)
		event.Entries = append(event.Entries, ingestEventEntry{
			EntryID: entry.ID, Status: entry.Status, Version: entry.Version,
			SourceType: entry.SourceType, AliasOf: entry.AliasOf, ConflictWith: conflicts,
		})
		if event.Status == "" {
			event.Status = entry.Status
			event.SourceType = entry.SourceType
			event.AliasOf = entry.AliasOf
			event.ConflictWith = conflicts
		}
		if entry.Version > event.Version {
			event.Version = entry.Version
		}
	}
	return event
}

func loadEntryRelationsTx(ctx context.Context, tx *sqlx.Tx, tenantID, entryID string) (entryRelations, error) {
	var rows []struct {
		Relation string `db:"relation"`
		ToID     string `db:"to_id"`
	}
	if err := tx.SelectContext(ctx, &rows, `SELECT relation, to_id FROM relations
		WHERE tenant_id=? AND from_id=? AND relation IN ('alias','conflict') ORDER BY relation, to_id`, tenantID, entryID); err != nil {
		return entryRelations{}, fmt.Errorf("load entry relations: %w", err)
	}
	relations := entryRelations{ConflictWith: []string{}}
	aliasCount := 0
	for _, row := range rows {
		switch row.Relation {
		case "alias":
			aliasCount++
			relations.AliasOf = row.ToID
		case "conflict":
			relations.ConflictWith = append(relations.ConflictWith, row.ToID)
		}
	}
	if aliasCount > 1 {
		relations.AliasOf = "\x00multiple"
	}
	return relations, nil
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	left := append([]string(nil), a...)
	right := append([]string(nil), b...)
	sort.Strings(left)
	sort.Strings(right)
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func validateRelationTargets(ctx context.Context, tx *sqlx.Tx, tenantID, projectID, scope string, entries []Entry) error {
	seen := make(map[string]bool)
	for _, entry := range entries {
		targets := make([]string, 0, 1+len(entry.ConflictWith))
		if entry.AliasOf != "" {
			targets = append(targets, entry.AliasOf)
		}
		targets = append(targets, entry.ConflictWith...)
		for _, targetID := range targets {
			if seen[targetID] {
				continue
			}
			seen[targetID] = true
			var count int
			if err := tx.GetContext(ctx, &count, `SELECT COUNT(*) FROM entries WHERE tenant_id=? AND project_id=? AND scope=? AND id=?`, tenantID, projectID, scope, targetID); err != nil {
				return fmt.Errorf("validate relation target %s: %w", targetID, err)
			}
			if count == 0 {
				return fmt.Errorf("relation target %s does not exist in the same tenant/project/scope", targetID)
			}
		}
	}
	return nil
}

func mapIngestWriteError(err error) error {
	var known *apierr.Error
	if errors.As(err, &known) {
		return known
	}
	return apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
}

func markHistorical(ctx context.Context, tx *sqlx.Tx, tenantID, entryID string, eventSeq int64) error {
	return setEntryStatus(ctx, tx, tenantID, entryID, "historical", eventSeq)
}

func setEntryStatus(ctx context.Context, tx *sqlx.Tx, tenantID, entryID, status string, eventSeq int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE entries SET status=?, updated_seq=? WHERE tenant_id=? AND id=?`, status, eventSeq, tenantID, entryID); err != nil {
		return fmt.Errorf("update entry %s status: %w", entryID, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE chunks SET status=? WHERE tenant_id=? AND chunk_id='c_' || substr(?, 3)`, status, tenantID, entryID); err != nil {
		return fmt.Errorf("update chunk %s status: %w", entryID, err)
	}
	return nil
}

func decodeIngestPayload(raw []byte) (ingestPayload, error) {
	if len(raw) == 0 {
		return ingestPayload{}, apierr.New(apierr.CodeBadRequest, "ingest payload is required")
	}
	var payload ingestPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ingestPayload{}, apierr.New(apierr.CodeBadRequest, "invalid ingest payload JSON")
	}
	if payload.Ingest != nil {
		inner := *payload.Ingest
		if inner.SchemaVersion == "" {
			inner.SchemaVersion = payload.SchemaVersion
		}
		payload = inner
	}
	switch payload.SchemaVersion {
	case "", "1", "ingest-v1":
	default:
		return ingestPayload{}, apierr.New(apierr.CodeUnsupportedFormat, "unsupported ingest payload schema")
	}
	return payload, nil
}

func mapEmbeddingError(err error, requestID string) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return apierr.New(apierr.CodeEmbeddingTimeout, err.Error()).WithRequestID(requestID)
	}
	if errors.Is(err, context.Canceled) {
		return apierr.FromError(err, requestID)
	}
	return apierr.New(apierr.CodeEmbeddingUnavailable, err.Error()).WithRequestID(requestID)
}

func encodeFloat32LE(values []float32) []byte {
	out := make([]byte, 4*len(values))
	for i, value := range values {
		bits := math.Float32bits(value)
		binary.LittleEndian.PutUint32(out[i*4:], bits)
	}
	return out
}

type sqlExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertEntry(ctx context.Context, tx sqlExecer, entry Entry, eventSeq int64) error {
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO entries
		(id, tenant_id, content_hash, path, section, block_idx, quote_prefix, quote_suffix,
		 text, scope, project_id, status, source_type, version, supersedes_id, source_ref, created_seq, updated_seq)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		entry.ID, entry.TenantID, entry.ContentHash, entry.Path, entry.Section, entry.BlockIdx,
		entry.QuotePrefix, entry.QuoteSuffix, entry.Text, entry.Scope, entry.ProjectID, entry.Status,
		entry.SourceType, entry.Version, entry.SupersedesID, entry.SourceRef, eventSeq, eventSeq)
	if err != nil {
		return fmt.Errorf("insert entry %s: %w", entry.ID, err)
	}
	return nil
}
