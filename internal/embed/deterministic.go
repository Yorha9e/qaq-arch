package embed

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
)

type deterministicEmbedder struct {
	model string
	dim   int
}

var _ Embedder = (*deterministicEmbedder)(nil)

// NewDeterministic 返回仅用于测试的确定性 embedder。
func NewDeterministic(model string, dimension int) Embedder {
	return &deterministicEmbedder{model: model, dim: dimension}
}

func (d *deterministicEmbedder) Model() string  { return d.model }
func (d *deterministicEmbedder) Dimension() int { return d.dim }

func (d *deterministicEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.dim <= 0 {
		return nil, fmt.Errorf("embed: invalid dimension %d", d.dim)
	}
	out := make([]float32, 0, d.dim)
	for counter := 0; len(out) < d.dim; counter++ {
		key := fmt.Sprintf("%s\x00%s\x00%d", d.model, text, counter)
		sum := sha256.Sum256([]byte(key))
		for i := 0; i < len(sum) && len(out) < d.dim; i += 2 {
			v := float32(int16(binary.BigEndian.Uint16(sum[i:i+2]))) / 32768.0
			out = append(out, v)
		}
	}
	var norm float64
	for _, v := range out {
		norm += float64(v) * float64(v)
	}
	if norm == 0 {
		out[0] = 1
		norm = 1
	}
	norm = math.Sqrt(norm)
	for i := range out {
		out[i] = float32(float64(out[i]) / norm)
	}
	return out, nil
}

func (d *deterministicEmbedder) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([][]float32, len(texts))
	for i, text := range texts {
		vec, err := d.Embed(ctx, text)
		if err != nil {
			return nil, err
		}
		out[i] = vec
	}
	return out, nil
}
