package index

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/anchor"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

// BuildArtifact 从固定 tenant 事实快照构建不可变索引 artifact。
// 调用方负责把返回的 bytes 写入 SnapshotStore，并在 qaq-index 校验后激活。
func BuildArtifact(ctx context.Context, db *store.DB, tenantID, indexVersion, artifactURI, embeddingModel string, dimension int, factSeq int64) (SnapshotManifest, []byte, error) {
	return buildArtifact(ctx, db, tenantID, indexVersion, artifactURI, embeddingModel, dimension, factSeq, false)
}

// BuildCurrentArtifact 在同一个只读事务内选择当前租户事件水位并构建 artifact。
// 它用于上传发布/重试，不改变 BuildArtifact 的固定 fact_seq 语义。
func BuildCurrentArtifact(ctx context.Context, db *store.DB, tenantID, artifactURI, embeddingModel string, dimension int) (SnapshotManifest, []byte, error) {
	return buildArtifact(ctx, db, tenantID, "", artifactURI, embeddingModel, dimension, 0, true)
}

func buildArtifact(ctx context.Context, db *store.DB, tenantID, indexVersion, artifactURI, embeddingModel string, dimension int, factSeq int64, current bool) (SnapshotManifest, []byte, error) {
	if db == nil {
		return SnapshotManifest{}, nil, fmt.Errorf("index: build artifact: store is required")
	}
	if strings.TrimSpace(tenantID) == "" {
		return SnapshotManifest{}, nil, fmt.Errorf("index: build artifact: tenant_id is required")
	}
	if !current && strings.TrimSpace(indexVersion) == "" {
		return SnapshotManifest{}, nil, fmt.Errorf("index: build artifact: index_version is required")
	}
	if dimension <= 0 {
		return SnapshotManifest{}, nil, fmt.Errorf("index: build artifact: dimension must be positive")
	}
	if err := ctx.Err(); err != nil {
		return SnapshotManifest{}, nil, err
	}

	tx, err := db.ReadTx(ctx)
	if err != nil {
		return SnapshotManifest{}, nil, fmt.Errorf("index: begin artifact read transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var maxUpdatedSeq int64
	if err := tx.GetContext(ctx, &maxUpdatedSeq, `SELECT COALESCE(MAX(updated_seq), 0) FROM entries WHERE tenant_id = ?`, tenantID); err != nil {
		return SnapshotManifest{}, nil, fmt.Errorf("index: inspect fact sequence: %w", err)
	}
	if current {
		// Select the water level within this same read transaction, so a
		// concurrent writer cannot invalidate the chosen seq.
		if err := tx.GetContext(ctx, &factSeq, `SELECT COALESCE(MAX(seq), 0) FROM events WHERE tenant_id = ?`, tenantID); err != nil {
			return SnapshotManifest{}, nil, fmt.Errorf("index: inspect current event sequence: %w", err)
		}
		if strings.TrimSpace(indexVersion) == "" {
			indexVersion = fmt.Sprintf("idx-%d", factSeq)
		}
	}
	if strings.TrimSpace(indexVersion) == "" {
		return SnapshotManifest{}, nil, fmt.Errorf("index: build artifact: index_version is required")
	}
	if factSeq < maxUpdatedSeq {
		return SnapshotManifest{}, nil, fmt.Errorf("index: historical fact_seq %d is older than latest entry update %d; versioned rebuild is required", factSeq, maxUpdatedSeq)
	}

	eventTimes, err := loadEventTimes(ctx, tx, tenantID, factSeq)
	if err != nil {
		return SnapshotManifest{}, nil, err
	}
	relations, err := loadRelations(ctx, tx, tenantID, factSeq)
	if err != nil {
		return SnapshotManifest{}, nil, err
	}

	rows, err := tx.QueryxContext(ctx, `SELECT e.id, e.content_hash, e.path, e.section,
		e.block_idx, e.quote_prefix, e.quote_suffix, e.text, e.scope, e.project_id,
		e.status, e.source_type, e.version, e.source_ref, e.supersedes_id, e.created_seq,
		COALESCE(c.chunk_id, ''), COALESCE(v.embedding, X''), COALESCE(v.dim, 0)
		FROM entries e
		LEFT JOIN chunks c ON c.chunk_id = 'c_' || substr(e.id, 3) AND c.tenant_id = e.tenant_id
		LEFT JOIN vectors v ON v.chunk_id = c.chunk_id AND v.tenant_id = e.tenant_id
		WHERE e.tenant_id = ? AND e.status != 'deprecated' AND e.created_seq <= ? AND e.updated_seq <= ?
		ORDER BY e.path, e.version, e.block_idx, e.id`, tenantID, factSeq, factSeq)
	if err != nil {
		return SnapshotManifest{}, nil, fmt.Errorf("index: query entries: %w", err)
	}

	items := make([]Item, 0)
	entryByID := make(map[string]snapshotEntry)
	activeByPath := make(map[anchorKey][]anchor.Entry)
	docGroups := make(map[documentKey]*documentGroup)
	for rows.Next() {
		var entry snapshotEntry
		if err := rows.Scan(&entry.ID, &entry.ContentHash, &entry.Path, &entry.Section,
			&entry.BlockIdx, &entry.QuotePrefix, &entry.QuoteSuffix, &entry.Text, &entry.Scope,
			&entry.ProjectID, &entry.Status, &entry.SourceType, &entry.Version, &entry.SourceRef,
			&entry.SupersedesID, &entry.CreatedSeq, &entry.ChunkID, &entry.Embedding, &entry.Dim); err != nil {
			_ = rows.Close()
			return SnapshotManifest{}, nil, fmt.Errorf("index: scan entry: %w", err)
		}
		entryByID[entry.ID] = entry
		anchorEntry := anchor.Entry{
			ID: entry.ID, Path: entry.Path, Section: entry.Section, BlockIdx: int(entry.BlockIdx),
			Text: entry.Text, QuotePrefix: entry.QuotePrefix, QuoteSuffix: entry.QuoteSuffix,
			Status: entry.Status, Version: entry.Version,
		}
		if entry.Status == "active" || entry.Status == "pending" {
			key := anchorKey{projectID: entry.ProjectID, scope: entry.Scope, path: entry.Path}
			activeByPath[key] = append(activeByPath[key], anchorEntry)
		}

		docKey := documentKey{projectID: entry.ProjectID, scope: entry.Scope, path: entry.Path}
		group := docGroups[docKey]
		if group == nil {
			group = &documentGroup{doc: Document{
				Path:      entry.Path,
				TenantID:  tenantID,
				ProjectID: entry.ProjectID,
				Scope:     entry.Scope,
			}}
			docGroups[docKey] = group
		}
		group.entries = append(group.entries, entry)

		if entry.ChunkID == "" || entry.Dim == 0 {
			continue
		}
		if entry.Dim != int64(dimension) {
			_ = rows.Close()
			return SnapshotManifest{}, nil, fmt.Errorf("index: entry %s vector dimension %d does not match %d", entry.ID, entry.Dim, dimension)
		}
		vec := decodeFloat32LE(entry.Embedding)
		if len(vec) != dimension {
			_ = rows.Close()
			return SnapshotManifest{}, nil, fmt.Errorf("index: entry %s vector length %d does not match %d", entry.ID, len(vec), dimension)
		}
		items = append(items, Item{
			ChunkID:      entry.ChunkID,
			EntryID:      entry.ID,
			EvidenceID:   "ev_" + strings.TrimPrefix(entry.ChunkID, "c_"),
			Text:         entry.Text,
			Path:         entry.Path,
			Section:      entry.Section,
			BlockIdx:     int(entry.BlockIdx),
			QuotePrefix:  entry.QuotePrefix,
			QuoteSuffix:  entry.QuoteSuffix,
			Title:        artifactTitle(entry.Path, entry.Section),
			Status:       entry.Status,
			SourceType:   entry.SourceType,
			Scope:        entry.Scope,
			ProjectID:    entry.ProjectID,
			TenantID:     tenantID,
			SourceRef:    entry.SourceRef,
			SupersedesID: entry.SupersedesID,
			Version:      entry.Version,
			Date:         eventDate(eventTimes, entry.CreatedSeq),
			Vec:          vec,
			AnchorState:  "unknown",
		})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return SnapshotManifest{}, nil, fmt.Errorf("index: iterate entries: %w", err)
	}
	if err := rows.Close(); err != nil {
		return SnapshotManifest{}, nil, fmt.Errorf("index: close entries: %w", err)
	}

	applyRelations(items, relations)
	for i := range items {
		entry := entryByID[items[i].EntryID]
		key := anchorKey{projectID: entry.ProjectID, scope: entry.Scope, path: entry.Path}
		items[i].AnchorState = anchor.AnchorStateFor(anchor.Entry{
			ID: entry.ID, Path: entry.Path, Section: entry.Section, BlockIdx: int(entry.BlockIdx),
			Text: entry.Text, QuotePrefix: entry.QuotePrefix, QuoteSuffix: entry.QuoteSuffix,
			Status: entry.Status, Version: entry.Version,
		}, activeByPath[key])
	}

	documents := buildDocuments(tenantID, docGroups)
	currentDocuments := make(map[documentKey]Document)
	for _, doc := range documents {
		key := documentKey{projectID: doc.ProjectID, scope: doc.Scope, path: doc.Path}
		if current, ok := currentDocuments[key]; !ok || doc.Version > current.Version {
			currentDocuments[key] = doc
		}
	}
	for i := range items {
		key := documentKey{projectID: items[i].ProjectID, scope: items[i].Scope, path: items[i].Path}
		if doc, ok := currentDocuments[key]; ok {
			items[i].DocumentID = doc.DocID
			items[i].CurrentDocumentVersion = doc.Version
		}
	}

	artifact, err := json.Marshal(snapshotArtifact{
		SchemaVersion: SnapshotSchemaVersion,
		Items:         items,
		Documents:     documents,
	})
	if err != nil {
		return SnapshotManifest{}, nil, fmt.Errorf("index: marshal artifact: %w", err)
	}
	manifest := SnapshotManifest{
		TenantID:       tenantID,
		IndexVersion:   indexVersion,
		FactSeq:        factSeq,
		SchemaVersion:  SnapshotSchemaVersion,
		Checksum:       Checksum(artifact),
		ArtifactURI:    artifactURI,
		CreatedAt:      time.Now().UTC(),
		EmbeddingModel: embeddingModel,
		Dimension:      dimension,
	}
	return manifest, artifact, nil
}

type snapshotEntry struct {
	ID           string
	ContentHash  string
	Path         string
	Section      string
	BlockIdx     int64
	QuotePrefix  string
	QuoteSuffix  string
	Text         string
	Scope        string
	ProjectID    string
	Status       string
	SourceType   string
	Version      int64
	SourceRef    string
	SupersedesID string
	CreatedSeq   int64
	ChunkID      string
	Embedding    []byte
	Dim          int64
}

type snapshotRelation struct {
	RowID    int64  `db:"rowid"`
	FromID   string `db:"from_id"`
	Relation string `db:"relation"`
	ToID     string `db:"to_id"`
}

type anchorKey struct {
	projectID string
	scope     string
	path      string
}

type documentKey struct {
	projectID string
	scope     string
	path      string
}

type documentGroup struct {
	doc     Document
	entries []snapshotEntry
}

type documentBlockKey struct {
	section  string
	blockIdx int64
}

func buildDocuments(tenantID string, groups map[documentKey]*documentGroup) []Document {
	byID := make(map[string]Document)
	for _, group := range groups {
		currentVersion := int64(0)
		for _, entry := range group.entries {
			if (entry.Status == "active" || entry.Status == "pending") && entry.Version > currentVersion {
				currentVersion = entry.Version
			}
		}
		if currentVersion > 0 {
			doc := documentFromEntries(tenantID, group.doc, group.entries, currentVersion, true)
			byID[doc.DocID] = doc
		}
		versions := make(map[int64]bool)
		for _, entry := range group.entries {
			versions[entry.Version] = true
		}
		for version := range versions {
			if currentVersion > 0 && version >= currentVersion {
				continue
			}
			doc := documentFromEntries(tenantID, group.doc, group.entries, version, false)
			if doc.Text != "" {
				byID[doc.DocID] = doc
			}
		}
	}
	documents := make([]Document, 0, len(byID))
	for _, doc := range byID {
		documents = append(documents, doc)
	}
	sort.Slice(documents, func(i, j int) bool {
		if documents[i].Path != documents[j].Path {
			return documents[i].Path < documents[j].Path
		}
		if documents[i].Scope != documents[j].Scope {
			return documents[i].Scope < documents[j].Scope
		}
		if documents[i].Version != documents[j].Version {
			return documents[i].Version > documents[j].Version
		}
		return documents[i].ProjectID < documents[j].ProjectID
	})
	return documents
}

func documentFromEntries(tenantID string, base Document, entries []snapshotEntry, version int64, activeOnly bool) Document {
	latest := make(map[documentBlockKey]snapshotEntry)
	for _, entry := range entries {
		if entry.Version > version {
			continue
		}
		if activeOnly && entry.Status != "active" && entry.Status != "pending" {
			continue
		}
		key := documentBlockKey{section: entry.Section, blockIdx: entry.BlockIdx}
		if current, ok := latest[key]; !ok || entry.Version > current.Version || entry.Version == current.Version && entry.ID < current.ID {
			latest[key] = entry
		}
	}
	blocks := make([]snapshotEntry, 0, len(latest))
	for _, entry := range latest {
		blocks = append(blocks, entry)
	}
	sort.Slice(blocks, func(i, j int) bool {
		if blocks[i].BlockIdx != blocks[j].BlockIdx {
			return blocks[i].BlockIdx < blocks[j].BlockIdx
		}
		return blocks[i].ID < blocks[j].ID
	})
	texts := make([]string, len(blocks))
	for i := range blocks {
		texts[i] = blocks[i].Text
	}
	base.Version = version
	base.DocID = documentID(tenantID, base.ProjectID, base.Scope, base.Path, version)
	base.Text = strings.Join(texts, "\n\n")
	base.ContentHash = sha256Hex(base.Text)
	return base
}

func loadEventTimes(ctx context.Context, tx interface {
	SelectContext(context.Context, any, string, ...any) error
}, tenantID string, factSeq int64) (map[int64]int64, error) {
	var rows []struct {
		Seq    int64 `db:"seq"`
		WallTS int64 `db:"wall_ts"`
	}
	if err := tx.SelectContext(ctx, &rows, `SELECT seq, wall_ts FROM events WHERE tenant_id = ? AND seq <= ? ORDER BY seq`, tenantID, factSeq); err != nil {
		return nil, fmt.Errorf("index: query events: %w", err)
	}
	times := make(map[int64]int64, len(rows))
	for _, row := range rows {
		times[row.Seq] = row.WallTS
	}
	return times, nil
}

func loadRelations(ctx context.Context, tx interface {
	SelectContext(context.Context, any, string, ...any) error
}, tenantID string, factSeq int64) ([]snapshotRelation, error) {
	var rows []snapshotRelation
	if err := tx.SelectContext(ctx, &rows, `SELECT rowid, from_id, relation, to_id FROM relations
		WHERE tenant_id = ? AND created_seq <= ?
		ORDER BY CASE relation WHEN 'alias' THEN 0 WHEN 'duplicate' THEN 1 ELSE 2 END, to_id, rowid`, tenantID, factSeq); err != nil {
		return nil, fmt.Errorf("index: query relations: %w", err)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if pi, pj := relationPriority(rows[i].Relation), relationPriority(rows[j].Relation); pi != pj {
			return pi < pj
		}
		if rows[i].ToID != rows[j].ToID {
			return rows[i].ToID < rows[j].ToID
		}
		return rows[i].RowID < rows[j].RowID
	})
	return rows, nil
}

func relationPriority(relation string) int {
	switch relation {
	case "alias":
		return 0
	case "duplicate":
		return 1
	default:
		return 2
	}
}

func applyRelations(items []Item, relations []snapshotRelation) {
	byID := make(map[string]*Item, len(items))
	for i := range items {
		byID[items[i].EntryID] = &items[i]
	}
	canonicalSeen := make(map[string]bool)
	for _, relation := range relations {
		switch relation.Relation {
		case "alias", "duplicate":
			item := byID[relation.FromID]
			if item == nil || canonicalSeen[relation.FromID] || relation.ToID == "" || relation.ToID == item.EntryID {
				continue
			}
			item.CanonicalID = relation.ToID
			item.Alias = true
			canonicalSeen[relation.FromID] = true
		case "conflict":
			if item := byID[relation.FromID]; item != nil {
				item.Conflict = true
				item.ConflictWith = append(item.ConflictWith, relation.ToID)
			}
			if item := byID[relation.ToID]; item != nil {
				item.Conflict = true
				item.ConflictWith = append(item.ConflictWith, relation.FromID)
			}
		}
	}
	for i := range items {
		sort.Strings(items[i].ConflictWith)
		items[i].ConflictWith = uniqueSortedStrings(items[i].ConflictWith)
	}
}

func uniqueSortedStrings(values []string) []string {
	if len(values) < 2 {
		return values
	}
	out := values[:1]
	for _, value := range values[1:] {
		if value != out[len(out)-1] {
			out = append(out, value)
		}
	}
	return out
}

func eventDate(eventTimes map[int64]int64, seq int64) string {
	if seq <= 0 {
		return ""
	}
	wallTS, ok := eventTimes[seq]
	if !ok || wallTS <= 0 {
		return ""
	}
	return time.UnixMilli(wallTS).Format("2006-01-02")
}

func artifactTitle(path, section string) string {
	base := path
	if i := strings.LastIndexAny(base, "/\\"); i >= 0 {
		base = base[i+1:]
	}
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		base = base[:i]
	}
	return base + " " + section
}

func decodeFloat32LE(data []byte) []float32 {
	if len(data)%4 != 0 {
		return nil
	}
	values := make([]float32, len(data)/4)
	for i := range values {
		values[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[i*4 : i*4+4]))
	}
	return values
}

func documentID(tenantID, projectID, scope, path string, version int64) string {
	digest := sha256Hex(fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d", tenantID, projectID, scope, path, version))
	return "doc_" + digest[:24]
}
