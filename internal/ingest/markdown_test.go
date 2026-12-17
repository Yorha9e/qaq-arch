package ingest

import (
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeMarkdownFrontmatterAndParagraphs(t *testing.T) {
	content := "---\r\nstatus: pending\r\nsource_type: formal\r\nversion: 3\r\n---\r\n# 规则\r\n第一段。\r\n\r\n第二段。\r\n"
	entries, err := NormalizeMarkdown("docs/rule.md", content, "project:p1", "p1", "t1", "formal")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	for i, entry := range entries {
		if entry.Status != "pending" || entry.SourceType != "formal" || entry.Version != 3 {
			t.Fatalf("entry %d metadata = %+v", i, entry)
		}
		if entry.Section != "规则" || entry.BlockIdx != i {
			t.Fatalf("entry %d anchor = %+v", i, entry)
		}
		if strings.Contains(entry.Text, "---") || strings.Contains(entry.Text, "status:") {
			t.Fatalf("frontmatter leaked into text: %q", entry.Text)
		}
	}
	if entries[0].SourceRef != "docs/rule.md#规则~0" || entries[1].SourceRef != "docs/rule.md#规则~1" {
		t.Fatalf("source refs = %q, %q", entries[0].SourceRef, entries[1].SourceRef)
	}
}

func TestNormalizeMarkdownStableIDsAndHash(t *testing.T) {
	content := "前言段落。\n\n# 标题\n正文。"
	a, err := NormalizeMarkdown("a.md", content, "global", "", "t1", "formal")
	if err != nil {
		t.Fatal(err)
	}
	b, err := NormalizeMarkdown("a.md", content, "global", "", "t1", "formal")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatal("normalization is not deterministic")
	}
	if a[0].SourceRef != "a.md#~0" {
		t.Fatalf("source ref = %q", a[0].SourceRef)
	}
	wantHash := ContentHashForTenant("t1", "global", "", "a.md", "", 0, "前言段落。")
	if a[0].ContentHash != wantHash || a[0].ID != EntryID(wantHash) {
		t.Fatalf("unstable id/hash: %+v", a[0])
	}
	if ChunkID(a[0].ID) != "c_"+a[0].ID[2:] {
		t.Fatalf("chunk id = %q", ChunkID(a[0].ID))
	}
}

func TestNormalizeMarkdownRejectsTenantOverride(t *testing.T) {
	content := "---\ntenant_id: other\n---\n正文"
	if _, err := NormalizeMarkdown("a.md", content, "global", "", "t1", "formal"); err == nil {
		t.Fatal("expected tenant override rejection")
	}
}

func TestNormalizeMarkdownKeepsFencedHeading(t *testing.T) {
	content := "# 示例\n```md\n# 不是标题\n```\n\n下一段"
	entries, err := NormalizeMarkdown("a.md", content, "global", "", "t1", "formal")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	if !strings.Contains(entries[0].Text, "# 不是标题") {
		t.Fatalf("fenced content = %q", entries[0].Text)
	}
}

func TestNormalizeMarkdownQuoteFingerprintUsesRunes(t *testing.T) {
	text := strings.Repeat("甲", 20) + "middle" + strings.Repeat("乙", 20)
	entries, err := NormalizeMarkdown("a.md", text, "global", "", "t1", "formal")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	runes := []rune(text)
	wantPrefix := string(runes[:16])
	wantSuffix := string(runes[len(runes)-16:])
	if entries[0].QuotePrefix != wantPrefix || entries[0].QuoteSuffix != wantSuffix {
		t.Fatalf("fingerprints = %q, %q, want %q, %q", entries[0].QuotePrefix, entries[0].QuoteSuffix, wantPrefix, wantSuffix)
	}

	short := strings.Repeat("丙", 16)
	entries, err = NormalizeMarkdown("short.md", short, "global", "", "t1", "formal")
	if err != nil {
		t.Fatal(err)
	}
	if entries[0].QuotePrefix != short || entries[0].QuoteSuffix != short {
		t.Fatalf("short fingerprints = %q, %q, want %q", entries[0].QuotePrefix, entries[0].QuoteSuffix, short)
	}
}
