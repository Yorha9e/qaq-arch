package index

import (
	"context"
	"time"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
)

// Item 是参与检索的一个 chunk。
type Item struct {
	ChunkID                string    `json:"chunk_id"`
	EntryID                string    `json:"entry_id"`
	EvidenceID             string    `json:"evidence_id,omitempty"`
	Text                   string    `json:"text"`
	Path                   string    `json:"path"`
	Section                string    `json:"section"`
	BlockIdx               int       `json:"block_idx,omitempty"`
	QuotePrefix            string    `json:"quote_prefix,omitempty"`
	QuoteSuffix            string    `json:"quote_suffix,omitempty"`
	Title                  string    `json:"title"`
	Status                 string    `json:"status"`
	SourceType             string    `json:"source_type"`
	Scope                  string    `json:"scope"`
	ProjectID              string    `json:"project_id"`
	TenantID               string    `json:"tenant_id"`
	SourceRef              string    `json:"source_ref"`
	CanonicalID            string    `json:"canonical_id,omitempty"`
	SupersedesID           string    `json:"supersedes_id,omitempty"`
	Version                int64     `json:"version"`
	Date                   string    `json:"date,omitempty"`
	Vec                    []float32 `json:"vec"`
	Alias                  bool      `json:"alias,omitempty"`
	Conflict               bool      `json:"conflict,omitempty"`
	ConflictWith           []string  `json:"conflict_with,omitempty"`
	AnchorState            string    `json:"anchor_state,omitempty"`
	DocumentID             string    `json:"document_id,omitempty"`
	CurrentDocumentVersion int64     `json:"current_document_version,omitempty"`
}

// Document 是规范化后的完整文档。
type Document struct {
	DocID       string `json:"doc_id"`
	Path        string `json:"path"`
	Version     int64  `json:"version"`
	Text        string `json:"text"`
	ContentHash string `json:"content_hash"`
	TenantID    string `json:"tenant_id"`
	ProjectID   string `json:"project_id"`
	Scope       string `json:"scope"`
}

// SnapshotManifest 是索引 artifact 的最小清单。
type SnapshotManifest struct {
	TenantID       string    `json:"tenant_id"`
	IndexVersion   string    `json:"index_version"`
	FactSeq        int64     `json:"fact_seq"`
	SchemaVersion  string    `json:"schema_version"`
	Checksum       string    `json:"checksum"`
	ArtifactURI    string    `json:"artifact_uri"`
	CreatedAt      time.Time `json:"created_at"`
	EmbeddingModel string    `json:"embedding_model"`
	Dimension      int       `json:"dimension"`
}

// Snapshot 是已校验、不可变的索引快照。
type Snapshot struct {
	Manifest  SnapshotManifest `json:"manifest"`
	Items     []Item           `json:"items"`
	Documents []Document       `json:"documents"`
}

// Backend 是 qaq-index 的存储与检索边界。
type Backend interface {
	Load(context.Context, SnapshotManifest, []byte) (*Snapshot, error)
	Active() *Snapshot
	Search(context.Context, *indexv1.SearchRequest) (*indexv1.SearchResponse, error)
	FetchEvidence(context.Context, *indexv1.FetchEvidenceRequest) (*indexv1.FetchEvidenceResponse, error)
	FetchDocument(context.Context, *indexv1.FetchDocumentRequest) (*indexv1.FetchDocumentResponse, error)
	Activate(context.Context, SnapshotManifest, []byte) error
}
