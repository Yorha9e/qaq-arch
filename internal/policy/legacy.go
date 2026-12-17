package policy

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// LegacyConfigToProfile 将旧 qaq-agent config 的检索/召回段迁移为编译后的 Policy Profile。
// 其他段（llm/storage/server/feishu/bench 等）不属于 PolicySnapshot，显式忽略。
func LegacyConfigToProfile(data []byte, policyID string) (Profile, error) {
	if !validPolicyID(policyID) {
		return Profile{}, fmt.Errorf("policy: invalid legacy policy_id %q", policyID)
	}
	profile := DefaultProfile()
	profile.PolicyID = policyID
	profile.ContextBudget = 0

	seen := make(map[string]bool)
	creditContextBudget := 0
	section := ""
	scanner := bufio.NewScanner(bytes.NewReader(data))
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(stripComment(scanner.Text()))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if strings.HasPrefix(line, "[[") {
				if !strings.HasSuffix(line, "]]") {
					return Profile{}, fmt.Errorf("policy: legacy config:%d: invalid table header", lineNumber)
				}
				section = ""
				continue
			}
			if !strings.HasSuffix(line, "]") {
				return Profile{}, fmt.Errorf("policy: legacy config:%d: invalid table header", lineNumber)
			}
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if section != "retrieval" && section != "recall" && section != "credit" {
			continue
		}
		key, raw, ok := splitAssignment(line)
		if !ok {
			return Profile{}, fmt.Errorf("policy: legacy config:%d: expected key = value", lineNumber)
		}
		key = strings.TrimSpace(key)
		if section == "credit" {
			switch key {
			case "context_budget":
			case "supplement_rounds", "selection", "weights", "penalty", "fusion", "bands", "attribution", "answer":
				continue
			default:
				return Profile{}, fmt.Errorf("policy: legacy config:%d: unknown credit key %q", lineNumber, key)
			}
		}
		identity := section + "." + key
		if seen[identity] {
			return Profile{}, fmt.Errorf("policy: legacy config:%d: duplicate key %q", lineNumber, identity)
		}
		seen[identity] = true
		value, err := parseProfileValue(strings.TrimSpace(raw))
		if err != nil {
			return Profile{}, fmt.Errorf("policy: legacy config:%d: %w", lineNumber, err)
		}

		switch section {
		case "retrieval":
			switch key {
			case "top_k":
				parsed, err := legacyInt(value)
				if err != nil {
					return Profile{}, fmt.Errorf("policy: legacy config:%d: top_k: %w", lineNumber, err)
				}
				if parsed > 0 {
					profile.TopK = parsed
				} else {
					profile.TopK = 20
				}
			case "context_budget":
				parsed, err := legacyInt(value)
				if err != nil {
					return Profile{}, fmt.Errorf("policy: legacy config:%d: context_budget: %w", lineNumber, err)
				}
				if parsed > 0 {
					profile.ContextBudget = parsed
				}
			case "min_sim":
				parsed, err := legacyFloat(value)
				if err != nil {
					return Profile{}, fmt.Errorf("policy: legacy config:%d: min_sim: %w", lineNumber, err)
				}
				if parsed > 0 {
					profile.MinSim = parsed
				} else {
					profile.MinSim = 0.55
				}
			default:
				return Profile{}, fmt.Errorf("policy: legacy config:%d: unknown retrieval key %q", lineNumber, key)
			}
		case "recall":
			switch key {
			case "dense", "bm25", "entity", "title", "time":
				parsed, ok := value.(bool)
				if !ok {
					return Profile{}, fmt.Errorf("policy: legacy config:%d: %s must be boolean", lineNumber, key)
				}
				switch key {
				case "dense":
					profile.Recall.Dense = parsed
				case "bm25":
					profile.Recall.BM25 = parsed
				case "entity":
					profile.Recall.Entity = parsed
				case "title":
					profile.Recall.Title = parsed
				case "time":
					profile.Recall.Time = parsed
				}
			case "per_channel_k", "rrf_k", "pool_cap", "bm25_qualified_rank":
				parsed, err := legacyInt(value)
				if err != nil {
					return Profile{}, fmt.Errorf("policy: legacy config:%d: %s: %w", lineNumber, key, err)
				}
				if parsed <= 0 {
					continue
				}
				switch key {
				case "per_channel_k":
					profile.Recall.PerChannelK = parsed
				case "rrf_k":
					profile.Recall.RRFK = parsed
				case "pool_cap":
					profile.Recall.PoolCap = parsed
				case "bm25_qualified_rank":
					profile.Recall.BM25QualifiedRank = parsed
				}
			case "bm25_k":
				parsed, err := legacyInt(value)
				if err != nil {
					return Profile{}, fmt.Errorf("policy: legacy config:%d: bm25_k: %w", lineNumber, err)
				}
				if parsed < 0 {
					return Profile{}, fmt.Errorf("policy: legacy config:%d: bm25_k must be non-negative", lineNumber)
				}
				profile.Recall.BM25K = parsed
			case "bm25_theta":
				parsed, err := legacyFloat(value)
				if err != nil {
					return Profile{}, fmt.Errorf("policy: legacy config:%d: bm25_theta: %w", lineNumber, err)
				}
				profile.Recall.BM25Theta = parsed
			default:
				return Profile{}, fmt.Errorf("policy: legacy config:%d: unknown recall key %q", lineNumber, key)
			}
		case "credit":
			parsed, err := legacyInt(value)
			if err != nil {
				return Profile{}, fmt.Errorf("policy: legacy config:%d: credit.context_budget: %w", lineNumber, err)
			}
			if parsed > 0 {
				creditContextBudget = parsed
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return Profile{}, fmt.Errorf("policy: read legacy config: %w", err)
	}
	profile.ContextBudget = creditContextBudget
	if profile.ContextBudget <= 0 {
		profile.ContextBudget = 6
	}
	if err := validateProfile(profile); err != nil {
		return Profile{}, fmt.Errorf("policy: invalid legacy profile: %w", err)
	}
	return profile, nil
}

// ConvertLegacyConfig 将旧 config 渲染为 qaq-arch 严格 TOML profile。
func ConvertLegacyConfig(data []byte, policyID, profileVersion string) ([]byte, error) {
	if !validPolicyID(profileVersion) {
		return nil, fmt.Errorf("policy: invalid legacy profile_version %q", profileVersion)
	}
	profile, err := LegacyConfigToProfile(data, policyID)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	fmt.Fprintf(&out, "schema_version = %s\n", strconv.Quote(profile.SchemaVersion))
	fmt.Fprintf(&out, "policy_id = %s\n", strconv.Quote(profile.PolicyID))
	fmt.Fprintf(&out, "policy_version = %s\n", strconv.Quote(profileVersion))
	fmt.Fprintf(&out, "search_inline_text_max_chars = %d\n", profile.SearchInlineTextMaxChars)
	fmt.Fprintf(&out, "top_k = %d\n", profile.TopK)
	fmt.Fprintf(&out, "context_budget = %d\n", profile.ContextBudget)
	fmt.Fprintf(&out, "min_sim = %s\n", formatPolicyFloat(profile.MinSim))
	out.WriteString("\n[recall]\n")
	fmt.Fprintf(&out, "dense = %t\n", profile.Recall.Dense)
	fmt.Fprintf(&out, "bm25 = %t\n", profile.Recall.BM25)
	fmt.Fprintf(&out, "entity = %t\n", profile.Recall.Entity)
	fmt.Fprintf(&out, "title = %t\n", profile.Recall.Title)
	fmt.Fprintf(&out, "time = %t\n", profile.Recall.Time)
	fmt.Fprintf(&out, "per_channel_k = %d\n", profile.Recall.PerChannelK)
	fmt.Fprintf(&out, "bm25_k = %d\n", profile.Recall.BM25K)
	fmt.Fprintf(&out, "rrf_k = %d\n", profile.Recall.RRFK)
	fmt.Fprintf(&out, "pool_cap = %d\n", profile.Recall.PoolCap)
	fmt.Fprintf(&out, "bm25_theta = %s\n", formatPolicyFloat(profile.Recall.BM25Theta))
	fmt.Fprintf(&out, "bm25_qualified_rank = %d\n", profile.Recall.BM25QualifiedRank)
	return []byte(out.String()), nil
}

func formatPolicyFloat(value float64) string {
	formatted := strconv.FormatFloat(value, 'g', -1, 64)
	if !strings.ContainsAny(formatted, ".eE") {
		formatted += ".0"
	}
	return formatted
}

func legacyInt(value any) (int, error) {
	number, ok := value.(int64)
	if !ok {
		return 0, fmt.Errorf("must be integer")
	}
	return int(number), nil
}

func legacyFloat(value any) (float64, error) {
	switch number := value.(type) {
	case float64:
		return number, nil
	case int64:
		return float64(number), nil
	default:
		return 0, fmt.Errorf("must be number")
	}
}
