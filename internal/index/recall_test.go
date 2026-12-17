package index

import (
	"context"
	"math"
	"reflect"
	"sort"
	"sync"
	"testing"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
)

func TestRecallQualifiedUsesMinSim(t *testing.T) {
	tests := []struct {
		name   string
		minSim float64
		sim    float64
		want   bool
	}{
		{name: "policy below", minSim: 0.9, sim: 0.89, want: false},
		{name: "policy boundary", minSim: 0.9, sim: 0.9, want: true},
		{name: "policy above", minSim: 0.2, sim: 0.3, want: true},
		{name: "default below", minSim: defaultMinSim, sim: 0.54, want: false},
		{name: "default at boundary", minSim: defaultMinSim, sim: 0.55, want: true},
		{name: "explicit zero", minSim: 0, sim: 0, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine := newRecallEngine(nil, nil, nil)
			engine.minSim = test.minSim
			if got := engine.qualified(test.sim, nil, 0, 0, false); got != test.want {
				t.Fatalf("qualified(%v) = %v, want %v", test.sim, got, test.want)
			}
		})
	}
}

func TestSearchMinSimFiltersRepresentatives(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{
		{ChunkID: "c_high", EntryID: "e_high", Text: "high", Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", Vec: []float32{1, 0}},
		{ChunkID: "c_mid", EntryID: "e_mid", Text: "mid", Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", Vec: []float32{0.6, 0.8}},
	}, nil)
	req := testSearchRequest("unrelated", []float32{1, 0})
	req.RecallPolicy = &commonv1.RecallPolicy{
		Dense: true, PerChannelK: 20, RrfK: 60, PoolCap: 40, Bm25QualifiedRank: 5,
	}
	req.MinSim = float64Pointer(0.9)
	response, err := backend.Search(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Representatives) != 1 || response.Representatives[0].ChunkId != "c_high" {
		t.Fatalf("strict min_sim representatives = %+v", response.Representatives)
	}
	for _, raw := range response.RawCandidates {
		if raw.ChunkId == "c_mid" && raw.Qualified {
			t.Fatal("candidate below policy min_sim was qualified")
		}
	}

	req.MinSim = float64Pointer(0.5)
	response, err = backend.Search(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Representatives) != 2 {
		t.Fatalf("relaxed min_sim representatives = %+v", response.Representatives)
	}
}

func TestSearchPolicyPresenceAndDefaults(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{{
		ChunkID: "c_entity", EntryID: "e_entity", Text: "fooBar", Status: "active",
		Scope: "project:p1", ProjectID: "p1", TenantID: "t1", Vec: []float32{0, 1},
	}}, nil)
	tests := []struct {
		name     string
		policy   *commonv1.RecallPolicy
		minSim   *float64
		queryVec []float32
		want     int
	}{
		{name: "nil uses defaults", queryVec: []float32{0, 1}, want: 1},
		{name: "empty policy closes all channels", policy: &commonv1.RecallPolicy{}, queryVec: []float32{0, 1}, want: 0},
		{name: "min_sim does not enable channels", policy: &commonv1.RecallPolicy{}, minSim: float64Pointer(0.9), queryVec: []float32{0, 1}, want: 0},
		{name: "numeric only closes all channels", policy: &commonv1.RecallPolicy{PerChannelK: 20}, queryVec: []float32{0, 1}, want: 0},
		{name: "explicit entity with numeric defaults", policy: &commonv1.RecallPolicy{Entity: true, PerChannelK: -1}, queryVec: nil, want: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := testSearchRequest("fooBar", test.queryVec)
			req.RecallPolicy = test.policy
			req.MinSim = test.minSim
			response, err := backend.Search(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if len(response.Representatives) != test.want {
				t.Fatalf("representatives = %+v, want %d", response.Representatives, test.want)
			}
			if test.want == 1 && (len(response.RawCandidates) != 1 || !containsString(response.RawCandidates[0].MatchedBy, "entity")) {
				t.Fatalf("entity channel was not active: %+v", response.RawCandidates)
			}
		})
	}
}

func TestMemoryBackendCachesEnginePerSnapshot(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{
		{ChunkID: "c_p1", EntryID: "e_p1", Text: "fooBar p1", Status: "active", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", Vec: []float32{1, 0}},
		{ChunkID: "c_p2", EntryID: "e_p2", Text: "fooBar p2", Status: "active", Scope: "project:p2", ProjectID: "p2", TenantID: "t1", Vec: []float32{1, 0}},
	}, nil)
	search := func(project string) *indexv1.SearchResponse {
		t.Helper()
		req := testSearchRequest("fooBar", []float32{1, 0})
		req.Context.ProjectId = project
		req.RecallPolicy = &commonv1.RecallPolicy{Entity: true}
		req.MinSim = float64Pointer(0.9)
		response, err := backend.Search(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	first := search("p1")
	engine := backend.recallEngineForSnapshot(backend.Active())
	second := search("p2")
	if len(first.Representatives) != 1 || first.Representatives[0].Text != "fooBar p1" {
		t.Fatalf("first visibility result = %+v", first.Representatives)
	}
	if len(second.Representatives) != 1 || second.Representatives[0].Text != "fooBar p2" {
		t.Fatalf("cached engine leaked visibility: %+v", second.Representatives)
	}
	if got := backend.recallEngineForSnapshot(backend.Active()); got != engine {
		t.Fatal("same snapshot did not reuse recall engine")
	}
	if engine.visible != nil || engine.minSim != defaultMinSim {
		t.Fatal("request policy or visibility was stored in the cached engine")
	}
	backend.enginesMu.Lock()
	cacheSize := len(backend.engines)
	backend.enginesMu.Unlock()
	if cacheSize != 1 {
		t.Fatalf("cached engines = %d, want 1", cacheSize)
	}

	manifest, data := testArtifactForTenant(t, "t2", "idx-2", []Item{{
		ChunkID: "c_t2", EntryID: "e_t2", Text: "fooBar t2", Status: "active",
		Scope: "project:p1", ProjectID: "p1", TenantID: "t2", Vec: []float32{1, 0},
	}}, nil)
	if err := backend.Activate(context.Background(), manifest, data); err != nil {
		t.Fatal(err)
	}
	if got := backend.recallEngineForSnapshot(backend.Active()); got == engine {
		t.Fatal("different snapshot reused the previous recall engine")
	}
}

func TestMemoryBackendConcurrentSearchBuildsEngineOnce(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{{
		ChunkID: "c_1", EntryID: "e_1", Text: "fooBar", Status: "active",
		Scope: "project:p1", ProjectID: "p1", TenantID: "t1", Vec: []float32{1, 0},
	}}, nil)
	const workers = 16
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := backend.Search(context.Background(), testSearchRequest("fooBar", []float32{1, 0}))
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	backend.enginesMu.Lock()
	defer backend.enginesMu.Unlock()
	if len(backend.engines) != 1 {
		t.Fatalf("concurrent searches cached %d engines, want 1", len(backend.engines))
	}
}

func TestRecallInvertedChannels(t *testing.T) {
	engine := newRecallEngine([]Item{
		{ChunkID: "c_z", Text: "alpha alpha beta rate-limit user_id", Title: "alpha beta", Status: "active"},
		{ChunkID: "c_a", Text: "alpha beta beta rate-limit", Title: "alpha", Status: "active"},
		{ChunkID: "c_m", Text: "gamma rate-limit user_id", Title: "beta", Status: "active"},
	}, nil, nil)
	if got, want := engine.entityInv["rate-limit"], []string{"c_z", "c_a", "c_m"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("entity postings = %v, want %v", got, want)
	}
	if got, want := engine.titleInv["alpha"], []string{"c_z", "c_a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("title postings = %v, want %v", got, want)
	}
	if got, want := engine.bm25Inv["alpha"], []string{"c_z", "c_a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("bm25 postings = %v, want %v", got, want)
	}
	if got, want := engine.entityChannel("rate-limit user_id"), []string{"c_m", "c_z", "c_a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("entity channel = %v, want %v", got, want)
	}
	if got, want := engine.titleChannel("alpha beta"), []string{"c_z", "c_a", "c_m"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("title channel = %v, want %v", got, want)
	}
	ranked, scores := engine.bm25Channel("alpha alpha beta")
	if want := []string{"c_a", "c_z"}; !reflect.DeepEqual(ranked, want) {
		t.Fatalf("bm25 channel = %v, want %v", ranked, want)
	}
	idf := math.Log((3-2+0.5)/(2+0.5) + 1)
	avgLen := 12.0 / 3.0
	termScore := func(tf float64, length int) float64 {
		denom := tf + bm25K1*(1-bm25B+bm25B*float64(length)/avgLen)
		return idf * (tf * (bm25K1 + 1)) / denom
	}
	wantScores := map[string]float64{
		"c_z": termScore(2, 5) + termScore(1, 5),
		"c_a": termScore(1, 4) + termScore(2, 4),
	}
	for id, want := range wantScores {
		if got := scores[id]; math.Abs(got-want) > 1e-15 {
			t.Fatalf("bm25 score %s = %.17g, want %.17g", id, got, want)
		}
	}
	if len(scores) != 2 {
		t.Fatalf("bm25 returned non-posting scores: %v", scores)
	}
}

func TestTitleUsesItemTitleIncludingSourceRefDelimiters(t *testing.T) {
	item := Item{
		ChunkID: "c_title", EntryID: "e_title", Text: "body", Status: "active",
		Path: "docs/real.md", Section: "章节", Title: "guide#章节~v2",
		SourceRef: "decoy.md#误导~0", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", Vec: []float32{0, 1},
	}
	backend := activateTestSnapshot(t, []Item{item, {
		ChunkID: "c_decoy", EntryID: "e_decoy", Text: "other", Status: "active", Title: "other",
		SourceRef: "guide.md#章节~0", Scope: "project:p1", ProjectID: "p1", TenantID: "t1", Vec: []float32{0, 1},
	}}, nil)
	loaded := backend.Active().Items[0]
	if loaded.Path != item.Path || loaded.Section != item.Section || loaded.Title != item.Title {
		t.Fatalf("item title metadata did not survive artifact round trip: %+v", loaded)
	}
	if got := titleText(loaded); got != item.Title {
		t.Fatalf("titleText = %q, want Item.Title %q", got, item.Title)
	}
	for _, query := range []string{"guide", "章节", "v2"} {
		req := testSearchRequest(query, nil)
		req.RecallPolicy = &commonv1.RecallPolicy{Title: true}
		response, err := backend.Search(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if len(response.Representatives) != 1 || response.Representatives[0].ChunkId != "c_title" {
			t.Fatalf("title query %q representatives = %+v", query, response.Representatives)
		}
	}
	req := testSearchRequest("decoy", nil)
	req.RecallPolicy = &commonv1.RecallPolicy{Title: true}
	response, err := backend.Search(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.RawCandidates) != 0 {
		t.Fatalf("title channel reverse-engineered SourceRef: %+v", response.RawCandidates)
	}
}

func TestQueryKeepsChannelOrderAndRRFAccumulation(t *testing.T) {
	engine := newRecallEngine([]Item{
		{ChunkID: "c_b", Text: "rate-limit 构建", Title: "rate-limit", Status: "active", Vec: []float32{1, 0}},
		{ChunkID: "c_a", Text: "构建", Title: "构建", Status: "active", Vec: []float32{0.8, 0.6}},
		{ChunkID: "c_c", Text: "other", Title: "other", Status: "active", Vec: []float32{0, 1}},
	}, nil, nil)
	query := "rate-limit 构建 current"
	queryVec := []float32{1, 0}
	bm25Ranked, _ := engine.bm25Channel(query)
	timeRanked, _ := engine.timeChannel(query)
	channels := [][]string{
		engine.denseChannel(queryVec, 20),
		engine.entityChannel(query),
		engine.titleChannel(query),
		timeRanked,
		bm25Ranked,
	}
	wantRRF := make(map[string]float64)
	for _, channel := range channels {
		for rank, id := range channel {
			wantRRF[id] += 1.0 / (60.0 + float64(rank+1))
		}
	}
	pool := engine.query(query, queryVec, 20)
	wantOrder := rankScoreMap(wantRRF, defaultPoolCap)
	if len(pool.candidates) != len(wantOrder) {
		t.Fatalf("pool size = %d, want %d", len(pool.candidates), len(wantOrder))
	}
	for i, cand := range pool.candidates {
		if cand.item.ChunkID != wantOrder[i] {
			t.Fatalf("pool order = %+v, want %v", pool.candidates, wantOrder)
		}
		if cand.rrf != wantRRF[cand.item.ChunkID] {
			t.Fatalf("rrf %s = %.17g, want %.17g", cand.item.ChunkID, cand.rrf, wantRRF[cand.item.ChunkID])
		}
		if !sort.StringsAreSorted(cand.matchedBy) {
			t.Fatalf("matched_by is not stable: %v", cand.matchedBy)
		}
	}
	if got, want := pool.candidates[0].matchedBy, []string{"bm25", "dense", "entity", "time", "title"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("multi-channel matched_by = %v, want %v", got, want)
	}
}

func TestSearchKeepsExplicitChannelAblation(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{{
		ChunkID: "c_1", EntryID: "e_1", Text: "fooBar", Status: "active",
		Scope: "project:p1", ProjectID: "p1", TenantID: "t1", Vec: []float32{0, 1},
	}}, nil)
	req := testSearchRequest("fooBar", nil)
	req.RecallPolicy = &commonv1.RecallPolicy{Bm25: true}
	response, err := backend.Search(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.RawCandidates) != 1 || !reflect.DeepEqual(response.RawCandidates[0].MatchedBy, []string{"bm25"}) {
		t.Fatalf("explicit ablation raw candidates = %+v", response.RawCandidates)
	}
}

func TestSearchRejectsNonFiniteMinSim(t *testing.T) {
	backend := activateTestSnapshot(t, []Item{{
		ChunkID: "c_1", EntryID: "e_1", Text: "fooBar", Status: "active",
		Scope: "project:p1", ProjectID: "p1", TenantID: "t1", Vec: []float32{0, 1},
	}}, nil)
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		req := testSearchRequest("fooBar", []float32{0, 1})
		req.MinSim = &value
		if _, err := backend.Search(context.Background(), req); err == nil {
			t.Fatalf("min_sim %v was accepted", value)
		}
	}
}
