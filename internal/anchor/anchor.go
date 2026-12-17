// Package anchor 实现 SourceRef 的确定性解析与引用漂移判定。
//
// 解析流程：路径定位 → 同锚点摘录消歧 → 邻域搜索 → unresolved。
// 本包只处理纯数据，不访问 store、index、网络或权限系统。
package anchor

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	StateResolved   = "resolved"
	StateDrifted    = "drifted"
	StateUnresolved = "unresolved"
	StateUnknown    = "unknown"

	// FingerprintLen 是 quote 前后缀指纹的 rune 长度。
	FingerprintLen = 16
)

// Ref 是解析后的 SourceRef。
type Ref struct {
	Path     string
	Section  string
	BlockIdx int
}

// Parse 解析 "path#section~block_idx"；block_idx 缺省或非法时为 0。
func Parse(s string) (Ref, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Ref{}, fmt.Errorf("anchor: 空 SourceRef")
	}
	path := s
	section := ""
	block := 0
	if i := strings.IndexByte(s, '#'); i >= 0 {
		path = s[:i]
		rest := s[i+1:]
		if j := strings.IndexByte(rest, '~'); j >= 0 {
			section = rest[:j]
			if n, err := strconv.Atoi(rest[j+1:]); err == nil {
				block = n
			}
		} else {
			section = rest
		}
	}
	if path == "" {
		return Ref{}, fmt.Errorf("anchor: SourceRef 缺路径: %q", s)
	}
	return Ref{Path: path, Section: section, BlockIdx: block}, nil
}

// String 还原为规范 SourceRef。
func (r Ref) String() string {
	if r.Section == "" && r.BlockIdx == 0 {
		return r.Path + "#~0"
	}
	return fmt.Sprintf("%s#%s~%d", r.Path, r.Section, r.BlockIdx)
}

// Entry 是参与解析的最小条目视图。
type Entry struct {
	ID          string
	Path        string
	Section     string
	BlockIdx    int
	Text        string
	QuotePrefix string
	QuoteSuffix string
	Status      string
	Version     int64
}

// Result 是解析结果。Note 保留旧实现的分支原因，用于 golden 对拍与审计。
type Result struct {
	Entry *Entry
	State string
	Note  string
}

// Fingerprint 返回正文去首尾空白后的前/后 16 rune；短文本前后缀均为全文。
func Fingerprint(text string) (string, string) {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= FingerprintLen {
		return string(runes), string(runes)
	}
	return string(runes[:FingerprintLen]), string(runes[len(runes)-FingerprintLen:])
}

// Quote 返回客户端构造期望摘录时使用的前 16 rune。
func Quote(text string) string {
	prefix, _ := Fingerprint(text)
	return prefix
}

// SameFingerprint 比较两个条目的 quote 指纹；任一方缺少前缀时退化为正文比较。
func SameFingerprint(a, b Entry) bool {
	if a.QuotePrefix != "" && b.QuotePrefix != "" {
		return a.QuotePrefix == b.QuotePrefix && a.QuoteSuffix == b.QuoteSuffix
	}
	return strings.TrimSpace(a.Text) == strings.TrimSpace(b.Text)
}

// AnchorStateFor 计算 retrieve 侧 anchor_state。active 必须预先按 project/scope/path 过滤。
func AnchorStateFor(entry Entry, active []Entry) string {
	if len(active) == 0 {
		return StateUnknown
	}
	for _, candidate := range active {
		if candidate.ID == entry.ID {
			return StateResolved
		}
	}
	for _, candidate := range active {
		if candidate.Section == entry.Section && candidate.BlockIdx == entry.BlockIdx {
			if SameFingerprint(candidate, entry) {
				return StateResolved
			}
			return StateDrifted
		}
	}
	for _, candidate := range active {
		if SameFingerprint(candidate, entry) {
			return StateDrifted
		}
	}
	return StateDrifted
}

// Resolve 对一组条目解析 ref。entries 的顺序必须稳定；跨块摘录重定位沿用旧实现的首个匹配语义。
func Resolve(entries []Entry, ref Ref, expectQuote string) Result {
	var samePath []*Entry
	for i := range entries {
		if entries[i].Path == ref.Path {
			samePath = append(samePath, &entries[i])
		}
	}
	if len(samePath) == 0 {
		return Result{State: StateUnresolved, Note: "路径不存在"}
	}

	var atAnchor []*Entry
	for _, entry := range samePath {
		if entry.Section == ref.Section && entry.BlockIdx == ref.BlockIdx {
			atAnchor = append(atAnchor, entry)
		}
	}
	if len(atAnchor) > 0 {
		if expectQuote == "" {
			return Result{Entry: pickCurrent(atAnchor), State: StateResolved, Note: "精确命中（当前生效版本）"}
		}
		var quoted []*Entry
		for _, entry := range atAnchor {
			if quoteMatch(entry, expectQuote) {
				quoted = append(quoted, entry)
			}
		}
		if len(quoted) > 0 {
			best := pickCurrent(quoted)
			if current := pickCurrent(atAnchor); current.ID != best.ID {
				return Result{Entry: best, State: StateDrifted, Note: "摘录命中历史版本，当前生效版本已更新"}
			}
			return Result{Entry: best, State: StateResolved, Note: "精确命中"}
		}
		for _, entry := range samePath {
			if quoteMatch(entry, expectQuote) {
				return Result{Entry: entry, State: StateDrifted, Note: "按摘录重定位到相邻块"}
			}
		}
		return Result{Entry: pickCurrent(atAnchor), State: StateDrifted, Note: "摘录与正文不符（内容已变）"}
	}

	var sameSection []*Entry
	for _, entry := range samePath {
		if entry.Section == ref.Section {
			sameSection = append(sameSection, entry)
		}
	}
	if len(sameSection) > 0 {
		best := pickCurrent(sameSection)
		return Result{Entry: best, State: StateDrifted, Note: fmt.Sprintf("块序号 %d→%d 已重定位", ref.BlockIdx, best.BlockIdx)}
	}

	if expectQuote != "" {
		for _, entry := range samePath {
			if quoteMatch(entry, expectQuote) {
				return Result{Entry: entry, State: StateDrifted, Note: "按摘录重定位到相邻块"}
			}
		}
	}
	return Result{State: StateUnresolved, Note: "路径存在但节/块/摘录均不符"}
}

func quoteMatch(entry *Entry, quote string) bool {
	if quote == "" {
		return true
	}
	if entry.QuotePrefix != "" && entry.QuotePrefix == quote {
		return true
	}
	return strings.Contains(entry.Text, quote)
}

// QuoteMatches 判断期望摘录是否命中条目；空摘录视为匹配。
func QuoteMatches(entry Entry, quote string) bool {
	return quoteMatch(&entry, quote)
}

func pickCurrent(list []*Entry) *Entry {
	if len(list) == 0 {
		return nil
	}
	best := list[0]
	for _, entry := range list[1:] {
		if betterVersion(entry, best) {
			best = entry
		}
	}
	return best
}

func betterVersion(a, b *Entry) bool {
	ra, rb := statusRank(a.Status), statusRank(b.Status)
	if ra != rb {
		return ra < rb
	}
	return a.Version > b.Version
}

func statusRank(status string) int {
	switch status {
	case "active":
		return 0
	case "pending":
		return 1
	case "historical":
		return 2
	default:
		return 3
	}
}

// ResolveRef 是不带期望摘录的便捷入口。
func ResolveRef(entries []Entry, sourceRef string) Result {
	return ResolveRefQuote(entries, sourceRef, "")
}

// ResolveRefQuote 是带期望摘录的便捷入口。
func ResolveRefQuote(entries []Entry, sourceRef, expectQuote string) Result {
	ref, err := Parse(sourceRef)
	if err != nil {
		return Result{State: StateUnresolved, Note: err.Error()}
	}
	return Resolve(entries, ref, expectQuote)
}

// MakeRef 由条目字段构造 SourceRef。
func MakeRef(path, section string, blockIdx int) string {
	return Ref{Path: path, Section: section, BlockIdx: blockIdx}.String()
}
