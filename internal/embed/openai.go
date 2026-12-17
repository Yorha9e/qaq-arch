package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

type openAIClient struct {
	baseURL    string
	model      string
	apiKey     string
	dimension  int
	httpClient *http.Client

	promptTokens atomic.Uint64
	totalTokens  atomic.Uint64
}

var (
	_ Embedder      = (*openAIClient)(nil)
	_ UsageReporter = (*openAIClient)(nil)
)

// NewOpenAI 返回 OpenAI 兼容 /embeddings 客户端。
func NewOpenAI(baseURL, model, apiKey string, dimension int, timeout time.Duration) Embedder {
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	return &openAIClient{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		model:      model,
		apiKey:     apiKey,
		dimension:  dimension,
		httpClient: &http.Client{Timeout: timeout},
	}
}

func (c *openAIClient) Model() string  { return c.model }
func (c *openAIClient) Dimension() int { return c.dimension }

func (c *openAIClient) Usage() TokenUsage {
	return TokenUsage{
		PromptTokens: c.promptTokens.Load(),
		TotalTokens:  c.totalTokens.Load(),
	}
}

type embeddingRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type embeddingUsage struct {
	PromptTokens uint64 `json:"prompt_tokens"`
	TotalTokens  uint64 `json:"total_tokens"`
}

type embeddingResponse struct {
	Data []struct {
		Embedding []float32 `json:"embedding"`
		Index     int       `json:"index"`
	} `json:"data"`
	Usage *embeddingUsage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (c *openAIClient) Embed(ctx context.Context, text string) ([]float32, error) {
	vecs, err := c.EmbedBatch(ctx, []string{text})
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

func (c *openAIClient) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.dimension <= 0 {
		return nil, fmt.Errorf("embed: invalid configured dimension %d", c.dimension)
	}
	if c.baseURL == "" {
		return nil, fmt.Errorf("embed: empty base URL")
	}
	if len(texts) == 0 {
		return nil, fmt.Errorf("embed: empty input")
	}
	body, err := json.Marshal(embeddingRequest{Model: c.model, Input: texts})
	if err != nil {
		return nil, fmt.Errorf("embed: encode request: %w", err)
	}
	endpoint := c.baseURL
	if !strings.HasSuffix(endpoint, "/embeddings") {
		endpoint += "/embeddings"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("embed: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embed: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("embed: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embed: HTTP %d: %s", resp.StatusCode, truncateRunes(string(raw), 300))
	}
	var decoded embeddingResponse
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, fmt.Errorf("embed: decode response: %w", err)
	}
	if decoded.Error != nil {
		return nil, fmt.Errorf("embed: provider error: %s", decoded.Error.Message)
	}
	if len(decoded.Data) != len(texts) {
		return nil, fmt.Errorf("embed: got %d vectors for %d inputs", len(decoded.Data), len(texts))
	}
	sort.Slice(decoded.Data, func(i, j int) bool { return decoded.Data[i].Index < decoded.Data[j].Index })
	out := make([][]float32, len(texts))
	for i, item := range decoded.Data {
		if item.Index != i {
			return nil, fmt.Errorf("embed: invalid or duplicate response index %d at position %d", item.Index, i)
		}
		if len(item.Embedding) != c.dimension {
			return nil, fmt.Errorf("embed: dimension %d does not match configured dimension %d", len(item.Embedding), c.dimension)
		}
		out[i] = item.Embedding
	}
	if decoded.Usage != nil {
		c.promptTokens.Add(decoded.Usage.PromptTokens)
		c.totalTokens.Add(decoded.Usage.TotalTokens)
	}
	return out, nil
}

func truncateRunes(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "…"
}
