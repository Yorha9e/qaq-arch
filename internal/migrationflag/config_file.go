package migrationflag

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// UpdateFile atomically sets a tenant/project/scope rollout mode in a config file.
func UpdateFile(path, tenantID, projectID, scope string, mode Mode) error {
	return updateFile(path, tenantID, projectID, scope, mode, nil)
}

// UpdateFileValidated validates the temporary config before replacing the original.
func UpdateFileValidated(path, tenantID, projectID, scope string, mode Mode, validate func(string) error) error {
	return updateFile(path, tenantID, projectID, scope, mode, validate)
}

func updateFile(path, tenantID, projectID, scope string, mode Mode, validate func(string) error) error {
	if strings.TrimSpace(tenantID) == "" {
		return fmt.Errorf("migration: tenant_id is required")
	}
	if err := validateMode(mode); err != nil {
		return err
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
	start, end := -1, len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "[migration]" {
			start = i
			continue
		}
		if start >= 0 && i > start && strings.HasPrefix(trimmed, "[") {
			end = i
			break
		}
	}
	if start < 0 {
		return fmt.Errorf("migration: [migration] section not found")
	}

	field, key := "tenant_modes", tenantID
	if scope != "" {
		field, key = "scope_modes", tenantID+":"+scope
	} else if projectID != "" {
		field, key = "project_modes", tenantID+"/"+projectID
	}
	values := make(map[string]string)
	found := false
	for i := start + 1; i < end; i++ {
		raw, ok := inlineTableValue(lines[i], field)
		if !ok {
			continue
		}
		parsed, err := parseInlineStringMap(raw)
		if err != nil {
			return fmt.Errorf("migration: parse %s: %w", field, err)
		}
		values = parsed
		found = true
		break
	}
	values[key] = string(mode)
	replacement := field + " = " + formatInlineStringMap(values)
	if found {
		for i := start + 1; i < end; i++ {
			if _, ok := inlineTableValue(lines[i], field); ok {
				lines[i] = replacement
				break
			}
		}
	} else {
		lines = append(lines[:end], append([]string{replacement}, lines[end:]...)...)
	}

	updated := strings.Join(lines, "\n")
	if err := writeFileAtomic(path, []byte(updated), validate); err != nil {
		return err
	}
	return nil
}

// ClearFile atomically removes a tenant/project/scope override.
func ClearFile(path, tenantID, projectID, scope string) error {
	if strings.TrimSpace(tenantID) == "" {
		return fmt.Errorf("migration: tenant_id is required")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
	start, end := -1, len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "[migration]" {
			start = i
			continue
		}
		if start >= 0 && i > start && strings.HasPrefix(trimmed, "[") {
			end = i
			break
		}
	}
	if start < 0 {
		return fmt.Errorf("migration: [migration] section not found")
	}
	field, key := "tenant_modes", tenantID
	if scope != "" {
		field, key = "scope_modes", tenantID+":"+scope
	} else if projectID != "" {
		field, key = "project_modes", tenantID+"/"+projectID
	}
	for i := start + 1; i < end; i++ {
		raw, ok := inlineTableValue(lines[i], field)
		if !ok {
			continue
		}
		values, err := parseInlineStringMap(raw)
		if err != nil {
			return fmt.Errorf("migration: parse %s: %w", field, err)
		}
		delete(values, key)
		lines[i] = field + " = " + formatInlineStringMap(values)
		break
	}
	return writeFileAtomic(path, []byte(strings.Join(lines, "\n")), nil)
}

func inlineTableValue(line, field string) (string, bool) {
	key, raw, ok := strings.Cut(line, "=")
	if !ok || strings.TrimSpace(key) != field {
		return "", false
	}
	return strings.TrimSpace(stripInlineComment(raw)), true
}

func stripInlineComment(raw string) string {
	quoted := false
	escaped := false
	for i, char := range raw {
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
			return raw[:i]
		}
	}
	return raw
}

func parseInlineStringMap(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "{") || !strings.HasSuffix(raw, "}") {
		return nil, fmt.Errorf("must be an inline table")
	}
	body := strings.TrimSpace(raw[1 : len(raw)-1])
	result := make(map[string]string)
	if body == "" {
		return result, nil
	}
	parts, err := splitInlineParts(body)
	if err != nil {
		return nil, err
	}
	for _, part := range parts {
		key, value, ok := strings.Cut(part, "=")
		if !ok {
			return nil, fmt.Errorf("invalid inline table item %q", part)
		}
		key, err = unquoteInline(strings.TrimSpace(key))
		if err != nil {
			return nil, err
		}
		value, err = unquoteInline(strings.TrimSpace(value))
		if err != nil {
			return nil, err
		}
		result[key] = value
	}
	return result, nil
}

func splitInlineParts(body string) ([]string, error) {
	var parts []string
	start := 0
	quoted := false
	escaped := false
	for i, char := range body {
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
		if char == ',' && !quoted {
			parts = append(parts, strings.TrimSpace(body[start:i]))
			start = i + 1
		}
	}
	if quoted {
		return nil, fmt.Errorf("unterminated string")
	}
	parts = append(parts, strings.TrimSpace(body[start:]))
	return parts, nil
}

func unquoteInline(value string) (string, error) {
	if strings.HasPrefix(value, "\"") {
		return strconv.Unquote(value)
	}
	if strings.HasPrefix(value, "'") {
		if len(value) < 2 || !strings.HasSuffix(value, "'") {
			return "", fmt.Errorf("invalid literal string")
		}
		return value[1 : len(value)-1], nil
	}
	return value, nil
}

func formatInlineStringMap(values map[string]string) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	items := make([]string, 0, len(keys))
	for _, key := range keys {
		items = append(items, strconv.Quote(key)+" = "+strconv.Quote(values[key]))
	}
	if len(items) == 0 {
		return "{}"
	}
	return "{ " + strings.Join(items, ", ") + " }"
}

func writeFileAtomic(path string, content []byte, validate func(string) error) error {
	dir := filepath.Dir(path)
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	file, err := os.CreateTemp(dir, ".migration-config-*")
	if err != nil {
		return err
	}
	tmp := file.Name()
	defer func() { _ = os.Remove(tmp) }()
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if validate != nil {
		if err := validate(tmp); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if directory, err := os.Open(dir); err == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return nil
}
