// Package embed 提供索引期与查询期共用的 embedding 抽象。
package embed

import "context"

// Embedder 是 embedding 提供者。实现必须保证返回维度与 Dimension 一致。
type Embedder interface {
	Embed(context.Context, string) ([]float32, error)
	EmbedBatch(context.Context, []string) ([][]float32, error)
	Model() string
	Dimension() int
}

// TokenUsage 记录 embedding 请求累计消耗的 token 数。
type TokenUsage struct {
	PromptTokens uint64
	TotalTokens  uint64
}

// UsageReporter 是 embedding 提供者可选实现的累计 token 用量接口。
type UsageReporter interface {
	Usage() TokenUsage
}
