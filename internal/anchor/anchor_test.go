package anchor

import (
	"reflect"
	"testing"
)

func sampleEntries() []Entry {
	return []Entry{
		{ID: "e1", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令为 make build。", QuotePrefix: "构建命令为", QuoteSuffix: "make build。", Status: "active", Version: 2},
		{ID: "e1-old", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "构建命令 make build", QuotePrefix: "构建命令 make build", QuoteSuffix: "构建命令 make build", Status: "historical", Version: 1},
		{ID: "e2", Path: "docs/a.md", Section: "发布", BlockIdx: 1, Text: "发布走 CI 流水线。", QuotePrefix: "发布走", QuoteSuffix: "CI 流水线。", Status: "active", Version: 1},
	}
}

func TestResolveMatrix(t *testing.T) {
	tests := []struct {
		name    string
		entries []Entry
		ref     string
		quote   string
		state   string
		entryID string
		note    string
	}{
		{
			name: "path missing", entries: sampleEntries(), ref: "docs/missing.md#构建~0",
			state: StateUnresolved, note: "路径不存在",
		},
		{
			name: "exact current without quote", entries: sampleEntries(), ref: "docs/a.md#构建~0",
			state: StateResolved, entryID: "e1", note: "精确命中（当前生效版本）",
		},
		{
			name: "historical quote at same anchor", entries: sampleEntries(), ref: "docs/a.md#构建~0", quote: "构建命令 make build",
			state: StateDrifted, entryID: "e1-old", note: "摘录命中历史版本，当前生效版本已更新",
		},
		{
			name: "current quote at same anchor", entries: sampleEntries(), ref: "docs/a.md#构建~0", quote: "构建命令为",
			state: StateResolved, entryID: "e1", note: "精确命中",
		},
		{
			name: "content changed", entries: sampleEntries()[:1], ref: "docs/a.md#构建~0", quote: "构建命令 make build",
			state: StateDrifted, entryID: "e1", note: "摘录与正文不符（内容已变）",
		},
		{
			name: "block moved", entries: sampleEntries(), ref: "docs/a.md#构建~5",
			state: StateDrifted, entryID: "e1", note: "块序号 5→0 已重定位",
		},
		{
			name: "quote relocated to adjacent block", entries: sampleEntries(), ref: "docs/a.md#不存在~9", quote: "发布走",
			state: StateDrifted, entryID: "e2", note: "按摘录重定位到相邻块",
		},
		{
			name: "section and block missing", entries: sampleEntries(), ref: "docs/a.md#不存在~9",
			state: StateUnresolved, note: "路径存在但节/块/摘录均不符",
		},
		{
			name: "case sensitive quote", entries: sampleEntries()[:1], ref: "docs/a.md#构建~0", quote: "构建命令为 MAKE BUILD。",
			state: StateDrifted, entryID: "e1", note: "摘录与正文不符（内容已变）",
		},
		{
			name: "whitespace sensitive quote", entries: sampleEntries()[:1], ref: "docs/a.md#构建~0", quote: "构建命令为  make build。",
			state: StateDrifted, entryID: "e1", note: "摘录与正文不符（内容已变）",
		},
		{
			name: "outer whitespace is not trimmed during comparison", entries: sampleEntries()[:1], ref: "docs/a.md#构建~0", quote: " 构建命令为 ",
			state: StateDrifted, entryID: "e1", note: "摘录与正文不符（内容已变）",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := ResolveRefQuote(test.entries, test.ref, test.quote)
			if result.State != test.state || result.Note != test.note {
				t.Fatalf("state/note = %q/%q, want %q/%q", result.State, result.Note, test.state, test.note)
			}
			gotID := ""
			if result.Entry != nil {
				gotID = result.Entry.ID
			}
			if gotID != test.entryID {
				t.Fatalf("entry = %q, want %q", gotID, test.entryID)
			}
		})
	}
}

func TestResolveUsesFirstAdjacentMatch(t *testing.T) {
	entries := []Entry{
		{ID: "anchor", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "new", QuotePrefix: "new", Status: "active", Version: 2},
		{ID: "first", Path: "docs/a.md", Section: "其他", BlockIdx: 1, Text: "same quote", QuotePrefix: "same quote", Status: "active", Version: 1},
		{ID: "second", Path: "docs/a.md", Section: "另一节", BlockIdx: 2, Text: "same quote", QuotePrefix: "same quote", Status: "active", Version: 1},
	}
	result := ResolveRefQuote(entries, "docs/a.md#构建~0", "same quote")
	if result.State != StateDrifted || result.Entry == nil || result.Entry.ID != "first" {
		t.Fatalf("expected first adjacent match, got %+v", result)
	}
}

func TestParseAndString(t *testing.T) {
	tests := []struct {
		input   string
		want    Ref
		wantErr bool
	}{
		{input: "docs/a.md#构建~2", want: Ref{Path: "docs/a.md", Section: "构建", BlockIdx: 2}},
		{input: "docs/a.md#~0", want: Ref{Path: "docs/a.md"}},
		{input: "docs/a.md", want: Ref{Path: "docs/a.md"}},
		{input: "docs/a.md#构建~abc", want: Ref{Path: "docs/a.md", Section: "构建"}},
		{input: "", wantErr: true},
		{input: "#构建~0", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.input, func(t *testing.T) {
			got, err := Parse(test.input)
			if test.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("Parse = %+v, want %+v", got, test.want)
			}
		})
	}

	ref, err := Parse(" docs/a.md#构建~2 ")
	if err != nil {
		t.Fatal(err)
	}
	if got := ref.String(); got != "docs/a.md#构建~2" {
		t.Fatalf("String = %q", got)
	}
	if got := (Ref{Path: "docs/a.md"}).String(); got != "docs/a.md#~0" {
		t.Fatalf("empty section String = %q", got)
	}
}

func TestFingerprintAndQuote(t *testing.T) {
	tests := []struct {
		text   string
		prefix string
		suffix string
		quote  string
	}{
		{text: ""},
		{text: "  short  ", prefix: "short", suffix: "short", quote: "short"},
		{text: "1234567890123456", prefix: "1234567890123456", suffix: "1234567890123456", quote: "1234567890123456"},
		{text: "12345678901234567", prefix: "1234567890123456", suffix: "2345678901234567", quote: "1234567890123456"},
		{text: "构建命令 make build new", prefix: "构建命令 make build ", suffix: "令 make build new", quote: "构建命令 make build "},
	}
	for _, test := range tests {
		t.Run(test.text, func(t *testing.T) {
			prefix, suffix := Fingerprint(test.text)
			if prefix != test.prefix || suffix != test.suffix {
				t.Fatalf("Fingerprint = %q/%q, want %q/%q", prefix, suffix, test.prefix, test.suffix)
			}
			if got := Quote(test.text); got != test.quote {
				t.Fatalf("Quote = %q, want %q", got, test.quote)
			}
		})
	}
}

func TestSameFingerprint(t *testing.T) {
	base := Entry{Text: "alpha beta", QuotePrefix: "alpha beta", QuoteSuffix: "alpha beta"}
	if !SameFingerprint(base, base) {
		t.Fatal("identical fingerprints should match")
	}
	changed := base
	changed.QuoteSuffix = "different"
	if SameFingerprint(base, changed) {
		t.Fatal("different suffixes should not match")
	}
	missing := Entry{Text: " alpha beta "}
	if !SameFingerprint(base, missing) {
		t.Fatal("missing fingerprint should fall back to trimmed text")
	}
}

func TestAnchorStateFor(t *testing.T) {
	if got := AnchorStateFor(Entry{ID: "x"}, nil); got != StateUnknown {
		t.Fatalf("no active = %q, want %q", got, StateUnknown)
	}
	active := []Entry{
		{ID: "active", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "new text", QuotePrefix: "new text", QuoteSuffix: "new text", Status: "active", Version: 2},
	}
	tests := []struct {
		name  string
		entry Entry
		want  string
	}{
		{name: "same id", entry: active[0], want: StateResolved},
		{name: "same fingerprint", entry: Entry{ID: "old", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "new text", QuotePrefix: "new text", QuoteSuffix: "new text"}, want: StateResolved},
		{name: "same anchor changed", entry: Entry{ID: "old", Path: "docs/a.md", Section: "构建", BlockIdx: 0, Text: "old text", QuotePrefix: "old text", QuoteSuffix: "old text"}, want: StateDrifted},
		{name: "moved block same fingerprint", entry: Entry{ID: "old", Path: "docs/a.md", Section: "构建", BlockIdx: 1, Text: "new text", QuotePrefix: "new text", QuoteSuffix: "new text"}, want: StateDrifted},
		{name: "different content", entry: Entry{ID: "old", Path: "docs/a.md", Section: "其他", BlockIdx: 2, Text: "old text", QuotePrefix: "old text", QuoteSuffix: "old text"}, want: StateDrifted},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := AnchorStateFor(test.entry, active); got != test.want {
				t.Fatalf("AnchorStateFor = %q, want %q", got, test.want)
			}
		})
	}
}

func TestResolveRefInvalid(t *testing.T) {
	result := ResolveRef(sampleEntries(), "")
	if result.State != StateUnresolved || result.Entry != nil || result.Note == "" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestSampleEntriesOrderUnchanged(t *testing.T) {
	entries := sampleEntries()
	before := append([]Entry(nil), entries...)
	ResolveRefQuote(entries, "docs/a.md#构建~0", "构建命令为")
	if !reflect.DeepEqual(entries, before) {
		t.Fatal("Resolve mutated input entries")
	}
}
