package parity

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/index"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

type goldenEntry struct {
	ID             string `json:"id"`
	ContentHash    string `json:"content_hash"`
	Path           string `json:"path"`
	Section        string `json:"section"`
	BlockIdx       int    `json:"block_idx"`
	QuotePrefix    string `json:"quote_prefix"`
	QuoteSuffix    string `json:"quote_suffix"`
	Text           string `json:"text"`
	Scope          string `json:"scope"`
	ProjectID      string `json:"project_id"`
	Status         string `json:"status"`
	SourceType     string `json:"source_type"`
	SourceFileHash string `json:"source_file_hash"`
	Version        int    `json:"version"`
	SupersedesID   string `json:"supersedes_id"`
	CreatedSeq     int64  `json:"created_seq"`
	UpdatedSeq     int64  `json:"updated_seq"`
}

type goldenChunk struct {
	ChunkID   string   `json:"chunk_id"`
	Text      string   `json:"text"`
	EntryIDs  []string `json:"entry_ids"`
	ProjectID string   `json:"project_id"`
	Scope     string   `json:"scope"`
	Status    string   `json:"status"`
}

type goldenVector struct {
	ChunkID   string `json:"chunk_id"`
	Embedding string `json:"embedding_base64"`
	Dim       int    `json:"dim"`
}

type goldenRelation struct {
	FromID   string `json:"from_id"`
	Relation string `json:"relation"`
	ToID     string `json:"to_id"`
}

type goldenEvent struct {
	Seq      int64  `json:"seq"`
	WallTS   int64  `json:"wall_ts"`
	Actor    string `json:"actor"`
	Payload  string `json:"payload"`
	PrevHash string `json:"prev_hash"`
	Hash     string `json:"hash"`
}

type goldenCorpus struct {
	Entries   []goldenEntry    `json:"entries"`
	Chunks    []goldenChunk    `json:"chunks"`
	Vectors   []goldenVector   `json:"vectors"`
	Relations []goldenRelation `json:"relations"`
	Events    []goldenEvent    `json:"events"`
}

type goldenCandidate struct {
	ChunkID      string   `json:"chunk_id"`
	EntryID      string   `json:"entry_id"`
	Rank         int      `json:"rank"`
	Sim          float64  `json:"sim"`
	RRF          float64  `json:"rrf"`
	BM25         float64  `json:"bm25"`
	MatchedBy    []string `json:"matched_by"`
	Qualified    bool     `json:"qualified"`
	Status       string   `json:"status"`
	Version      int64    `json:"version"`
	Date         string   `json:"date"`
	SourceType   string   `json:"source_type"`
	Scope        string   `json:"scope"`
	ProjectID    string   `json:"project_id"`
	SourceRef    string   `json:"source_ref"`
	CanonicalID  string   `json:"canonical_id"`
	Alias        bool     `json:"alias"`
	FoldedInto   string   `json:"folded_into"`
	Conflict     bool     `json:"conflict"`
	ConflictWith []string `json:"conflict_with"`
	AnchorState  string   `json:"anchor_state"`
}

type goldenHitMeta struct {
	Status       string   `json:"status"`
	SourceType   string   `json:"source_type"`
	Auth         float64  `json:"auth"`
	AnchorState  string   `json:"anchor_state"`
	Scope        string   `json:"scope"`
	ProjectID    string   `json:"project_id"`
	Conflict     bool     `json:"conflict"`
	ConflictWith []string `json:"conflict_with"`
	Alias        bool     `json:"alias"`
	CanonicalID  string   `json:"canonical_id"`
	Version      int      `json:"version"`
	SourceRef    string   `json:"source_ref"`
	Date         string   `json:"date"`
	MatchedBy    []string `json:"matched_by"`
	RRF          float64  `json:"rrf"`
	BM25         float64  `json:"bm25"`
	Qualified    bool     `json:"qualified"`
}

type goldenHit struct {
	ChunkID string        `json:"chunk_id"`
	EntryID string        `json:"entry_id"`
	Text    string        `json:"text"`
	Sim     float64       `json:"sim"`
	Meta    goldenHitMeta `json:"meta"`
}

type goldenQuery struct {
	ID            string            `json:"id"`
	Query         string            `json:"query"`
	ProjectID     string            `json:"project_id"`
	Scope         string            `json:"scope"`
	K             int               `json:"k"`
	MinSim        float64           `json:"min_sim"`
	PoolSize      int               `json:"pool_size"`
	Folded        int               `json:"folded"`
	RawCandidates []goldenCandidate `json:"raw_candidates"`
	HitsAll       []goldenHit       `json:"hits_all"`
	HitsQualified []goldenHit       `json:"hits_qualified"`
}

type goldenDocument struct {
	Corpus  goldenCorpus  `json:"corpus"`
	Queries []goldenQuery `json:"queries"`
}

func TestGoldenParity(t *testing.T) {
	oldLocal := time.Local
	time.Local = time.UTC
	defer func() { time.Local = oldLocal }()

	data, err := os.ReadFile(filepath.Join("golden", "golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document goldenDocument
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db, err := store.OpenRW(filepath.Join(t.TempDir(), "parity.db"), 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	loadCorpus(t, db, document.Corpus)
	maxSeq := int64(0)
	for _, event := range document.Corpus.Events {
		if event.Seq > maxSeq {
			maxSeq = event.Seq
		}
	}
	manifest, artifact, err := index.BuildArtifact(ctx, db, "internal", "golden", "golden.json", "legacy-stub", 16, maxSeq)
	if err != nil {
		t.Fatal(err)
	}
	backend := index.NewMemoryBackend()
	if err := backend.Activate(ctx, manifest, artifact); err != nil {
		t.Fatal(err)
	}
	embedder := &legacyStubEmbedder{dim: 16, kw: map[string]int{
		"构建": 0, "超时": 1, "评审": 2, "日志": 3, "发布": 4, "灾备": 5,
	}}

	for _, query := range document.Queries {
		t.Run(query.ID, func(t *testing.T) {
			vector, err := embedder.Embed(ctx, query.Query)
			if err != nil {
				t.Fatal(err)
			}
			visibility := &commonv1.VisibilityContext{IncludeGlobal: query.Scope == "" || query.Scope == "global"}
			if query.Scope != "" {
				visibility.Scopes = []string{query.Scope}
			}
			response, err := backend.Search(ctx, &indexv1.SearchRequest{
				Context: &commonv1.RequestContext{
					TenantId: "internal", ActorOrServiceIdentity: "golden", RequestId: "parity-" + query.ID,
					TraceId: "trace-" + query.ID, PolicyId: "default", PolicyVersion: "1", ConfigHash: "parity",
					ProjectId: query.ProjectID, SchemaVersion: "1",
				},
				QueryText: query.Query, QueryVec: vector, EmbeddingModel: "legacy-stub", Dimension: 16,
				PolicyId: "default", PolicyVersion: "1", ConfigHash: "parity",
				RecallPolicy: &commonv1.RecallPolicy{
					Dense: true, Bm25: true, Entity: true, Title: true, Time: true,
					PerChannelK: 20, RrfK: 60, PoolCap: 40, Bm25QualifiedRank: 5,
				},
				MinSim:     &query.MinSim,
				Visibility: visibility, K: int32(query.K),
				IncludeRawCandidates: true, SchemaVersion: "1",
			})
			if err != nil {
				t.Fatal(err)
			}
			if int(response.PoolSize) != query.PoolSize || int(response.Folded) != query.Folded {
				t.Fatalf("pool_size/folded = %d/%d, want %d/%d", response.PoolSize, response.Folded, query.PoolSize, query.Folded)
			}
			compareRawCandidates(t, query.RawCandidates, response.RawCandidates)
			compareRepresentatives(t, query.HitsQualified, response.Representatives)
		})
	}
}

func loadCorpus(t *testing.T, db *store.DB, corpus goldenCorpus) {
	t.Helper()
	ctx := context.Background()
	maxSeq := int64(0)
	for _, event := range corpus.Events {
		if event.Seq > maxSeq {
			maxSeq = event.Seq
		}
	}
	for _, entry := range corpus.Entries {
		if _, err := db.RW().ExecContext(ctx, `INSERT INTO entries
			(id, tenant_id, content_hash, path, section, block_idx, quote_prefix, quote_suffix, text,
			 scope, project_id, status, source_type, source_file_hash, version, supersedes_id,
			 source_ref, created_seq, updated_seq)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			entry.ID, "internal", entry.ContentHash, entry.Path, entry.Section, entry.BlockIdx,
			entry.QuotePrefix, entry.QuoteSuffix, entry.Text, entry.Scope, entry.ProjectID, entry.Status,
			entry.SourceType, entry.SourceFileHash, entry.Version, entry.SupersedesID,
			sourceRef(entry.Path, entry.Section, entry.BlockIdx), entry.CreatedSeq, entry.UpdatedSeq); err != nil {
			t.Fatalf("insert entry %s: %v", entry.ID, err)
		}
	}
	for _, chunk := range corpus.Chunks {
		entryIDs, _ := json.Marshal(chunk.EntryIDs)
		if _, err := db.RW().ExecContext(ctx, `INSERT INTO chunks
			(chunk_id, tenant_id, text, entry_ids, project_id, scope, status) VALUES(?,?,?,?,?,?,?)`,
			chunk.ChunkID, "internal", chunk.Text, string(entryIDs), chunk.ProjectID, chunk.Scope, chunk.Status); err != nil {
			t.Fatalf("insert chunk %s: %v", chunk.ChunkID, err)
		}
	}
	for _, vector := range corpus.Vectors {
		data, err := base64.StdEncoding.DecodeString(vector.Embedding)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.RW().ExecContext(ctx, `INSERT INTO vectors(chunk_id, tenant_id, embedding, dim) VALUES(?,?,?,?)`, vector.ChunkID, "internal", data, vector.Dim); err != nil {
			t.Fatalf("insert vector %s: %v", vector.ChunkID, err)
		}
	}
	for _, relation := range corpus.Relations {
		if _, err := db.RW().ExecContext(ctx, `INSERT INTO relations(tenant_id, from_id, relation, to_id, created_seq) VALUES(?,?,?,?,?)`,
			"internal", relation.FromID, relation.Relation, relation.ToID, maxSeq); err != nil {
			t.Fatalf("insert relation %s: %v", relation.FromID, err)
		}
	}
	for _, event := range corpus.Events {
		if _, err := db.RW().ExecContext(ctx, `INSERT INTO events(tenant_id, seq, wall_ts, actor, payload, prev_hash, hash) VALUES(?,?,?,?,?,?,?)`,
			"internal", event.Seq, event.WallTS, event.Actor, []byte(event.Payload), event.PrevHash, event.Hash); err != nil {
			t.Fatalf("insert event %d: %v", event.Seq, err)
		}
	}
}

func compareRawCandidates(t *testing.T, expected []goldenCandidate, actual []*indexv1.RawCandidate) {
	t.Helper()
	if len(expected) != len(actual) {
		t.Fatalf("raw candidate count = %d, want %d", len(actual), len(expected))
	}
	for i := range expected {
		want := expected[i]
		got := actual[i]
		if got == nil {
			t.Fatalf("raw candidate %d is nil", i)
		}
		if got.ChunkId != want.ChunkID || got.EntryId != want.EntryID || int(got.Rank) != want.Rank {
			t.Fatalf("raw identity[%d] = %+v, want %+v", i, got, want)
		}
		assertFloat(t, "sim", got.Sim, want.Sim, 1e-9)
		assertFloat(t, "rrf", got.Rrf, want.RRF, 1e-12)
		assertFloat(t, "bm25", got.Bm25, want.BM25, 1e-9)
		assertStrings(t, "matched_by", got.MatchedBy, want.MatchedBy)
		if got.Qualified != want.Qualified || got.Status != want.Status || got.Version != want.Version || got.Date != want.Date {
			t.Fatalf("raw qualification/meta[%d] = %+v, want %+v", i, got, want)
		}
		if got.SourceType != want.SourceType || got.Scope != want.Scope || got.ProjectId != want.ProjectID || got.SourceRef != want.SourceRef {
			t.Fatalf("raw source[%d] = %+v, want %+v", i, got, want)
		}
		if got.CanonicalId != want.CanonicalID || got.Alias != want.Alias || got.FoldedInto != want.FoldedInto || got.Conflict != want.Conflict || got.AnchorState != want.AnchorState {
			t.Fatalf("raw governance[%d] = %+v, want %+v", i, got, want)
		}
		assertStrings(t, "conflict_with", got.ConflictWith, want.ConflictWith)
	}
}

func compareRepresentatives(t *testing.T, expected []goldenHit, actual []*indexv1.Representative) {
	t.Helper()
	if len(expected) != len(actual) {
		t.Fatalf("representative count = %d, want %d", len(actual), len(expected))
	}
	for i := range expected {
		want := expected[i]
		got := actual[i]
		if got == nil {
			t.Fatalf("representative %d is nil", i)
		}
		if got.ChunkId != want.ChunkID || got.EntryId != want.EntryID || got.Text != want.Text {
			t.Fatalf("representative identity/text[%d] = %+v, want %+v", i, got, want)
		}
		assertFloat(t, "sim", got.Sim, want.Sim, 1e-9)
		assertStrings(t, "matched_by", got.MatchedBy, want.Meta.MatchedBy)
		if got.Qualified != want.Meta.Qualified || got.Status != want.Meta.Status || got.Version != int64(want.Meta.Version) || got.Date != want.Meta.Date {
			t.Fatalf("representative qualification/meta[%d] = %+v, want %+v", i, got, want.Meta)
		}
		if got.SourceType != want.Meta.SourceType || got.Scope != want.Meta.Scope || got.ProjectId != want.Meta.ProjectID || got.SourceRef != want.Meta.SourceRef {
			t.Fatalf("representative source[%d] = %+v, want %+v", i, got, want.Meta)
		}
		if got.CanonicalId != want.Meta.CanonicalID || got.Alias != want.Meta.Alias || got.Conflict != want.Meta.Conflict || got.AnchorState != want.Meta.AnchorState {
			t.Fatalf("representative governance[%d] = %+v, want %+v", i, got, want.Meta)
		}
		assertStrings(t, "conflict_with", got.ConflictWith, want.Meta.ConflictWith)
	}
}

func assertFloat(t *testing.T, name string, got, want, tolerance float64) {
	t.Helper()
	if math.Abs(got-want) > tolerance {
		t.Fatalf("%s = %.17g, want %.17g (tolerance %g)", name, got, want, tolerance)
	}
}

func assertStrings(t *testing.T, name string, got, want []string) {
	t.Helper()
	got = uniqueStrings(got)
	want = uniqueStrings(want)
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func sourceRef(path, section string, block int) string {
	return fmt.Sprintf("%s#%s~%d", path, section, block)
}

type legacyStubEmbedder struct {
	dim int
	kw  map[string]int
}

func (s *legacyStubEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	vector := make([]float32, s.dim)
	for keyword, dimension := range s.kw {
		if strings.Contains(text, keyword) {
			vector[dimension]++
		}
	}
	var norm float64
	for _, value := range vector {
		norm += float64(value) * float64(value)
	}
	if norm == 0 {
		vector[0] = 0.001
		norm = 1e-6
	}
	norm = math.Sqrt(norm)
	for i := range vector {
		vector[i] = float32(float64(vector[i]) / norm)
	}
	return vector, nil
}

func encodeFloat32LE(values []float32) []byte {
	data := make([]byte, 4*len(values))
	for i, value := range values {
		binary.LittleEndian.PutUint32(data[i*4:i*4+4], math.Float32bits(value))
	}
	return data
}
