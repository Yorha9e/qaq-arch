package index

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"google.golang.org/protobuf/proto"
)

const (
	defaultMinSim            = 0.55
	defaultPerChannelK       = 20
	defaultRRFK              = 60
	defaultPoolCap           = 40
	defaultBM25QualifiedRank = 5
	bm25K1                   = 1.2
	bm25B                    = 0.75
)

type recallDoc struct {
	item     Item
	tokens   []string
	tf       map[string]int
	entities map[string]bool
	titleSet map[string]bool
}

// recallEngine 的派生结构只读；policy 与 visible 在每次查询的浅拷贝上设置。
type recallEngine struct {
	docs      map[string]*recallDoc
	order     []string
	entityInv map[string][]string
	titleInv  map[string][]string
	bm25Inv   map[string][]string
	df        map[string]int
	totalLen  int
	docCount  int
	policy    *commonv1.RecallPolicy
	minSim    float64
	visible   func(Item) bool
}

func defaultRecallPolicy() *commonv1.RecallPolicy {
	return &commonv1.RecallPolicy{
		Dense: true, Bm25: true, Entity: true, Title: true, Time: true,
		PerChannelK: defaultPerChannelK, RrfK: defaultRRFK, PoolCap: defaultPoolCap,
		Bm25QualifiedRank: defaultBM25QualifiedRank,
	}
}

func normalizeRecallPolicy(policy *commonv1.RecallPolicy) *commonv1.RecallPolicy {
	if policy == nil {
		return defaultRecallPolicy()
	}
	normalized := proto.Clone(policy).(*commonv1.RecallPolicy)
	if normalized.PerChannelK <= 0 {
		normalized.PerChannelK = defaultPerChannelK
	}
	if normalized.RrfK <= 0 {
		normalized.RrfK = defaultRRFK
	}
	if normalized.PoolCap <= 0 {
		normalized.PoolCap = defaultPoolCap
	}
	if normalized.Bm25QualifiedRank <= 0 {
		normalized.Bm25QualifiedRank = defaultBM25QualifiedRank
	}
	return normalized
}

func newRecallEngine(items []Item, policy *commonv1.RecallPolicy, visible func(Item) bool) *recallEngine {
	e := &recallEngine{
		docs:      make(map[string]*recallDoc, len(items)),
		order:     make([]string, 0, len(items)),
		entityInv: make(map[string][]string),
		titleInv:  make(map[string][]string),
		bm25Inv:   make(map[string][]string),
		df:        make(map[string]int),
		policy:    normalizeRecallPolicy(policy),
		minSim:    defaultMinSim,
		visible:   visible,
	}
	for _, item := range items {
		tokens := tokenize(item.Text)
		tf := make(map[string]int, len(tokens))
		for _, token := range tokens {
			tf[token]++
		}
		doc := &recallDoc{
			item:     item,
			tokens:   tokens,
			tf:       tf,
			entities: extractEntities(item.Text),
			titleSet: tokenSet(titleText(item)),
		}
		e.docs[item.ChunkID] = doc
		e.order = append(e.order, item.ChunkID)
		e.docCount++
		e.totalLen += len(tokens)
		for entity := range doc.entities {
			e.entityInv[entity] = append(e.entityInv[entity], item.ChunkID)
		}
		for token := range doc.titleSet {
			e.titleInv[token] = append(e.titleInv[token], item.ChunkID)
		}
		for token := range tf {
			e.bm25Inv[token] = append(e.bm25Inv[token], item.ChunkID)
			e.df[token]++
		}
	}
	return e
}

func (e *recallEngine) perChannelK() int {
	if e.policy != nil && e.policy.PerChannelK > 0 {
		return int(e.policy.PerChannelK)
	}
	return defaultPerChannelK
}

func (e *recallEngine) isVisible(item Item) bool {
	return e.visible == nil || e.visible(item)
}

func (e *recallEngine) denseChannel(queryVec []float32, k int) []string {
	type scored struct {
		id  string
		sim float64
	}
	out := make([]scored, 0, len(e.order))
	for _, id := range e.order {
		doc := e.docs[id]
		if !e.isVisible(doc.item) {
			continue
		}
		out = append(out, scored{id: id, sim: cosine(queryVec, doc.item.Vec)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].sim != out[j].sim {
			return out[i].sim > out[j].sim
		}
		return out[i].id < out[j].id
	})
	if k > 0 && len(out) > k {
		out = out[:k]
	}
	ids := make([]string, len(out))
	for i := range out {
		ids[i] = out[i].id
	}
	return ids
}

func (e *recallEngine) bm25Channel(query string) ([]string, map[string]float64) {
	queryTokens := uniqueTokens(tokenize(query))
	if len(queryTokens) == 0 || e.docCount == 0 {
		return nil, nil
	}
	avgLen := float64(e.totalLen) / float64(e.docCount)
	if avgLen <= 0 {
		avgLen = 1
	}
	scores := make(map[string]float64)
	for _, token := range queryTokens {
		postings := e.bm25Inv[token]
		if len(postings) == 0 {
			continue
		}
		idf := math.Log((float64(e.docCount)-float64(e.df[token])+0.5)/(float64(e.df[token])+0.5) + 1)
		for _, id := range postings {
			doc := e.docs[id]
			if !e.isVisible(doc.item) {
				continue
			}
			tf := float64(doc.tf[token])
			denom := tf + bm25K1*(1-bm25B+bm25B*float64(len(doc.tokens))/avgLen)
			scores[id] += idf * (tf * (bm25K1 + 1)) / denom
		}
	}
	ranked := rankScoreMap(scores, e.bm25K())
	return ranked, scores
}

func (e *recallEngine) bm25K() int {
	if e.policy != nil && e.policy.Bm25K > 0 {
		return int(e.policy.Bm25K)
	}
	return e.perChannelK()
}

func (e *recallEngine) entityChannel(query string) []string {
	queryEntities := extractEntities(query)
	if len(queryEntities) == 0 {
		return nil
	}
	hits := make(map[string]int)
	for entity := range queryEntities {
		for _, id := range e.entityInv[entity] {
			if e.isVisible(e.docs[id].item) {
				hits[id]++
			}
		}
	}
	return rankCountMap(hits, e.perChannelK())
}

func (e *recallEngine) titleChannel(query string) []string {
	queryTokens := uniqueTokens(tokenize(query))
	if len(queryTokens) == 0 {
		return nil
	}
	hasSignificant := false
	for _, token := range queryTokens {
		if isSignificant(token) {
			hasSignificant = true
			break
		}
	}
	if !hasSignificant {
		return nil
	}
	hits := make(map[string]int)
	for _, token := range queryTokens {
		for _, id := range e.titleInv[token] {
			if e.isVisible(e.docs[id].item) {
				hits[id]++
			}
		}
	}
	return rankCountMap(hits, e.perChannelK())
}

func (e *recallEngine) timeChannel(query string) ([]string, map[string]bool) {
	dateKey, hasDate := extractDateKey(query)
	versionKey, hasVersion := extractVersionKey(query)
	hasKeyword := hasTimeKeyword(query)
	if !hasDate && !hasVersion && !hasKeyword {
		return nil, nil
	}
	type candidate struct {
		id     string
		tier   int
		active bool
		date   string
	}
	var candidates []candidate
	qualified := make(map[string]bool)
	for _, id := range e.order {
		doc := e.docs[id]
		if !e.isVisible(doc.item) {
			continue
		}
		active := doc.item.Status == "active" || doc.item.Status == "pending"
		tier := -1
		if hasDate {
			tier = dateTier(doc.item.Date, dateKey)
		}
		if tier < 0 && hasVersion && doc.entities[versionKey] {
			tier = 2
		}
		if tier < 0 && hasKeyword && active {
			tier = 3
		}
		if tier >= 0 {
			candidates = append(candidates, candidate{id: id, tier: tier, active: active, date: doc.item.Date})
			if tier < 3 {
				qualified[id] = true
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.tier != b.tier {
			return a.tier < b.tier
		}
		if a.active != b.active {
			return a.active
		}
		if a.date != b.date {
			return a.date > b.date
		}
		return a.id < b.id
	})
	if k := e.perChannelK(); k > 0 && len(candidates) > k {
		candidates = candidates[:k]
	}
	ids := make([]string, len(candidates))
	for i := range candidates {
		ids[i] = candidates[i].id
	}
	return ids, qualified
}

func (e *recallEngine) query(query string, queryVec []float32, denseK int) candidatePool {
	var channels [][]string
	matchedBy := make(map[string][]string)
	bm25Scores := make(map[string]float64)
	bm25Rank := make(map[string]int)
	timeQualified := make(map[string]bool)
	add := func(name string, ids []string) {
		if len(ids) == 0 {
			return
		}
		channels = append(channels, ids)
		for _, id := range ids {
			matchedBy[id] = append(matchedBy[id], name)
		}
	}
	if e.policy == nil || e.policy.Dense {
		add("dense", e.denseChannel(queryVec, denseK))
	}
	if e.policy != nil && e.policy.Entity {
		add("entity", e.entityChannel(query))
	}
	if e.policy != nil && e.policy.Title {
		add("title", e.titleChannel(query))
	}
	if e.policy != nil && e.policy.Time {
		ids, qual := e.timeChannel(query)
		add("time", ids)
		for id := range qual {
			timeQualified[id] = true
		}
	}
	if e.policy != nil && e.policy.Bm25 {
		ids, scores := e.bm25Channel(query)
		add("bm25", ids)
		bm25Scores = scores
		for rank, id := range ids {
			bm25Rank[id] = rank + 1
		}
	}
	rrfK := defaultRRFK
	if e.policy != nil && e.policy.RrfK > 0 {
		rrfK = int(e.policy.RrfK)
	}
	rrf := make(map[string]float64)
	for _, channel := range channels {
		for rank, id := range channel {
			rrf[id] += 1.0 / (float64(rrfK) + float64(rank+1))
		}
	}
	poolCap := defaultPoolCap
	if e.policy != nil && e.policy.PoolCap > 0 {
		poolCap = int(e.policy.PoolCap)
	}
	poolIDs := rankScoreMap(rrf, poolCap)
	candidates := make([]candidate, 0, len(poolIDs))
	for _, id := range poolIDs {
		doc := e.docs[id]
		if doc == nil {
			continue
		}
		channels := append([]string(nil), matchedBy[id]...)
		sort.Strings(channels)
		sim := cosine(queryVec, doc.item.Vec)
		candidates = append(candidates, candidate{
			item:      doc.item,
			sim:       sim,
			rrf:       rrf[id],
			bm25:      bm25Scores[id],
			matchedBy: channels,
			qualified: e.qualified(sim, channels, bm25Scores[id], bm25Rank[id], timeQualified[id]),
		})
	}
	return candidatePool{candidates: candidates}
}

type candidate struct {
	item       Item
	sim        float64
	rrf        float64
	bm25       float64
	matchedBy  []string
	qualified  bool
	foldedInto string
}

type candidatePool struct {
	candidates []candidate
}

func (e *recallEngine) qualified(sim float64, channels []string, bm25 float64, bm25Rank int, timeQualified bool) bool {
	if sim >= e.minSim {
		return true
	}
	if e.policy != nil {
		if e.policy.Bm25Theta > 0 {
			if bm25 >= e.policy.Bm25Theta {
				return true
			}
		} else {
			rankLimit := int(e.policy.Bm25QualifiedRank)
			if rankLimit <= 0 {
				rankLimit = defaultBM25QualifiedRank
			}
			if bm25Rank >= 1 && bm25Rank <= rankLimit {
				return true
			}
		}
	}
	for _, channel := range channels {
		switch channel {
		case "entity", "title":
			return true
		case "time":
			if timeQualified {
				return true
			}
		}
	}
	return false
}

// Search 执行五路召回、RRF、资格门和正典优先折叠。
func (b *MemoryBackend) Search(ctx context.Context, req *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snapshot, err := b.snapshotForSearch(req)
	if err != nil {
		return nil, err
	}
	if req.PolicyId != "" && req.Context.PolicyId != "" && req.PolicyId != req.Context.PolicyId {
		return nil, fmt.Errorf("index: policy_id does not match request context")
	}
	if req.PolicyVersion != "" && req.Context.PolicyVersion != "" && req.PolicyVersion != req.Context.PolicyVersion {
		return nil, fmt.Errorf("index: policy_version does not match request context")
	}
	if req.ConfigHash != "" && req.Context.ConfigHash != "" && req.ConfigHash != req.Context.ConfigHash {
		return nil, fmt.Errorf("index: config_hash does not match request context")
	}
	if req.Dimension != int32(snapshot.Manifest.Dimension) {
		return nil, fmt.Errorf("index: query dimension %d does not match snapshot dimension %d", req.Dimension, snapshot.Manifest.Dimension)
	}
	policy := normalizeRecallPolicy(req.RecallPolicy)
	if len(req.QueryVec) != int(req.Dimension) && (policy.Dense || len(req.QueryVec) > 0) {
		return nil, fmt.Errorf("index: query_vec length %d does not match dimension %d", len(req.QueryVec), req.Dimension)
	}
	if req.EmbeddingModel != snapshot.Manifest.EmbeddingModel {
		return nil, fmt.Errorf("index: embedding model %q does not match snapshot model %q", req.EmbeddingModel, snapshot.Manifest.EmbeddingModel)
	}
	if req.MinSim != nil && (math.IsNaN(*req.MinSim) || math.IsInf(*req.MinSim, 0) || *req.MinSim < 0 || *req.MinSim > 1) {
		return nil, fmt.Errorf("index: min_sim must be between 0 and 1")
	}
	base := b.recallEngineForSnapshot(snapshot)
	engine := *base
	engine.policy = policy
	engine.minSim = defaultMinSim
	if req.MinSim != nil {
		engine.minSim = *req.MinSim
	}
	engine.visible = func(item Item) bool { return visibleItem(item, req.Context, req.Visibility) }
	denseK := int(req.K)
	if denseK <= 0 {
		denseK = engine.perChannelK()
	}
	pool := engine.query(req.QueryText, req.QueryVec, denseK)
	folded := foldCandidates(pool.candidates)
	policyVersion := req.PolicyVersion
	if policyVersion == "" {
		policyVersion = req.Context.PolicyVersion
	}
	response := &indexv1.SearchResponse{
		Context:         req.Context,
		IndexVersion:    snapshot.Manifest.IndexVersion,
		PolicyVersion:   policyVersion,
		SnapshotFactSeq: snapshot.Manifest.FactSeq,
		PoolSize:        int32(len(pool.candidates)),
		Folded:          int32(folded),
		SchemaVersion:   responseSchemaVersion(req.SchemaVersion),
	}
	if req.IncludeRawCandidates {
		response.RawCandidates = make([]*indexv1.RawCandidate, 0, len(pool.candidates))
		for i := range pool.candidates {
			response.RawCandidates = append(response.RawCandidates, rawCandidate(&pool.candidates[i], i+1))
		}
	}
	for i := range pool.candidates {
		cand := &pool.candidates[i]
		if cand.foldedInto != "" || !cand.qualified || cand.item.Status == "deprecated" || cand.item.AnchorState == "unresolved" {
			continue
		}
		response.Representatives = append(response.Representatives, representative(cand, len(response.Representatives)+1, req.SearchInlineTextMaxChars, snapshot.Manifest))
	}
	return response, nil
}

func foldCandidates(candidates []candidate) int {
	representative := make(map[string]int, len(candidates))
	for i := range candidates {
		group := candidateGroup(candidates[i].item)
		prev, ok := representative[group]
		if !ok {
			representative[group] = i
			continue
		}
		if itemIsAlias(candidates[prev].item) && !itemIsAlias(candidates[i].item) {
			representative[group] = i
		}
	}
	folded := 0
	for i := range candidates {
		group := candidateGroup(candidates[i].item)
		if representative[group] != i {
			candidates[i].foldedInto = candidates[representative[group]].item.ChunkID
			folded++
		}
	}
	return folded
}

func candidateGroup(item Item) string {
	if itemIsAlias(item) {
		return item.CanonicalID
	}
	return item.EntryID
}

func itemIsAlias(item Item) bool {
	return item.Alias || item.CanonicalID != "" && item.CanonicalID != item.EntryID
}

func rawCandidate(c *candidate, rank int) *indexv1.RawCandidate {
	return &indexv1.RawCandidate{
		ChunkId:      c.item.ChunkID,
		EntryId:      c.item.EntryID,
		EvidenceId:   evidenceID(c.item),
		Rank:         int32(rank),
		Sim:          c.sim,
		Rrf:          c.rrf,
		Bm25:         c.bm25,
		MatchedBy:    append([]string(nil), c.matchedBy...),
		Qualified:    c.qualified,
		Status:       c.item.Status,
		Version:      c.item.Version,
		Date:         c.item.Date,
		SourceType:   c.item.SourceType,
		Scope:        c.item.Scope,
		ProjectId:    c.item.ProjectID,
		TenantId:     c.item.TenantID,
		SourceRef:    c.item.SourceRef,
		CanonicalId:  c.item.CanonicalID,
		Alias:        itemIsAlias(c.item),
		FoldedInto:   c.foldedInto,
		Conflict:     c.item.Conflict,
		ConflictWith: append([]string(nil), c.item.ConflictWith...),
		AnchorState:  c.item.AnchorState,
	}
}

func representative(c *candidate, rank int, maxChars int32, manifest SnapshotManifest) *indexv1.Representative {
	text, truncated := truncateText(c.item.Text, int(maxChars))
	rep := &indexv1.Representative{
		ChunkId:                c.item.ChunkID,
		EntryId:                c.item.EntryID,
		EvidenceId:             evidenceID(c.item),
		Rank:                   int32(rank),
		Text:                   text,
		TextTruncated:          truncated,
		TextSha256:             sha256Hex(c.item.Text),
		Sim:                    c.sim,
		Rrf:                    c.rrf,
		Bm25:                   c.bm25,
		MatchedBy:              append([]string(nil), c.matchedBy...),
		Qualified:              true,
		Status:                 c.item.Status,
		Version:                c.item.Version,
		Date:                   c.item.Date,
		SourceType:             c.item.SourceType,
		Scope:                  c.item.Scope,
		ProjectId:              c.item.ProjectID,
		TenantId:               c.item.TenantID,
		SourceRef:              c.item.SourceRef,
		CanonicalId:            c.item.CanonicalID,
		Alias:                  itemIsAlias(c.item),
		Conflict:               c.item.Conflict,
		ConflictWith:           append([]string(nil), c.item.ConflictWith...),
		AnchorState:            c.item.AnchorState,
		DocumentId:             c.item.DocumentID,
		CurrentDocumentVersion: c.item.CurrentDocumentVersion,
		SupersedesId:           c.item.SupersedesID,
	}
	if truncated {
		rep.FetchHandle = makeFetchHandle(manifest.TenantID, manifest.IndexVersion, c.item.ChunkID)
	}
	return rep
}

func visibleItem(item Item, ctx *commonv1.RequestContext, visibility *commonv1.VisibilityContext) bool {
	return authorizedItem(item, ctx, visibility) && item.Status != "deprecated"
}

func authorizedItem(item Item, ctx *commonv1.RequestContext, visibility *commonv1.VisibilityContext) bool {
	if item.TenantID != ctx.TenantId {
		return false
	}
	projectID := item.ProjectID
	if projectID == "" && strings.HasPrefix(item.Scope, "project:") {
		projectID = strings.TrimPrefix(item.Scope, "project:")
	}
	if ctx.ProjectId != "" || ctx.OrgId != "" {
		allowed := item.Scope == "global"
		if ctx.ProjectId != "" && projectID == ctx.ProjectId {
			allowed = true
		}
		if ctx.OrgId != "" && strings.HasPrefix(item.Scope, "org:") && item.Scope == "org:"+ctx.OrgId {
			allowed = true
		}
		if !allowed {
			return false
		}
	}
	if visibility != nil {
		if len(visibility.Scopes) > 0 && !containsString(visibility.Scopes, item.Scope) {
			return false
		}
		if len(visibility.ProjectIds) > 0 && item.Scope != "global" && !strings.HasPrefix(item.Scope, "org:") &&
			!containsString(visibility.ProjectIds, projectID) {
			return false
		}
		if len(visibility.OrgIds) > 0 && strings.HasPrefix(item.Scope, "org:") &&
			!containsString(visibility.OrgIds, strings.TrimPrefix(item.Scope, "org:")) {
			return false
		}
		if !visibility.IncludeGlobal && item.Scope == "global" {
			return false
		}
	}
	return true
}

func rankScoreMap(scores map[string]float64, limit int) []string {
	type pair struct {
		id    string
		score float64
	}
	arr := make([]pair, 0, len(scores))
	for id, score := range scores {
		arr = append(arr, pair{id: id, score: score})
	}
	sort.Slice(arr, func(i, j int) bool {
		if arr[i].score != arr[j].score {
			return arr[i].score > arr[j].score
		}
		return arr[i].id < arr[j].id
	})
	if limit > 0 && len(arr) > limit {
		arr = arr[:limit]
	}
	out := make([]string, len(arr))
	for i := range arr {
		out[i] = arr[i].id
	}
	return out
}

func rankCountMap(counts map[string]int, limit int) []string {
	type pair struct {
		id    string
		count int
	}
	arr := make([]pair, 0, len(counts))
	for id, count := range counts {
		arr = append(arr, pair{id: id, count: count})
	}
	sort.Slice(arr, func(i, j int) bool {
		if arr[i].count != arr[j].count {
			return arr[i].count > arr[j].count
		}
		return arr[i].id < arr[j].id
	})
	if limit > 0 && len(arr) > limit {
		arr = arr[:limit]
	}
	out := make([]string, len(arr))
	for i := range arr {
		out[i] = arr[i].id
	}
	return out
}

func cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func uniqueTokens(tokens []string) []string {
	seen := make(map[string]bool, len(tokens))
	out := make([]string, 0, len(tokens))
	for _, token := range tokens {
		if seen[token] {
			continue
		}
		seen[token] = true
		out = append(out, token)
	}
	return out
}

func tokenSet(text string) map[string]bool {
	set := make(map[string]bool)
	for _, token := range tokenize(text) {
		set[token] = true
	}
	return set
}

func titleText(item Item) string {
	return item.Title
}

var (
	datePattern    = regexp.MustCompile(`(\d{4})-(\d{1,2})-(\d{1,2})`)
	monthPattern   = regexp.MustCompile(`(\d{4})年(\d{1,2})月`)
	versionPattern = regexp.MustCompile(`v?(\d+\.\d+(?:\.\d+)*)`)
	timeKeywords   = []string{"现行", "最新", "生效", "历史", "旧版", "当前", "current", "latest", "version", "deprecated"}
)

func extractDateKey(query string) (string, bool) {
	if match := datePattern.FindStringSubmatch(query); match != nil {
		return match[1] + "-" + pad2(match[2]) + "-" + pad2(match[3]), true
	}
	if match := monthPattern.FindStringSubmatch(query); match != nil {
		return match[1] + "-" + pad2(match[2]), true
	}
	return "", false
}

func extractVersionKey(query string) (string, bool) {
	if match := versionPattern.FindStringSubmatch(query); match != nil {
		return match[1], true
	}
	return "", false
}

func hasTimeKeyword(query string) bool {
	query = strings.ToLower(query)
	for _, keyword := range timeKeywords {
		if strings.Contains(query, keyword) {
			return true
		}
	}
	return false
}

func dateTier(docDate, queryDate string) int {
	if docDate == "" || queryDate == "" {
		return -1
	}
	if docDate == queryDate {
		return 0
	}
	if len(docDate) >= 7 && len(queryDate) >= 7 && docDate[:7] == queryDate[:7] {
		if len(queryDate) == 7 {
			return 0
		}
		return 1
	}
	return -1
}

func pad2(s string) string {
	if len(s) == 1 {
		return "0" + s
	}
	return s
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func truncateText(text string, limit int) (string, bool) {
	if limit <= 0 {
		return text, false
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text, false
	}
	return string(runes[:limit]), true
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func evidenceID(item Item) string {
	if item.EvidenceID != "" {
		return item.EvidenceID
	}
	return "ev_" + strings.TrimPrefix(item.ChunkID, "c_")
}

func responseSchemaVersion(requested string) string {
	if requested == "" {
		return SnapshotSchemaVersion
	}
	return requested
}
