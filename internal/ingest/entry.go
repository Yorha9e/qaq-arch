package ingest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/anchor"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/jobs"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/upload"
	"github.com/jmoiron/sqlx"
)

// EntryWrite is a single-entry upsert/edit command.
type EntryWrite struct {
	ID           string
	Path         string
	Section      string
	BlockIdx     int
	Text         string
	Scope        string
	ProjectID    string
	Status       string
	SourceType   string
	Version      int64
	AliasOf      string
	ConflictWith []string
	SourceRef    string
}

// EntryWriteResult is the durable result of an entry write.
type EntryWriteResult struct {
	EntryIDs     []string `json:"entry_ids"`
	ChunkCount   int      `json:"chunk_count"`
	FactSeq      int64    `json:"event_seq"`
	IndexVersion string   `json:"index_version"`
	Idempotent   bool     `json:"idempotent"`
	Superseded   []string `json:"superseded"`
}

type entryAnchor struct {
	ID         string `db:"id"`
	Version    int64  `db:"version"`
	Text       string `db:"text"`
	Status     string `db:"status"`
	SourceType string `db:"source_type"`
	Section    string `db:"section"`
	BlockIdx   int    `db:"block_idx"`
	Scope      string `db:"scope"`
	ProjectID  string `db:"project_id"`
	Path       string `db:"path"`
}

// HandleEntryUpsert writes or supersedes a single anchored entry.
func (s *Service) HandleEntryUpsert(ctx context.Context, job jobs.Job, entry EntryWrite) (EntryWriteResult, error) {
	if job.JobType != jobs.JobTypeEntryUpsert {
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "job type must be entry_upsert")
	}
	return s.handleEntryWrite(ctx, job, entry, "", "")
}

// HandleEntryEdit supersedes an existing entry while preserving its scope,
// project, path, and block identity.
func (s *Service) HandleEntryEdit(ctx context.Context, job jobs.Job, entryID string, entry EntryWrite, reason string) (EntryWriteResult, error) {
	if job.JobType != jobs.JobTypeEntryEdit {
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "job type must be entry_edit")
	}
	if strings.TrimSpace(entryID) == "" {
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry_id is required")
	}
	return s.handleEntryWrite(ctx, job, entry, entryID, reason)
}

func (s *Service) handleEntryWrite(ctx context.Context, job jobs.Job, entry EntryWrite, editID, reason string) (EntryWriteResult, error) {
	if s == nil || s.db == nil || s.embedder == nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeWorkerUnavailable, "ingest service is not configured")
	}
	if err := ctx.Err(); err != nil {
		return EntryWriteResult{}, apierr.FromError(err, job.RequestID)
	}
	if job.TenantID == "" || job.Actor == "" {
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "job tenant_id and actor are required")
	}
	if !upload.SafeRelativePath(entry.Path) {
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry path must be a safe relative path")
	}
	if strings.TrimSpace(entry.Text) == "" {
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry text is required")
	}
	projectID := job.ProjectID
	if entry.ProjectID != "" {
		if projectID != "" && entry.ProjectID != projectID {
			return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry project_id does not match job project_id")
		}
		projectID = entry.ProjectID
	}
	scope := strings.TrimSpace(entry.Scope)
	if scope == "" {
		if projectID != "" {
			scope = "project:" + projectID
		} else {
			scope = "global"
		}
	}
	if scope != "global" && !strings.HasPrefix(scope, "project:") && !strings.HasPrefix(scope, "org:") {
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "invalid entry scope")
	}
	if strings.HasPrefix(scope, "project:") && strings.TrimPrefix(scope, "project:") != projectID {
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry scope conflicts with project_id")
	}
	status := strings.TrimSpace(entry.Status)
	if status == "" {
		status = "active"
	}
	if status != "active" && status != "pending" {
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry status must be active or pending")
	}
	sourceType := strings.TrimSpace(entry.SourceType)
	if sourceType == "" {
		sourceType = "formal"
	}
	switch sourceType {
	case "formal", "project_doc", "meeting", "chat":
	default:
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "invalid entry source_type")
	}
	if entry.Version < 0 {
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry version must be positive")
	}
	if entry.Version == 0 {
		entry.Version = 1
	}
	aliasProvided := strings.TrimSpace(entry.AliasOf) != ""
	conflictsProvided := entry.ConflictWith != nil
	entry.AliasOf = strings.TrimSpace(entry.AliasOf)
	if entry.AliasOf != "" && !identifierPattern.MatchString(entry.AliasOf) {
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry alias_of is invalid")
	}
	conflicts := make([]string, 0, len(entry.ConflictWith))
	for _, targetID := range entry.ConflictWith {
		targetID = strings.TrimSpace(targetID)
		if !identifierPattern.MatchString(targetID) {
			return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry conflict_with is invalid")
		}
		conflicts = append(conflicts, targetID)
	}
	entry.ConflictWith = uniqueStrings(conflicts)
	sort.Strings(entry.ConflictWith)

	var old *entryAnchor
	if editID != "" {
		loaded, err := s.loadEntryAnchor(ctx, job.TenantID, editID)
		if err != nil {
			return EntryWriteResult{}, err
		}
		old = &loaded
		if entry.Scope != "" && entry.Scope != old.Scope {
			return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry edit cannot change scope")
		}
		if entry.ProjectID != "" && entry.ProjectID != old.ProjectID {
			return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry edit cannot change project_id")
		}
		if entry.Path != old.Path {
			return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry edit cannot change path")
		}
		if entry.Section != "" && entry.Section != old.Section {
			return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, "entry edit cannot change section")
		}
		entry.Section = old.Section
		scope = old.Scope
		projectID = old.ProjectID
	}

	vector, err := s.embedder.EmbedBatch(ctx, []string{entry.Text})
	if err != nil {
		return EntryWriteResult{}, mapEmbeddingError(err, job.RequestID)
	}
	if len(vector) != 1 || len(vector[0]) != s.embedder.Dimension() {
		return EntryWriteResult{}, apierr.New(apierr.CodeEmbeddingUnavailable, "embedding provider returned an invalid vector")
	}
	contentHash := ContentHashForTenant(job.TenantID, scope, projectID, entry.Path, entry.Section, entry.BlockIdx, entry.Text)
	entryID := entry.ID
	if entryID == "" {
		entryID = EntryID(contentHash)
	}
	sourceRef := entry.SourceRef
	if sourceRef == "" {
		sourceRef = SourceRef(entry.Path, entry.Section, entry.BlockIdx)
	}

	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	defer func() { _ = tx.Rollback() }()
	if old != nil {
		reloaded, err := loadEntryAnchorTx(ctx, tx, job.TenantID, editID)
		if err != nil {
			return EntryWriteResult{}, err
		}
		old = &reloaded
		entry.Section = old.Section
		entry.BlockIdx = old.BlockIdx
		contentHash = ContentHashForTenant(job.TenantID, scope, projectID, entry.Path, entry.Section, entry.BlockIdx, entry.Text)
		entryID = EntryID(contentHash)
		sourceRef = SourceRef(entry.Path, entry.Section, entry.BlockIdx)
		storedRelations, err := loadEntryRelationsTx(ctx, tx, job.TenantID, old.ID)
		if err != nil {
			return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
		}
		if !aliasProvided {
			entry.AliasOf = storedRelations.AliasOf
		}
		if !conflictsProvided {
			entry.ConflictWith = append([]string(nil), storedRelations.ConflictWith...)
		}
	}

	if editID == "" && entry.ID != "" && entry.ID != EntryID(contentHash) {
		return EntryWriteResult{}, apierr.New(apierr.CodeConflict, "entry id must match the canonical content hash").WithRequestID(job.RequestID)
	}
	if editID == "" && entry.ID != "" {
		var boundHash string
		err := tx.GetContext(ctx, &boundHash, `SELECT content_hash FROM entries WHERE tenant_id=? AND id=?`, job.TenantID, entry.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
		}
		if err == nil && boundHash != contentHash {
			return EntryWriteResult{}, apierr.New(apierr.CodeConflict, "entry id is already bound to different content").WithRequestID(job.RequestID)
		}
	}
	existingID, err := findEntryByContentHashTx(ctx, tx, job.TenantID, contentHash)
	if err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	if entry.ID != "" && existingID != "" && existingID != entry.ID {
		return EntryWriteResult{}, apierr.New(apierr.CodeConflict, "entry id is already bound to different content").WithRequestID(job.RequestID)
	}
	if editID != "" && existingID != "" && existingID != editID {
		return EntryWriteResult{}, apierr.New(apierr.CodeConflict, "entry content is already bound to another entry").WithRequestID(job.RequestID)
	}
	if existingID != "" {
		entryID = existingID
	}

	targetID := editID
	if targetID == "" {
		targetID = existingID
	}
	var current *entryAnchor
	if targetID != "" {
		loaded, err := loadEntryAnchorTx(ctx, tx, job.TenantID, targetID)
		if err != nil {
			return EntryWriteResult{}, err
		}
		current = &loaded
	}
	if existingID != "" {
		if current != nil && current.Status == "historical" {
			return EntryWriteResult{}, apierr.New(apierr.CodeConflict, "historical entry content cannot be reactivated").
				WithDetail("entry_id", existingID).WithRequestID(job.RequestID)
		}
		stored, err := loadEntryRelationsTx(ctx, tx, job.TenantID, existingID)
		if err != nil {
			return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
		}
		if stored.AliasOf != entry.AliasOf || !sameStringSet(stored.ConflictWith, entry.ConflictWith) {
			return EntryWriteResult{}, apierr.New(apierr.CodeConflict, "alias_of/conflict_with are immutable for an existing entry").
				WithDetail("entry_id", existingID).WithRequestID(job.RequestID)
		}
	}

	active := make([]entryAnchor, 0)
	if existingID == "" {
		active, err = loadActiveAnchorTx(ctx, tx, job.TenantID, projectID, scope, entry.Path, entry.Section, entry.BlockIdx)
		if err != nil {
			return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
		}
	}
	currentVersion := int64(0)
	if current != nil {
		currentVersion = current.Version
	} else if len(active) > 0 {
		currentVersion = active[0].Version
		for _, item := range active[1:] {
			if item.Version > currentVersion {
				currentVersion = item.Version
			}
		}
	}
	if currentVersion > 0 && entry.Version != currentVersion {
		return EntryWriteResult{}, apierr.New(apierr.CodeVersionConflict, "entry version does not match current version").
			WithDetail("entry_id", targetID).
			WithDetail("expected_entry_version", entry.Version).
			WithDetail("current_entry_version", currentVersion).
			WithRequestID(job.RequestID)
	}
	if job.ExpectedEntryVersion != nil {
		if currentVersion == 0 {
			return EntryWriteResult{}, apierr.New(apierr.CodeVersionConflict, "expected_entry_version target was not found").
				WithDetail("expected_entry_version", *job.ExpectedEntryVersion).WithRequestID(job.RequestID)
		}
		if currentVersion != *job.ExpectedEntryVersion {
			return EntryWriteResult{}, apierr.New(apierr.CodeVersionConflict, "expected_entry_version does not match current entry version").
				WithDetail("entry_id", targetID).
				WithDetail("expected_entry_version", *job.ExpectedEntryVersion).
				WithDetail("current_entry_version", currentVersion).
				WithRequestID(job.RequestID)
		}
	}
	if err := validateRelationTargets(ctx, tx, job.TenantID, projectID, scope, []Entry{{
		ID: entryID, TenantID: job.TenantID, AliasOf: entry.AliasOf, ConflictWith: entry.ConflictWith,
	}}); err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeBadRequest, err.Error()).WithRequestID(job.RequestID)
	}

	version := entry.Version
	if existingID != "" {
		version = current.Version
		if current.Status == status && current.SourceType == sourceType {
			if err := tx.Commit(); err != nil {
				return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
			}
			return s.entryIdempotentResult(ctx, job, entryID)
		}
	} else {
		documentMaxVersion, err := maxEntryVersionTx(ctx, tx, job.TenantID, projectID, scope, entry.Path)
		if err != nil {
			return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
		}
		versionBase := documentMaxVersion
		if old != nil && old.Version > versionBase {
			versionBase = old.Version
		}
		if versionBase > 0 {
			version = versionBase + 1
		}
	}
	supersedesID := editID
	if supersedesID == "" && len(active) > 0 {
		supersedesID = active[0].ID
	}
	superseded := make([]string, 0, len(active)+1)
	if existingID == "" {
		if old != nil {
			superseded = append(superseded, old.ID)
		}
		for _, item := range active {
			if old != nil && item.ID == old.ID {
				continue
			}
			superseded = append(superseded, item.ID)
		}
	}

	eventPayload, err := json.Marshal(map[string]any{
		"event":  "entry_" + map[bool]string{true: "edit", false: "upsert"}[editID != ""],
		"job_id": job.ID, "entry_id": entryID, "from": editID,
		"status": status, "version": version, "source_type": sourceType,
		"alias_of": entry.AliasOf, "conflict_with": append([]string{}, entry.ConflictWith...),
		"superseded": superseded, "reason": reason,
	})
	if err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeInternal, "encode entry event").WithRequestID(job.RequestID)
	}
	event, err := store.AppendEventTx(ctx, tx, job.TenantID, job.Actor, eventPayload)
	if err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	if _, err := store.AppendOutboxTx(ctx, tx, job.TenantID, job.ID, "entry.write", eventPayload); err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	for _, id := range superseded {
		if err := markEntryHistoricalTx(ctx, tx, job.TenantID, id, event.Seq); err != nil {
			return EntryWriteResult{}, err
		}
		if editID != "" && id == editID {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO relations(tenant_id, from_id, relation, to_id, created_seq) VALUES(?,?,?,?,?)`,
				job.TenantID, entryID, "supersede", id, event.Seq); err != nil {
				return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
			}
		}
	}
	quotePrefix, quoteSuffix := anchor.Fingerprint(entry.Text)
	if existingID != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE entries SET status=?, source_type=?, source_ref=?, updated_seq=? WHERE tenant_id=? AND id=?`,
			status, sourceType, sourceRef, event.Seq, job.TenantID, entryID); err != nil {
			return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
		}
	} else {
		if _, err := tx.ExecContext(ctx, `INSERT INTO entries(
			id, tenant_id, content_hash, path, section, block_idx, quote_prefix, quote_suffix,
			text, scope, project_id, status, source_type, version, supersedes_id, source_ref, created_seq, updated_seq)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			entryID, job.TenantID, contentHash, entry.Path, entry.Section, entry.BlockIdx, quotePrefix, quoteSuffix,
			entry.Text, scope, projectID, status, sourceType, version, supersedesID, sourceRef, event.Seq, event.Seq); err != nil {
			return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
		}
		if entry.AliasOf != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO relations(tenant_id, from_id, relation, to_id, created_seq) VALUES(?,?,?,?,?)`,
				job.TenantID, entryID, "alias", entry.AliasOf, event.Seq); err != nil {
				return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
			}
		}
		for _, targetID := range entry.ConflictWith {
			if _, err := tx.ExecContext(ctx, `INSERT INTO relations(tenant_id, from_id, relation, to_id, created_seq) VALUES(?,?,?,?,?)`,
				job.TenantID, entryID, "conflict", targetID, event.Seq); err != nil {
				return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
			}
		}
	}
	chunkID := ChunkID(entryID)
	entryIDsJSON, _ := json.Marshal([]string{entryID})
	if _, err := tx.ExecContext(ctx, `INSERT INTO chunks(chunk_id, tenant_id, text, entry_ids, project_id, scope, status)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(chunk_id) DO UPDATE SET tenant_id=excluded.tenant_id, text=excluded.text,
		entry_ids=excluded.entry_ids, project_id=excluded.project_id, scope=excluded.scope, status=excluded.status`,
		chunkID, job.TenantID, entry.Text, string(entryIDsJSON), projectID, scope, status); err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO vectors(chunk_id, tenant_id, embedding, dim) VALUES(?,?,?,?)
		ON CONFLICT(chunk_id) DO UPDATE SET tenant_id=excluded.tenant_id, embedding=excluded.embedding, dim=excluded.dim`,
		chunkID, job.TenantID, encodeFloat32LE(vector[0]), len(vector[0])); err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	result := EntryWriteResult{EntryIDs: []string{entryID}, ChunkCount: 1, FactSeq: event.Seq,
		IndexVersion: fmt.Sprintf("idx-%d", event.Seq), Superseded: uniqueStrings(superseded)}
	resultJSON, err := json.Marshal(map[string]any{
		"entry_ids": result.EntryIDs, "chunk_count": result.ChunkCount, "event_seq": result.FactSeq,
		"idempotent": false, "superseded": result.Superseded,
	})
	if err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeInternal, "encode entry result").WithRequestID(job.RequestID)
	}
	if err := store.SaveJobEffectTx(ctx, tx, store.JobEffect{
		JobID: job.ID, TenantID: job.TenantID, JobType: string(job.JobType), Scope: scope,
		FactSeq: result.FactSeq, IndexVersion: result.IndexVersion, ResultJSON: resultJSON,
	}); err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	if err := tx.Commit(); err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	return result, nil
}

func (s *Service) entryIdempotentResult(ctx context.Context, job jobs.Job, entryID string) (EntryWriteResult, error) {
	var factSeq int64
	if err := s.db.RO().GetContext(ctx, &factSeq, `SELECT COALESCE(MAX(seq),0) FROM events WHERE tenant_id=?`, job.TenantID); err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	result := EntryWriteResult{EntryIDs: []string{entryID}, ChunkCount: 1, FactSeq: factSeq,
		IndexVersion: fmt.Sprintf("idx-%d", factSeq), Idempotent: true, Superseded: []string{}}
	resultJSON, err := json.Marshal(map[string]any{
		"entry_ids": result.EntryIDs, "chunk_count": result.ChunkCount, "event_seq": result.FactSeq,
		"idempotent": true, "superseded": result.Superseded,
	})
	if err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeInternal, "encode entry result").WithRequestID(job.RequestID)
	}
	tx, err := s.db.WriteTx(ctx)
	if err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	defer func() { _ = tx.Rollback() }()
	if err := store.SaveJobEffectTx(ctx, tx, store.JobEffect{
		JobID: job.ID, TenantID: job.TenantID, JobType: string(job.JobType), FactSeq: result.FactSeq,
		IndexVersion: result.IndexVersion, ResultJSON: resultJSON,
	}); err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	if err := tx.Commit(); err != nil {
		return EntryWriteResult{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error()).WithRequestID(job.RequestID)
	}
	return result, nil
}

func (s *Service) loadEntryAnchor(ctx context.Context, tenantID, entryID string) (entryAnchor, error) {
	var item entryAnchor
	err := s.db.RO().QueryRowxContext(ctx, `SELECT id, version, text, status, source_type, section, block_idx, scope, project_id, path FROM entries WHERE tenant_id=? AND id=?`, tenantID, entryID).
		Scan(&item.ID, &item.Version, &item.Text, &item.Status, &item.SourceType, &item.Section, &item.BlockIdx, &item.Scope, &item.ProjectID, &item.Path)
	if errors.Is(err, sql.ErrNoRows) {
		return entryAnchor{}, apierr.New(apierr.CodeNotFound, "entry not found")
	}
	if err != nil {
		return entryAnchor{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	return item, nil
}

func loadEntryAnchorTx(ctx context.Context, tx *sqlx.Tx, tenantID, entryID string) (entryAnchor, error) {
	var item entryAnchor
	err := tx.QueryRowxContext(ctx, `SELECT id, version, text, status, source_type, section, block_idx, scope, project_id, path FROM entries WHERE tenant_id=? AND id=?`, tenantID, entryID).
		Scan(&item.ID, &item.Version, &item.Text, &item.Status, &item.SourceType, &item.Section, &item.BlockIdx, &item.Scope, &item.ProjectID, &item.Path)
	if errors.Is(err, sql.ErrNoRows) {
		return entryAnchor{}, apierr.New(apierr.CodeNotFound, "entry not found")
	}
	if err != nil {
		return entryAnchor{}, apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	return item, nil
}

func findEntryByContentHashTx(ctx context.Context, tx *sqlx.Tx, tenantID, contentHash string) (string, error) {
	var id string
	err := tx.GetContext(ctx, &id, `SELECT id FROM entries WHERE tenant_id=? AND content_hash=?`, tenantID, contentHash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func loadActiveAnchorTx(ctx context.Context, tx *sqlx.Tx, tenantID, projectID, scope, path, section string, blockIdx int) ([]entryAnchor, error) {
	items := make([]entryAnchor, 0)
	err := tx.SelectContext(ctx, &items, `SELECT id, version, text, status, section, block_idx FROM entries
		WHERE tenant_id=? AND project_id=? AND scope=? AND path=? AND section=? AND block_idx=?
		AND status IN ('active','pending') ORDER BY version DESC, id`, tenantID, projectID, scope, path, section, blockIdx)
	return items, err
}

func maxEntryVersionTx(ctx context.Context, tx *sqlx.Tx, tenantID, projectID, scope, path string) (int64, error) {
	var version int64
	err := tx.GetContext(ctx, &version, `SELECT COALESCE(MAX(version),0) FROM entries WHERE tenant_id=? AND project_id=? AND scope=? AND path=?`, tenantID, projectID, scope, path)
	return version, err
}

func markEntryHistoricalTx(ctx context.Context, tx *sqlx.Tx, tenantID, entryID string, seq int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE entries SET status='historical', updated_seq=? WHERE tenant_id=? AND id=?`, seq, tenantID, entryID); err != nil {
		return apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	if _, err := tx.ExecContext(ctx, `UPDATE chunks SET status='historical' WHERE tenant_id=? AND chunk_id='c_' || substr(?,3)`, tenantID, entryID); err != nil {
		return apierr.New(apierr.CodeFactStoreUnavailable, err.Error())
	}
	return nil
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}
