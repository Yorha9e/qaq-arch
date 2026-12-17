package embed

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
)

func TestDeterministicEmbedderStableAndDimensioned(t *testing.T) {
	emb := NewDeterministic("test-model", 8)
	a, err := emb.Embed(context.Background(), "hello")
	if err != nil {
		t.Fatal(err)
	}
	b, err := emb.Embed(context.Background(), "hello")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatal("same input produced different vectors")
	}
	if len(a) != emb.Dimension() {
		t.Fatalf("dimension = %d, want %d", len(a), emb.Dimension())
	}
}

func TestOpenAIClientSortsBatchAndChecksDimension(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Fatalf("authorization = %q", got)
		}
		var req embeddingRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req.Model != "m" || len(req.Input) != 2 {
			t.Fatalf("unexpected request: %+v", req)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
			{"index": 1, "embedding": []float32{0, 1}},
			{"index": 0, "embedding": []float32{1, 0}},
		}})
	}))
	defer server.Close()

	emb := NewOpenAI(server.URL+"/v1", "m", "secret", 2, 0)
	vecs, err := emb.EmbedBatch(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(vecs, [][]float32{{1, 0}, {0, 1}}) {
		t.Fatalf("vectors = %v", vecs)
	}
}

func TestOpenAIClientFailsClosedOnDimensionMismatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
			{"index": 0, "embedding": []float32{1, 0, 0}},
		}})
	}))
	defer server.Close()

	emb := NewOpenAI(server.URL, "m", "", 2, 0)
	if _, err := emb.Embed(context.Background(), "a"); err == nil {
		t.Fatal("expected dimension mismatch error")
	}
}

func TestOpenAIClientAccumulatesUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request embeddingRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		data := make([]map[string]any, len(request.Input))
		for index := range request.Input {
			data[index] = map[string]any{"index": index, "embedding": []float32{1, 0}}
		}
		usage := embeddingUsage{
			PromptTokens: uint64(len(request.Input)) * 3,
			TotalTokens:  uint64(len(request.Input)) * 5,
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "usage": usage})
	}))
	defer server.Close()

	emb := NewOpenAI(server.URL, "m", "", 2, 0)
	reporter, ok := emb.(UsageReporter)
	if !ok {
		t.Fatal("OpenAI client does not implement UsageReporter")
	}
	if _, err := emb.Embed(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := emb.EmbedBatch(context.Background(), []string{"b", "c"}); err != nil {
		t.Fatal(err)
	}
	if got, want := reporter.Usage(), (TokenUsage{PromptTokens: 9, TotalTokens: 15}); got != want {
		t.Fatalf("Usage() = %+v, want %+v", got, want)
	}
}

func TestOpenAIClientUsageConcurrentAccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":  []map[string]any{{"index": 0, "embedding": []float32{1, 0}}},
			"usage": embeddingUsage{PromptTokens: 2, TotalTokens: 3},
		})
	}))
	defer server.Close()

	emb := NewOpenAI(server.URL, "m", "", 2, 0)
	reporter := emb.(UsageReporter)
	const workers = 16
	const iterations = 25
	var wait sync.WaitGroup
	errorsCh := make(chan error, workers)
	for worker := 0; worker < workers; worker++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for iteration := 0; iteration < iterations; iteration++ {
				if _, err := emb.Embed(context.Background(), "a"); err != nil {
					errorsCh <- err
					return
				}
				_ = reporter.Usage()
			}
		}()
	}
	wait.Wait()
	close(errorsCh)
	for err := range errorsCh {
		t.Fatal(err)
	}
	want := TokenUsage{PromptTokens: workers * iterations * 2, TotalTokens: workers * iterations * 3}
	if got := reporter.Usage(); got != want {
		t.Fatalf("Usage() = %+v, want %+v", got, want)
	}
}

func TestOpenAIClientDoesNotRecordUsageOnFailedResponses(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{
			name:   "http error",
			status: http.StatusInternalServerError,
			body:   `{"data":[{"index":0,"embedding":[1,0]}],"usage":{"prompt_tokens":2,"total_tokens":3}}`,
		},
		{
			name:   "malformed json",
			status: http.StatusOK,
			body:   `{"data":`,
		},
		{
			name:   "provider error",
			status: http.StatusOK,
			body:   `{"error":{"message":"failed"},"usage":{"prompt_tokens":2,"total_tokens":3}}`,
		},
		{
			name:   "wrong vector count",
			status: http.StatusOK,
			body:   `{"data":[],"usage":{"prompt_tokens":2,"total_tokens":3}}`,
		},
		{
			name:   "invalid index",
			status: http.StatusOK,
			body:   `{"data":[{"index":1,"embedding":[1,0]}],"usage":{"prompt_tokens":2,"total_tokens":3}}`,
		},
		{
			name:   "dimension mismatch",
			status: http.StatusOK,
			body:   `{"data":[{"index":0,"embedding":[1,0,0]}],"usage":{"prompt_tokens":2,"total_tokens":3}}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()

			emb := NewOpenAI(server.URL, "m", "", 2, 0)
			if _, err := emb.Embed(context.Background(), "a"); err == nil {
				t.Fatal("expected embedding error")
			}
			if got := emb.(UsageReporter).Usage(); got != (TokenUsage{}) {
				t.Fatalf("Usage() after failure = %+v, want zero", got)
			}
		})
	}
}
