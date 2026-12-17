package policy

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func loadProfile(path string) (*profileDocument, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("policy: open %s: %w", path, err)
	}
	defer file.Close()

	root := make(map[string]any)
	table := root
	scanner := bufio.NewScanner(file)
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(stripComment(scanner.Text()))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") || strings.HasPrefix(line, "[[") {
				return nil, profileParseError(path, lineNumber, "invalid table header")
			}
			name := strings.TrimSpace(line[1 : len(line)-1])
			if name == "" {
				return nil, profileParseError(path, lineNumber, "empty table name")
			}
			table = root
			for _, part := range strings.Split(name, ".") {
				part = strings.TrimSpace(part)
				if part == "" {
					return nil, profileParseError(path, lineNumber, "invalid table name")
				}
				existing, exists := table[part]
				if !exists {
					next := make(map[string]any)
					table[part] = next
					table = next
					continue
				}
				next, ok := existing.(map[string]any)
				if !ok {
					return nil, profileParseError(path, lineNumber, "table conflicts with key %q", part)
				}
				table = next
			}
			continue
		}

		key, raw, ok := splitAssignment(line)
		if !ok {
			return nil, profileParseError(path, lineNumber, "expected key = value")
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, profileParseError(path, lineNumber, "empty key")
		}
		if _, exists := table[key]; exists {
			return nil, profileParseError(path, lineNumber, "duplicate key %q", key)
		}
		value, err := parseProfileValue(strings.TrimSpace(raw))
		if err != nil {
			return nil, profileParseError(path, lineNumber, "%v", err)
		}
		table[key] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("policy: read %s: %w", path, err)
	}

	patch, schemaVersion, policyID, version, err := compileProfileMap(root)
	if err != nil {
		return nil, fmt.Errorf("policy: %s: %w", path, err)
	}
	return &profileDocument{
		name:          strings.TrimSuffix(filepath.Base(path), ".toml"),
		policyID:      policyID,
		schemaVersion: schemaVersion,
		version:       version,
		patch:         patch,
	}, nil
}

func compileProfileMap(root map[string]any) (map[string]any, string, string, string, error) {
	allowedRoot := stringSet(
		"schema_version", "policy_id", "policy_version",
		"search_inline_text_max_chars", "fetch_evidence_text_max_chars",
		"fetch_document_text_max_chars", "fetch_document_page_size",
		"upload_max_bytes", "upload_max_total_bytes", "upload_chunk_size_bytes",
		"feedback_enabled", "feedback_shadow_enabled", "feedback_max_target_refs",
		"top_k", "context_budget", "min_sim", "recall", "upload", "feedback", "compatibility",
	)
	for key := range root {
		if !allowedRoot[key] {
			return nil, "", "", "", fmt.Errorf("unknown key %q", key)
		}
	}

	schemaVersion, err := requiredString(root, "schema_version")
	if err != nil {
		return nil, "", "", "", err
	}
	policyID, err := requiredString(root, "policy_id")
	if err != nil {
		return nil, "", "", "", err
	}
	if !validPolicyID(policyID) {
		return nil, "", "", "", fmt.Errorf("invalid policy_id %q", policyID)
	}
	version := ""
	if raw, exists := root["policy_version"]; exists {
		value, ok := raw.(string)
		if !ok || !validPolicyID(value) {
			return nil, "", "", "", fmt.Errorf("policy_version must be a valid identifier")
		}
		version = value
	}

	patch := make(map[string]any)
	for key, value := range root {
		switch key {
		case "schema_version", "policy_id", "policy_version", "recall", "upload", "feedback", "compatibility":
			continue
		default:
			patch[key] = value
		}
	}

	recallKeys := stringSet(
		"dense", "bm25", "entity", "title", "time", "per_channel_k", "bm25_k",
		"rrf_k", "pool_cap", "bm25_theta", "bm25_qualified_rank",
	)
	if raw, exists := root["recall"]; exists {
		table, ok := raw.(map[string]any)
		if !ok {
			return nil, "", "", "", fmt.Errorf("recall must be a table")
		}
		for key, value := range table {
			if !recallKeys[key] {
				return nil, "", "", "", fmt.Errorf("unknown recall key %q", key)
			}
			patch["recall."+key] = value
		}
	}

	uploadKeys := stringSet("max_bytes", "max_total_bytes", "chunk_size_bytes", "require_checksum")
	if raw, exists := root["upload"]; exists {
		table, ok := raw.(map[string]any)
		if !ok {
			return nil, "", "", "", fmt.Errorf("upload must be a table")
		}
		for key, value := range table {
			if !uploadKeys[key] {
				return nil, "", "", "", fmt.Errorf("unknown upload key %q", key)
			}
			switch key {
			case "max_bytes":
				if _, exists := root["upload_max_bytes"]; exists {
					return nil, "", "", "", fmt.Errorf("upload.max_bytes duplicates upload_max_bytes")
				}
				patch["upload_max_bytes"] = value
			case "max_total_bytes":
				if _, exists := root["upload_max_total_bytes"]; exists {
					return nil, "", "", "", fmt.Errorf("upload.max_total_bytes duplicates upload_max_total_bytes")
				}
				patch["upload_max_total_bytes"] = value
			case "chunk_size_bytes":
				if _, exists := root["upload_chunk_size_bytes"]; exists {
					return nil, "", "", "", fmt.Errorf("upload.chunk_size_bytes duplicates upload_chunk_size_bytes")
				}
				patch["upload_chunk_size_bytes"] = value
			case "require_checksum":
				if _, ok := value.(bool); !ok {
					return nil, "", "", "", fmt.Errorf("upload.require_checksum must be a boolean")
				}
			}
		}
	}

	feedbackKeys := stringSet("enabled", "shadow_enabled", "max_target_refs")
	if raw, exists := root["feedback"]; exists {
		table, ok := raw.(map[string]any)
		if !ok {
			return nil, "", "", "", fmt.Errorf("feedback must be a table")
		}
		for key, value := range table {
			if !feedbackKeys[key] {
				return nil, "", "", "", fmt.Errorf("unknown feedback key %q", key)
			}
			switch key {
			case "enabled":
				if _, exists := root["feedback_enabled"]; exists {
					return nil, "", "", "", fmt.Errorf("feedback.enabled duplicates feedback_enabled")
				}
				patch["feedback_enabled"] = value
			case "shadow_enabled":
				if _, exists := root["feedback_shadow_enabled"]; exists {
					return nil, "", "", "", fmt.Errorf("feedback.shadow_enabled duplicates feedback_shadow_enabled")
				}
				patch["feedback_shadow_enabled"] = value
			case "max_target_refs":
				if _, exists := root["feedback_max_target_refs"]; exists {
					return nil, "", "", "", fmt.Errorf("feedback.max_target_refs duplicates feedback_max_target_refs")
				}
				patch["feedback_max_target_refs"] = value
			}
		}
	}

	if raw, exists := root["compatibility"]; exists {
		table, ok := raw.(map[string]any)
		if !ok {
			return nil, "", "", "", fmt.Errorf("compatibility must be a table")
		}
		for key, value := range table {
			if key != "allow_legacy_sync" {
				return nil, "", "", "", fmt.Errorf("unknown compatibility key %q", key)
			}
			if _, ok := value.(bool); !ok {
				return nil, "", "", "", fmt.Errorf("compatibility.allow_legacy_sync must be a boolean")
			}
		}
	}

	// Validate each document independently by applying it to the defaults. This
	// catches bad scalar types and out-of-range values before Reload can publish.
	candidate := DefaultProfile()
	candidate.PolicyID = policyID
	candidate.SchemaVersion = schemaVersion
	for key, value := range patch {
		if err := applyValue(&candidate, key, value); err != nil {
			return nil, "", "", "", err
		}
	}
	if err := validateProfile(candidate); err != nil {
		return nil, "", "", "", err
	}
	return patch, schemaVersion, policyID, version, nil
}

func applyValue(profile *Profile, key string, value any) error {
	switch key {
	case "search_inline_text_max_chars":
		parsed, err := profileInt(value)
		if err != nil {
			return err
		}
		profile.SearchInlineTextMaxChars = parsed
	case "fetch_evidence_text_max_chars":
		parsed, err := profileInt(value)
		if err != nil {
			return err
		}
		profile.FetchEvidenceTextMaxChars = parsed
	case "fetch_document_text_max_chars":
		parsed, err := profileInt(value)
		if err != nil {
			return err
		}
		profile.FetchDocumentTextMaxChars = parsed
	case "fetch_document_page_size":
		parsed, err := profileInt(value)
		if err != nil {
			return err
		}
		profile.FetchDocumentPageSize = parsed
	case "upload_max_bytes":
		parsed, err := profileInt64(value)
		if err != nil {
			return err
		}
		profile.UploadMaxBytes = parsed
	case "upload_max_total_bytes":
		parsed, err := profileInt64(value)
		if err != nil {
			return err
		}
		profile.UploadMaxTotalBytes = parsed
	case "upload_chunk_size_bytes":
		parsed, err := profileInt64(value)
		if err != nil {
			return err
		}
		profile.UploadChunkSizeBytes = parsed
	case "feedback_enabled":
		parsed, ok := value.(bool)
		if !ok {
			return fmt.Errorf("must be a boolean")
		}
		profile.FeedbackEnabled = parsed
	case "feedback_shadow_enabled":
		parsed, ok := value.(bool)
		if !ok {
			return fmt.Errorf("must be a boolean")
		}
		profile.FeedbackShadowEnabled = parsed
	case "feedback_max_target_refs":
		parsed, err := profileInt(value)
		if err != nil {
			return err
		}
		profile.FeedbackMaxTargetRefs = parsed
	case "top_k":
		parsed, err := profileInt(value)
		if err != nil {
			return err
		}
		profile.TopK = parsed
	case "context_budget":
		parsed, err := profileInt(value)
		if err != nil {
			return err
		}
		profile.ContextBudget = parsed
	case "min_sim":
		parsed, err := profileFloat(value)
		if err != nil {
			return err
		}
		profile.MinSim = parsed
	case "recall.dense":
		parsed, ok := value.(bool)
		if !ok {
			return fmt.Errorf("must be a boolean")
		}
		profile.Recall.Dense = parsed
	case "recall.bm25":
		parsed, ok := value.(bool)
		if !ok {
			return fmt.Errorf("must be a boolean")
		}
		profile.Recall.BM25 = parsed
	case "recall.entity":
		parsed, ok := value.(bool)
		if !ok {
			return fmt.Errorf("must be a boolean")
		}
		profile.Recall.Entity = parsed
	case "recall.title":
		parsed, ok := value.(bool)
		if !ok {
			return fmt.Errorf("must be a boolean")
		}
		profile.Recall.Title = parsed
	case "recall.time":
		parsed, ok := value.(bool)
		if !ok {
			return fmt.Errorf("must be a boolean")
		}
		profile.Recall.Time = parsed
	case "recall.per_channel_k":
		parsed, err := profileInt(value)
		if err != nil {
			return err
		}
		profile.Recall.PerChannelK = parsed
	case "recall.bm25_k":
		parsed, err := profileInt(value)
		if err != nil {
			return err
		}
		profile.Recall.BM25K = parsed
	case "recall.rrf_k":
		parsed, err := profileInt(value)
		if err != nil {
			return err
		}
		profile.Recall.RRFK = parsed
	case "recall.pool_cap":
		parsed, err := profileInt(value)
		if err != nil {
			return err
		}
		profile.Recall.PoolCap = parsed
	case "recall.bm25_theta":
		parsed, err := profileFloat(value)
		if err != nil {
			return err
		}
		profile.Recall.BM25Theta = parsed
	case "recall.bm25_qualified_rank":
		parsed, err := profileInt(value)
		if err != nil {
			return err
		}
		profile.Recall.BM25QualifiedRank = parsed
	default:
		return fmt.Errorf("unknown policy field")
	}
	return nil
}

func requiredString(values map[string]any, key string) (string, error) {
	raw, exists := values[key]
	if !exists {
		return "", fmt.Errorf("%s is required", key)
	}
	value, ok := raw.(string)
	if !ok || value == "" {
		return "", fmt.Errorf("%s must be a non-empty string", key)
	}
	return value, nil
}

func profileInt(value any) (int, error) {
	number, ok := value.(int64)
	if !ok || int64(int(number)) != number {
		return 0, fmt.Errorf("must be an integer")
	}
	return int(number), nil
}

func profileInt64(value any) (int64, error) {
	number, ok := value.(int64)
	if !ok {
		return 0, fmt.Errorf("must be an integer")
	}
	return number, nil
}

func profileFloat(value any) (float64, error) {
	switch number := value.(type) {
	case float64:
		return number, nil
	case int64:
		return float64(number), nil
	default:
		return 0, fmt.Errorf("must be a number")
	}
}

func parseProfileValue(raw string) (any, error) {
	if strings.HasPrefix(raw, "\"") {
		value, err := strconv.Unquote(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid string: %w", err)
		}
		return value, nil
	}
	if strings.HasPrefix(raw, "'") {
		if len(raw) < 2 || !strings.HasSuffix(raw, "'") {
			return nil, fmt.Errorf("invalid literal string")
		}
		return raw[1 : len(raw)-1], nil
	}
	switch raw {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	number := strings.ReplaceAll(raw, "_", "")
	if value, err := strconv.ParseInt(number, 10, 64); err == nil {
		return value, nil
	}
	if strings.ContainsAny(number, ".eE") {
		if value, err := strconv.ParseFloat(number, 64); err == nil {
			return value, nil
		}
	}
	return nil, fmt.Errorf("unsupported value %q", raw)
}

func splitAssignment(line string) (string, string, bool) {
	quoted := false
	escaped := false
	for index, char := range line {
		if escaped {
			escaped = false
			continue
		}
		if char == '\\' && quoted {
			escaped = true
			continue
		}
		if char == '"' {
			quoted = !quoted
			continue
		}
		if char == '=' && !quoted {
			return strings.TrimSpace(line[:index]), strings.TrimSpace(line[index+1:]), true
		}
	}
	return "", "", false
}

func stripComment(line string) string {
	quoted := false
	escaped := false
	for index, char := range line {
		if escaped {
			escaped = false
			continue
		}
		if char == '\\' && quoted {
			escaped = true
			continue
		}
		if char == '"' {
			quoted = !quoted
			continue
		}
		if char == '#' && !quoted {
			return line[:index]
		}
	}
	return line
}

func stringSet(values ...string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	return set
}

func profileParseError(path string, line int, format string, args ...any) error {
	return fmt.Errorf("policy: %s:%d: %s", path, line, fmt.Sprintf(format, args...))
}
