package index

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
)

// SnapshotSchemaVersion 是当前 MemoryBackend 接受的 artifact schema 版本。
const SnapshotSchemaVersion = "1"

type snapshotKey struct {
	tenantID     string
	indexVersion string
}

// MemoryBackend 在内存中保留已加载快照，并原子切换 active 指针。
// recallEngine 按不可变 snapshot 缓存；请求期 policy 与可见性只保存在查询副本中。
type MemoryBackend struct {
	mu             sync.RWMutex
	active         *Snapshot
	activeByTenant map[string]*Snapshot
	loaded         map[snapshotKey]*Snapshot
	enginesMu      sync.Mutex
	engines        map[*Snapshot]*recallEngine
	cacheHits      atomic.Uint64
	cacheMisses    atomic.Uint64
}

var _ Backend = (*MemoryBackend)(nil)

// NewMemoryBackend 建空后端。
func NewMemoryBackend() *MemoryBackend {
	return &MemoryBackend{
		loaded:         make(map[snapshotKey]*Snapshot),
		activeByTenant: make(map[string]*Snapshot),
		engines:        make(map[*Snapshot]*recallEngine),
	}
}

// recallEngineForSnapshot 返回只读词法索引。构建期间持锁，保证并发首次查询只构建一次。
func (b *MemoryBackend) recallEngineForSnapshot(snapshot *Snapshot) *recallEngine {
	b.enginesMu.Lock()
	defer b.enginesMu.Unlock()
	if engine := b.engines[snapshot]; engine != nil {
		b.cacheHits.Add(1)
		return engine
	}
	b.cacheMisses.Add(1)
	engine := newRecallEngine(snapshot.Items, nil, nil)
	if b.engines == nil {
		b.engines = make(map[*Snapshot]*recallEngine)
	}
	b.engines[snapshot] = engine
	return engine
}

// CacheStats returns atomic recall-engine cache hit and miss counters.
func (b *MemoryBackend) CacheStats() (hits, misses uint64) {
	if b == nil {
		return 0, 0
	}
	return b.cacheHits.Load(), b.cacheMisses.Load()
}

// Active 返回最近激活的 snapshot；尚未加载时返回 nil。
func (b *MemoryBackend) Active() *Snapshot {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.active
}

// ActiveForTenant 返回指定租户的 active snapshot。
func (b *MemoryBackend) ActiveForTenant(tenantID string) *Snapshot {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.activeByTenant[tenantID]
}

// Checksum 返回 artifact 的 SHA-256 小写十六进制值。
func Checksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type snapshotArtifact struct {
	SchemaVersion string            `json:"schema_version"`
	Manifest      *SnapshotManifest `json:"manifest,omitempty"`
	Items         []Item            `json:"items"`
	Documents     []Document        `json:"documents"`
}

// Load 校验并加载快照，但不改变 active 指针。
func (b *MemoryBackend) Load(ctx context.Context, manifest SnapshotManifest, data []byte) (*Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(manifest.TenantID) == "" {
		return nil, fmt.Errorf("index: snapshot tenant_id is required")
	}
	if strings.TrimSpace(manifest.IndexVersion) == "" {
		return nil, fmt.Errorf("index: snapshot index_version is required")
	}
	if manifest.SchemaVersion != SnapshotSchemaVersion {
		return nil, fmt.Errorf("index: unsupported snapshot schema %q", manifest.SchemaVersion)
	}
	if manifest.Dimension <= 0 {
		return nil, fmt.Errorf("index: snapshot dimension must be positive")
	}
	if manifest.Checksum == "" {
		return nil, fmt.Errorf("index: snapshot checksum is required")
	}
	if got := Checksum(data); !strings.EqualFold(got, manifest.Checksum) {
		return nil, fmt.Errorf("index: snapshot checksum mismatch")
	}
	var artifact snapshotArtifact
	if err := json.Unmarshal(data, &artifact); err != nil {
		return nil, fmt.Errorf("index: decode snapshot: %w", err)
	}
	if artifact.SchemaVersion == "" {
		artifact.SchemaVersion = SnapshotSchemaVersion
	}
	if artifact.SchemaVersion != SnapshotSchemaVersion {
		return nil, fmt.Errorf("index: unsupported artifact schema %q", artifact.SchemaVersion)
	}
	if artifact.Manifest != nil {
		m := artifact.Manifest
		if m.TenantID != manifest.TenantID || m.IndexVersion != manifest.IndexVersion ||
			m.FactSeq != manifest.FactSeq || m.Dimension != manifest.Dimension ||
			m.EmbeddingModel != manifest.EmbeddingModel {
			return nil, fmt.Errorf("index: artifact manifest does not match requested manifest")
		}
	}
	snapshot := &Snapshot{Manifest: manifest, Items: artifact.Items, Documents: artifact.Documents}
	seen := make(map[string]struct{}, len(snapshot.Items))
	for i := range snapshot.Items {
		item := &snapshot.Items[i]
		if item.ChunkID == "" || item.EntryID == "" {
			return nil, fmt.Errorf("index: item %d missing chunk_id or entry_id", i)
		}
		if _, ok := seen[item.ChunkID]; ok {
			return nil, fmt.Errorf("index: duplicate chunk_id %q", item.ChunkID)
		}
		seen[item.ChunkID] = struct{}{}
		if item.TenantID == "" {
			item.TenantID = manifest.TenantID
		}
		if item.TenantID != manifest.TenantID {
			return nil, fmt.Errorf("index: item %q tenant mismatch", item.ChunkID)
		}
		if len(item.Vec) != manifest.Dimension {
			return nil, fmt.Errorf("index: item %q dimension %d does not match snapshot dimension %d", item.ChunkID, len(item.Vec), manifest.Dimension)
		}
	}
	for i := range snapshot.Documents {
		doc := &snapshot.Documents[i]
		if doc.DocID == "" {
			return nil, fmt.Errorf("index: document %d missing doc_id", i)
		}
		if doc.TenantID == "" {
			doc.TenantID = manifest.TenantID
		}
		if doc.TenantID != manifest.TenantID {
			return nil, fmt.Errorf("index: document %q tenant mismatch", doc.DocID)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	key := snapshotKey{tenantID: manifest.TenantID, indexVersion: manifest.IndexVersion}
	if existing, ok := b.loaded[key]; ok && existing.Manifest.Checksum != manifest.Checksum {
		return nil, fmt.Errorf("index: index_version %q already loaded with different checksum", manifest.IndexVersion)
	}
	b.loaded[key] = snapshot
	return snapshot, nil
}

// Activate 校验成功后原子切换 active；失败时保留旧 active。
func (b *MemoryBackend) Activate(ctx context.Context, manifest SnapshotManifest, data []byte) error {
	snapshot, err := b.Load(ctx, manifest, data)
	if err != nil {
		return err
	}
	b.mu.Lock()
	previous := b.activeByTenant[manifest.TenantID]
	b.active = snapshot
	b.activeByTenant[manifest.TenantID] = snapshot
	b.mu.Unlock()
	if previous != nil && previous != snapshot {
		b.enginesMu.Lock()
		delete(b.engines, previous)
		b.enginesMu.Unlock()
	}
	return nil
}

func (b *MemoryBackend) snapshotForSearch(req *indexv1.SearchRequest) (*Snapshot, error) {
	if req == nil || req.Context == nil {
		return nil, fmt.Errorf("index: search context is required")
	}
	if req.Context.TenantId == "" {
		return nil, fmt.Errorf("index: search tenant_id is required")
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	var snapshot *Snapshot
	if req.IndexVersion != nil {
		snapshot = b.loaded[snapshotKey{tenantID: req.Context.TenantId, indexVersion: *req.IndexVersion}]
		if snapshot == nil {
			return nil, fmt.Errorf("index: index version %q is not loaded", *req.IndexVersion)
		}
	} else {
		snapshot = b.activeByTenant[req.Context.TenantId]
	}
	if snapshot == nil {
		return nil, fmt.Errorf("index: no active snapshot")
	}
	if snapshot.Manifest.TenantID != req.Context.TenantId {
		return nil, fmt.Errorf("index: snapshot tenant mismatch")
	}
	return snapshot, nil
}

func (b *MemoryBackend) activeForContext(ctx *commonv1.RequestContext) (*Snapshot, error) {
	if ctx == nil || ctx.TenantId == "" {
		return nil, fmt.Errorf("index: request context tenant_id is required")
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	snapshot := b.activeByTenant[ctx.TenantId]
	if snapshot == nil {
		return nil, fmt.Errorf("index: no active snapshot")
	}
	if snapshot.Manifest.TenantID != ctx.TenantId {
		return nil, fmt.Errorf("index: snapshot tenant mismatch")
	}
	return snapshot, nil
}
