package index

import (
	"sync"
	"testing"
)

func TestMemoryBackendCacheStats(t *testing.T) {
	backend := NewMemoryBackend()
	first := &Snapshot{Items: []Item{{ChunkID: "c_first", Text: "first"}}}
	second := &Snapshot{Items: []Item{{ChunkID: "c_second", Text: "second"}}}

	engine := backend.recallEngineForSnapshot(first)
	if got := backend.recallEngineForSnapshot(first); got != engine {
		t.Fatal("cache hit returned a different recall engine")
	}
	if hits, misses := backend.CacheStats(); hits != 1 || misses != 1 {
		t.Fatalf("CacheStats = %d hits, %d misses, want 1/1", hits, misses)
	}

	const workers = 16
	start := make(chan struct{})
	errors := make(chan *recallEngine, workers)
	var waitGroup sync.WaitGroup
	for index := 0; index < workers; index++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			<-start
			errors <- backend.recallEngineForSnapshot(second)
		}()
	}
	close(start)
	waitGroup.Wait()
	close(errors)
	var concurrentEngine *recallEngine
	for engine := range errors {
		if concurrentEngine == nil {
			concurrentEngine = engine
		} else if engine != concurrentEngine {
			t.Fatal("concurrent cache lookup returned different recall engines")
		}
	}
	if hits, misses := backend.CacheStats(); hits != workers || misses != 2 {
		t.Fatalf("CacheStats after concurrency = %d hits, %d misses, want %d/2", hits, misses, workers)
	}
}

func TestMemoryBackendCacheStatsNilReceiver(t *testing.T) {
	var backend *MemoryBackend
	if hits, misses := backend.CacheStats(); hits != 0 || misses != 0 {
		t.Fatalf("nil CacheStats = %d/%d, want 0/0", hits, misses)
	}
}
