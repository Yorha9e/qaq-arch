//go:build legacygolden

package server

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/Yorha9e/qaq-agent/internal/anchor"
	"github.com/Yorha9e/qaq-agent/internal/model"
	"github.com/Yorha9e/qaq-agent/internal/store"
	"github.com/Yorha9e/qaq-agent/internal/vector"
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

type goldenHit struct {
	ChunkID string        `json:"chunk_id"`
	EntryID string        `json:"entry_id"`
	Text    string        `json:"text"`
	Sim     float64       `json:"sim"`
	Meta    model.HitMeta `json:"meta"`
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

func TestExportM2Golden(t *testing.T) {
	output := os.Getenv("QAQ_GOLDEN_OUT")
	if output == "" {
		output = filepath.Join("..", "..", "qaq-arch", "tests", "parity", "golden", "golden.json")
	}
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		t.Fatal(err)
	}

	svc := newTestService(t)
	svc.cfg.Retrieval.MinSim = 0.55
	ctx := context.Background()
	claims := Claims{Identity: "golden", Global: true, All: true}
	alphaV1 := "# 构建\n构建命令 make build\n\n# 超时\n超时 timeout 60 秒\n\n# 版本\n版本 v1.2.3 发布\n\n# 日期\n日期 2024-03-15 生效\n"
	alphaV2 := "# 构建\n构建命令 make build new\n\n# 超时\n超时 timeout 60 秒\n\n# 版本\n版本 v1.2.3 发布\n\n# 日期\n日期 2024-03-15 生效\n"
	beta := "# 评审\n评审 rate-limit 日志\n"
	gamma := "# 构建\n构建命令 make build\n"
	for _, item := range []model.IngestRequest{
		{Path: "docs/alpha.md", Format: "md", Content: alphaV1, Scope: "project:proj-alpha", ProjectID: "proj-alpha", SourceType: "formal"},
		{Path: "docs/beta.md", Format: "md", Content: beta, Scope: "project:proj-alpha", ProjectID: "proj-alpha", SourceType: "meeting"},
		{Path: "docs/gamma.md", Format: "md", Content: gamma, Scope: "project:proj-beta", ProjectID: "proj-beta", SourceType: "project_doc"},
		{Path: "docs/alpha.md", Format: "md", Content: alphaV2, Scope: "project:proj-alpha", ProjectID: "proj-alpha", SourceType: "formal"},
	} {
		if _, err := svc.Ingest(ctx, claims, item); err != nil {
			t.Fatalf("ingest %s: %v", item.Path, err)
		}
	}

	entries, err := svc.store.AllEntries()
	if err != nil {
		t.Fatal(err)
	}
	byPath := make(map[string][]store.EntryRow)
	for _, entry := range entries {
		byPath[entry.Path] = append(byPath[entry.Path], entry)
	}
	activeAlpha := latestActive(byPath["docs/alpha.md"])
	betaEntries := byPath["docs/beta.md"]
	gammaEntries := byPath["docs/gamma.md"]
	if activeAlpha == nil || len(betaEntries) == 0 || len(gammaEntries) == 0 {
		t.Fatalf("missing fixture entries: alpha=%v beta=%d gamma=%d", activeAlpha, len(betaEntries), len(gammaEntries))
	}
	if err := svc.store.AddRelation(betaEntries[0].ID, "conflict", activeAlpha.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.AddRelation(activeAlpha.ID, "conflict", betaEntries[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.AddRelation(gammaEntries[0].ID, "alias", activeAlpha.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.LoadIndex(); err != nil {
		t.Fatal(err)
	}

	document := goldenDocument{Corpus: exportCorpus(t, svc)}
	queries := []struct {
		id        string
		query     string
		projectID string
		scope     string
		k         int
	}{
		{id: "mixed", query: "构建 超时", k: 20},
		{id: "entity", query: "rate-limit", k: 20},
		{id: "version", query: "v1.2.3 发布", k: 20},
		{id: "date", query: "2024-03-15 生效", k: 20},
		{id: "latest", query: "最新的规则", k: 20},
		{id: "project", query: "构建", projectID: "proj-alpha", k: 20},
		{id: "small-k", query: "构建 超时 rate-limit", k: 3},
	}
	for _, query := range queries {
		filter, err := vector.ParseFilter(json.RawMessage(fmt.Sprintf(`{"project_id":%q,"scope":%q}`, query.projectID, query.scope)))
		if err != nil {
			t.Fatal(err)
		}
		qvec, err := svc.embed.Embed(ctx, query.query)
		if err != nil {
			t.Fatal(err)
		}
		pool := svc.multiRecall(query.query, qvec, claims, filter, query.k)
		response, err := svc.Retrieve(ctx, claims, model.RetrieveRequest{Query: query.query, Filter: json.RawMessage(fmt.Sprintf(`{"project_id":%q,"scope":%q}`, query.projectID, query.scope)), K: query.k})
		if err != nil {
			t.Fatalf("retrieve %s: %v", query.id, err)
		}
		exported := exportQuery(t, svc, query.id, query.query, query.projectID, query.scope, query.k, svc.cfg.Retrieval.MinSim, pool, response)
		document.Queries = append(document.Queries, exported)
	}

	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(output, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("golden written: %s", output)
}

func latestActive(entries []store.EntryRow) *store.EntryRow {
	for i := range entries {
		if entries[i].Status == "active" || entries[i].Status == "pending" {
			return &entries[i]
		}
	}
	return nil
}

func exportCorpus(t *testing.T, svc *Service) goldenCorpus {
	t.Helper()
	entries, err := svc.store.AllEntries()
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := svc.store.AllChunks()
	if err != nil {
		t.Fatal(err)
	}
	vectorIDs, err := svc.store.AllVectorChunkIDs()
	if err != nil {
		t.Fatal(err)
	}
	relations, err := svc.store.AllRelations()
	if err != nil {
		t.Fatal(err)
	}
	events, err := svc.store.LoadEventsSince(0)
	if err != nil {
		t.Fatal(err)
	}
	corpus := goldenCorpus{}
	for _, entry := range entries {
		corpus.Entries = append(corpus.Entries, goldenEntry{
			ID: entry.ID, ContentHash: entry.ContentHash, Path: entry.Path, Section: entry.Section,
			BlockIdx: entry.BlockIdx, QuotePrefix: entry.QuotePrefix, QuoteSuffix: entry.QuoteSuffix,
			Text: entry.Text, Scope: entry.Scope, ProjectID: entry.ProjectID, Status: entry.Status,
			SourceType: entry.SourceType, SourceFileHash: entry.SourceFileHash, Version: entry.Version,
			SupersedesID: entry.SupersedesID, CreatedSeq: entry.CreatedSeq, UpdatedSeq: entry.UpdatedSeq,
		})
	}
	for _, chunk := range chunks {
		corpus.Chunks = append(corpus.Chunks, goldenChunk{
			ChunkID: chunk.ChunkID, Text: chunk.Text, EntryIDs: chunk.EntryIDList(), ProjectID: chunk.ProjectID,
			Scope: chunk.Scope, Status: chunk.Status,
		})
	}
	for _, chunkID := range vectorIDs {
		vector, err := svc.store.GetVector(chunkID)
		if err != nil {
			t.Fatal(err)
		}
		corpus.Vectors = append(corpus.Vectors, goldenVector{
			ChunkID: chunkID, Embedding: base64.StdEncoding.EncodeToString(encodeFloat32LE(vector)), Dim: len(vector),
		})
	}
	for _, relation := range relations {
		corpus.Relations = append(corpus.Relations, goldenRelation{FromID: relation.FromID, Relation: relation.Relation, ToID: relation.ToID})
	}
	for _, event := range events {
		corpus.Events = append(corpus.Events, goldenEvent{
			Seq: event.Seq, WallTS: event.WallTs, Actor: event.Actor, Payload: event.Payload,
			PrevHash: event.PrevHash, Hash: event.Hash,
		})
	}
	sort.Slice(corpus.Entries, func(i, j int) bool { return corpus.Entries[i].ID < corpus.Entries[j].ID })
	sort.Slice(corpus.Chunks, func(i, j int) bool { return corpus.Chunks[i].ChunkID < corpus.Chunks[j].ChunkID })
	sort.Slice(corpus.Vectors, func(i, j int) bool { return corpus.Vectors[i].ChunkID < corpus.Vectors[j].ChunkID })
	return corpus
}

func exportQuery(t *testing.T, svc *Service, id, query, projectID, scope string, k int, minSim float64, pool fusedPool, response model.RetrieveResponse) goldenQuery {
	t.Helper()
	conflicts, err := svc.store.ConflictPairs()
	if err != nil {
		t.Fatal(err)
	}
	actives, err := svc.activeByPath()
	if err != nil {
		t.Fatal(err)
	}
	tsCache := map[int64]int64{}
	foldedInto := make(map[string]string)
	type foldCandidate struct {
		entry   *store.EntryRow
		gid     string
		isAlias bool
	}
	candidates := make([]foldCandidate, 0, len(pool.scored))
	representatives := make(map[string]int)
	for _, scored := range pool.scored {
		entry, err := svc.store.GetEntryByID(chunkEntryID(scored.Item.ID))
		if err != nil || entry == nil {
			continue
		}
		canonicalID, _, _ := svc.store.CanonicalOf(entry.ID)
		isAlias := canonicalID != "" && canonicalID != entry.ID
		gid := entry.ID
		if isAlias {
			gid = canonicalID
		}
		index := len(candidates)
		candidates = append(candidates, foldCandidate{entry: entry, gid: gid, isAlias: isAlias})
		if previous, ok := representatives[gid]; ok {
			if candidates[previous].isAlias && !isAlias {
				representatives[gid] = index
			}
		} else {
			representatives[gid] = index
		}
	}
	for index, candidate := range candidates {
		if representatives[candidate.gid] != index {
			foldedInto[chunkEntryIDForEntry(candidate.entry)] = chunkEntryIDForEntry(candidates[representatives[candidate.gid]].entry)
		}
	}

	exported := goldenQuery{ID: id, Query: query, ProjectID: projectID, Scope: scope, K: k, MinSim: minSim, PoolSize: response.PoolSize, Folded: response.Folded}
	for rank, scored := range pool.scored {
		entry, err := svc.store.GetEntryByID(chunkEntryID(scored.Item.ID))
		if err != nil || entry == nil {
			continue
		}
		canonicalID, _, _ := svc.store.CanonicalOf(entry.ID)
		isAlias := canonicalID != "" && canonicalID != entry.ID
		partners := conflicts[entry.ID]
		exported.RawCandidates = append(exported.RawCandidates, goldenCandidate{
			ChunkID: scored.Item.ID, EntryID: entry.ID, Rank: rank + 1, Sim: scored.Sim,
			RRF: pool.rrf[scored.Item.ID], BM25: pool.bm25[scored.Item.ID],
			MatchedBy: append([]string(nil), pool.matchedBy[scored.Item.ID]...),
			Qualified: pool.qualified(scored.Sim, minSim, scored.Item.ID),
			Status:    entry.Status, Version: int64(entry.Version), Date: svc.entryDate(entry, tsCache),
			SourceType: entry.SourceType, Scope: entry.Scope, ProjectID: entry.ProjectID,
			SourceRef: anchor.MakeRef(entry.Path, entry.Section, entry.BlockIdx), CanonicalID: canonicalID,
			Alias: isAlias, FoldedInto: foldedInto[scored.Item.ID], Conflict: len(partners) > 0,
			ConflictWith: append([]string(nil), partners...), AnchorState: anchorStateFor(entry, actives),
		})
	}
	for _, hit := range response.Hits {
		converted := goldenHit{ChunkID: hit.ChunkID, EntryID: hit.EntryIDs[0], Text: hit.Text, Sim: hit.Sim, Meta: hit.Meta}
		exported.HitsAll = append(exported.HitsAll, converted)
		if hit.Meta.Qualified {
			exported.HitsQualified = append(exported.HitsQualified, converted)
		}
	}
	return exported
}

func chunkEntryIDForEntry(entry *store.EntryRow) string {
	return "c_" + entry.ID[2:]
}

func encodeFloat32LE(values []float32) []byte {
	data := make([]byte, 4*len(values))
	for i, value := range values {
		bits := math.Float32bits(value)
		binary.LittleEndian.PutUint32(data[i*4:i*4+4], bits)
	}
	return data
}
