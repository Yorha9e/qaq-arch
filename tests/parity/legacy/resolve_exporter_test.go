//go:build legacygolden

package server

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/Yorha9e/qaq-agent/internal/anchor"
)

type resolveGoldenEntry struct {
	ID          string `json:"id"`
	Path        string `json:"path"`
	Section     string `json:"section"`
	BlockIdx    int    `json:"block_idx"`
	Text        string `json:"text"`
	QuotePrefix string `json:"quote_prefix"`
	QuoteSuffix string `json:"quote_suffix"`
	Status      string `json:"status"`
	Version     int    `json:"version"`
}

type resolveGoldenCase struct {
	Name    string               `json:"name"`
	Entries []resolveGoldenEntry `json:"entries"`
	Ref     string               `json:"ref"`
	Quote   string               `json:"quote"`
	Expect  struct {
		State   string `json:"state"`
		EntryID string `json:"entry_id"`
		Note    string `json:"note"`
	} `json:"expect"`
}

func TestExportResolveGolden(t *testing.T) {
	out := os.Getenv("QAQ_RESOLVE_GOLDEN_OUT")
	if out == "" {
		t.Fatal("QAQ_RESOLVE_GOLDEN_OUT is required")
	}

	cases := []resolveGoldenCase{
		{
			Name: "path_missing",
			Entries: []resolveGoldenEntry{
				{ID: "e1", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令为 make build。", QuotePrefix: "构建命令为", QuoteSuffix: "make build。", Status: "active", Version: 2},
			},
			Ref: "docs/missing.md#构建~0",
		},
		{
			Name: "exact_current_without_quote",
			Entries: []resolveGoldenEntry{
				{ID: "e1", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令为 make build。", QuotePrefix: "构建命令为", QuoteSuffix: "make build。", Status: "active", Version: 2},
				{ID: "e1-old", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令 make build", QuotePrefix: "构建命令 make build", QuoteSuffix: "构建命令 make build", Status: "historical", Version: 1},
			},
			Ref: "docs/a.md#构建~0",
		},
		{
			Name: "historical_quote_at_same_anchor",
			Entries: []resolveGoldenEntry{
				{ID: "e1", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令为 make build。", QuotePrefix: "构建命令为", QuoteSuffix: "make build。", Status: "active", Version: 2},
				{ID: "e1-old", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令 make build", QuotePrefix: "构建命令 make build", QuoteSuffix: "构建命令 make build", Status: "historical", Version: 1},
			},
			Ref:   "docs/a.md#构建~0",
			Quote: "构建命令 make build",
		},
		{
			Name: "current_quote_at_same_anchor",
			Entries: []resolveGoldenEntry{
				{ID: "e1", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令为 make build。", QuotePrefix: "构建命令为", QuoteSuffix: "make build。", Status: "active", Version: 2},
				{ID: "e1-old", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令 make build", QuotePrefix: "构建命令 make build", QuoteSuffix: "构建命令 make build", Status: "historical", Version: 1},
			},
			Ref:   "docs/a.md#构建~0",
			Quote: "构建命令为",
		},
		{
			Name: "content_changed",
			Entries: []resolveGoldenEntry{
				{ID: "e1", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令已改为 bazel build。", QuotePrefix: "构建命令已改为", QuoteSuffix: "bazel build。", Status: "active", Version: 2},
			},
			Ref:   "docs/a.md#构建~0",
			Quote: "构建命令为 make build。",
		},
		{
			Name: "block_moved",
			Entries: []resolveGoldenEntry{
				{ID: "e1", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令为 make build。", QuotePrefix: "构建命令为", QuoteSuffix: "make build。", Status: "active", Version: 2},
			},
			Ref: "docs/a.md#构建~5",
		},
		{
			Name: "quote_relocated_to_adjacent_block",
			Entries: []resolveGoldenEntry{
				{ID: "e1", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令为 make build。", QuotePrefix: "构建命令为", QuoteSuffix: "make build。", Status: "active", Version: 2},
				{ID: "e2", Path: "docs/a.md", Section: "发布", BlockIdx: 1, Text: "发布走 CI 流水线。", QuotePrefix: "发布走", QuoteSuffix: "CI 流水线。", Status: "active", Version: 1},
			},
			Ref:   "docs/a.md#不存在~9",
			Quote: "发布走",
		},
		{
			Name: "section_and_block_missing",
			Entries: []resolveGoldenEntry{
				{ID: "e1", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令为 make build。", QuotePrefix: "构建命令为", QuoteSuffix: "make build。", Status: "active", Version: 2},
			},
			Ref: "docs/a.md#不存在~9",
		},
		{
			Name: "first_adjacent_match_wins",
			Entries: []resolveGoldenEntry{
				{ID: "anchor", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "new", QuotePrefix: "new", QuoteSuffix: "new", Status: "active", Version: 2},
				{ID: "first", Path: "docs/a.md", Section: "其他", BlockIdx: 1, Text: "same quote", QuotePrefix: "same quote", QuoteSuffix: "same quote", Status: "active", Version: 1},
				{ID: "second", Path: "docs/a.md", Section: "另一节", BlockIdx: 2, Text: "same quote", QuotePrefix: "same quote", QuoteSuffix: "same quote", Status: "active", Version: 1},
			},
			Ref:   "docs/a.md#构建~0",
			Quote: "same quote",
		},
		{
			Name: "case_sensitive_quote",
			Entries: []resolveGoldenEntry{
				{ID: "e1", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令为 make build。", QuotePrefix: "构建命令为", QuoteSuffix: "make build。", Status: "active", Version: 2},
			},
			Ref:   "docs/a.md#构建~0",
			Quote: "构建命令为 MAKE BUILD。",
		},
		{
			Name: "whitespace_sensitive_quote",
			Entries: []resolveGoldenEntry{
				{ID: "e1", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令为 make build。", QuotePrefix: "构建命令为", QuoteSuffix: "make build。", Status: "active", Version: 2},
			},
			Ref:   "docs/a.md#构建~0",
			Quote: "构建命令为  make build。",
		},
	}

	for i := range cases {
		entries := make([]anchor.Entry, len(cases[i].Entries))
		for j, entry := range cases[i].Entries {
			entries[j] = anchor.Entry{
				ID: entry.ID, Path: entry.Path, Section: entry.Section, BlockIdx: entry.BlockIdx,
				Text: entry.Text, QuotePrefix: entry.QuotePrefix, QuoteSuffix: entry.QuoteSuffix,
				Status: entry.Status, Version: entry.Version,
			}
		}
		result := anchor.ResolveRefQuote(entries, cases[i].Ref, cases[i].Quote)
		cases[i].Expect.State = result.State
		cases[i].Expect.Note = result.Note
		if result.Entry != nil {
			cases[i].Expect.EntryID = result.Entry.ID
		}
	}

	data, err := json.MarshalIndent(map[string]any{"cases": cases}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(out, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
