package config

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/migrationflag"
)

type configValue = any

func parseTOML(path string) (map[string]configValue, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("config: open %s: %w", path, err)
	}
	defer file.Close()
	return parseTOMLReader(file, path)
}

func parseTOMLReader(reader io.Reader, source string) (map[string]configValue, error) {
	return parseTOMLWithKeyCheck(reader, source, nil)
}

func parseTOMLWithKeyCheck(reader io.Reader, source string, checkKey func(string) error) (map[string]configValue, error) {
	values := make(map[string]configValue)
	seenTables := make(map[string]bool)
	section := ""
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(stripTOMLComment(scanner.Text()))
		if lineNumber == 1 {
			line = strings.TrimPrefix(line, "\ufeff")
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") || strings.HasPrefix(line, "[[") {
				return nil, tomlError(source, lineNumber, "invalid table header")
			}
			section = strings.TrimSpace(line[1 : len(line)-1])
			if section == "" {
				return nil, tomlError(source, lineNumber, "empty table name")
			}
			if !knownSection(section) {
				return nil, tomlError(source, lineNumber, "unknown table %q", section)
			}
			if seenTables[section] {
				return nil, tomlError(source, lineNumber, "duplicate table %q", section)
			}
			seenTables[section] = true
			continue
		}

		key, raw, ok := splitTOMLAssignment(line)
		if !ok || !validBareKey(key) {
			return nil, tomlError(source, lineNumber, "expected bare key = value")
		}
		fullKey := key
		if section != "" {
			fullKey = section + "." + key
		}
		if checkKey != nil {
			if err := checkKey(fullKey); err != nil {
				return nil, tomlError(source, lineNumber, "%v", err)
			}
		}
		if !knownKey(section, key) {
			return nil, tomlError(source, lineNumber, "unknown key %s.%s", section, key)
		}
		if _, exists := values[fullKey]; exists {
			return nil, tomlError(source, lineNumber, "duplicate key %q", fullKey)
		}
		value, err := parseTOMLValue(strings.TrimSpace(raw))
		if err != nil {
			return nil, tomlError(source, lineNumber, "%v", err)
		}
		values[fullKey] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("config: read %s: %w", source, err)
	}
	return values, nil
}

// ValidateAdminContent rejects credential-like keys and URL user info before
// admin configuration content is accepted. It is separate from Validate so
// normal configuration loading keeps its existing behavior.
func ValidateAdminContent(content []byte) error {
	values, err := parseTOMLWithKeyCheck(bytes.NewReader(content), "<admin>", func(fullKey string) error {
		if isSecretLikeConfigKey(fullKey) {
			return fmt.Errorf("secret-like key %q is not allowed", fullKey)
		}
		return nil
	})
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := validateAdminValue(key, values[key], true); err != nil {
			return err
		}
	}
	return nil
}

// RedactAdminContent masks private-key and internal filesystem paths before a
// configuration document is returned through the admin API.
func RedactAdminContent(content []byte) []byte {
	sensitive := map[string]bool{
		"tls.qaqd_key_file":             true,
		"tls.qaq_worker_key_file":       true,
		"tls.qaq_index_key_file":        true,
		"storage.path":                  true,
		"snapshot.root":                 true,
		"upload.root":                   true,
		"observability.trace_jsonl":     true,
		"policy.profile_dir":            true,
		"knowledge_profile.profile_dir": true,
	}
	lines := strings.Split(string(content), "\n")
	section := ""
	for index, line := range lines {
		trimmed := strings.TrimSpace(stripTOMLComment(line))
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			continue
		}
		key, _, ok := splitTOMLAssignment(trimmed)
		if !ok {
			continue
		}
		fullKey := key
		if section != "" {
			fullKey = section + "." + key
		}
		if !sensitive[fullKey] {
			continue
		}
		if equals := strings.IndexByte(line, '='); equals >= 0 {
			ending := ""
			if strings.HasSuffix(line, "\r") {
				ending = "\r"
			}
			lines[index] = line[:equals+1] + ` "[REDACTED]"` + ending
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

func validateAdminValue(field string, value configValue, inspectKeys bool) error {
	switch typed := value.(type) {
	case string:
		if parsed, err := url.Parse(typed); err == nil && parsed.User != nil {
			return fmt.Errorf("config: admin content: %s must not contain URL user info", field)
		}
	case []configValue:
		for _, item := range typed {
			if err := validateAdminValue(field, item, inspectKeys); err != nil {
				return err
			}
		}
	case map[string]configValue:
		inspectMapKeys := inspectKeys && !isAdminDataMapField(field)
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			childField := key
			if field != "" {
				childField = field + "." + key
			}
			if inspectMapKeys && isSecretLikeConfigKey(childField) {
				return fmt.Errorf("config: admin content: secret-like key %q is not allowed", childField)
			}
			if err := validateAdminValue(childField, typed[key], inspectMapKeys); err != nil {
				return err
			}
		}
	}
	return nil
}

func isAdminDataMapField(field string) bool {
	switch field {
	case "policy.tenant_profiles", "policy.project_profiles",
		"knowledge_profile.tenant_profiles", "knowledge_profile.project_profiles",
		"migration.tenant_modes", "migration.project_modes", "migration.scope_modes":
		return true
	default:
		return false
	}
}

func isSecretLikeConfigKey(key string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	if strings.HasPrefix(normalized, "tls.") && strings.HasSuffix(normalized, "_key_file") {
		return false
	}
	parts := strings.FieldsFunc(normalized, func(char rune) bool {
		return (char < 'a' || char > 'z') && (char < '0' || char > '9')
	})
	if len(parts) == 0 {
		return false
	}
	compact := strings.Join(parts, "")
	if strings.Contains(compact, "apikey") || strings.Contains(compact, "privatekey") || strings.Contains(compact, "secretkey") {
		return true
	}
	for _, part := range parts {
		switch part {
		case "token", "password", "passwd", "secret", "credential", "credentials":
			return true
		}
	}
	for _, suffix := range []string{"token", "password", "passwd", "secret", "credential", "credentials"} {
		if strings.HasSuffix(compact, suffix) {
			return true
		}
	}
	return parts[len(parts)-1] == "key"
}

func decodeConfig(values map[string]configValue) (*Config, error) {
	config := &Config{}
	var err error
	if config.SchemaVersion, err = requiredValue(values, "schema_version", configString); err != nil {
		return nil, err
	}
	if config.Deployment.Environment, err = requiredValue(values, "deployment.environment", configString); err != nil {
		return nil, err
	}
	if config.Auth.Mode, err = requiredValue(values, "auth.mode", configString); err != nil {
		return nil, err
	}
	if config.Auth.DevWarning, err = optionalValue(values, "auth.dev_warning", configString); err != nil {
		return nil, err
	}
	if config.Auth.WarningAcknowledged, err = optionalValue(values, "auth.warning_acknowledged", configBool); err != nil {
		return nil, err
	}
	if config.Services.Qaqd.Listen, err = requiredValue(values, "services.qaqd.listen", configString); err != nil {
		return nil, err
	}
	if config.Services.Qaqd.AdminListen, err = optionalValue(values, "services.qaqd.admin_listen", configString); err != nil {
		return nil, err
	}
	if config.Services.Qaqd.WorkerTarget, err = requiredValue(values, "services.qaqd.worker_target", configString); err != nil {
		return nil, err
	}
	if config.Services.Qaqd.IndexTarget, err = requiredValue(values, "services.qaqd.index_target", configString); err != nil {
		return nil, err
	}
	if config.Services.QaqWorker.Listen, err = requiredValue(values, "services.qaq_worker.listen", configString); err != nil {
		return nil, err
	}
	if config.Services.QaqWorker.AdminListen, err = optionalValue(values, "services.qaq_worker.admin_listen", configString); err != nil {
		return nil, err
	}
	if config.Services.QaqIndex.Listen, err = requiredValue(values, "services.qaq_index.listen", configString); err != nil {
		return nil, err
	}
	if config.Services.QaqIndex.AdminListen, err = optionalValue(values, "services.qaq_index.admin_listen", configString); err != nil {
		return nil, err
	}
	if config.TLS.CAFile, err = optionalValue(values, "tls.ca_file", configString); err != nil {
		return nil, err
	}
	if config.TLS.QaqdCertFile, err = optionalValue(values, "tls.qaqd_cert_file", configString); err != nil {
		return nil, err
	}
	if config.TLS.QaqdKeyFile, err = optionalValue(values, "tls.qaqd_key_file", configString); err != nil {
		return nil, err
	}
	if config.TLS.QaqWorkerCertFile, err = optionalValue(values, "tls.qaq_worker_cert_file", configString); err != nil {
		return nil, err
	}
	if config.TLS.QaqWorkerKeyFile, err = optionalValue(values, "tls.qaq_worker_key_file", configString); err != nil {
		return nil, err
	}
	if config.TLS.QaqIndexCertFile, err = optionalValue(values, "tls.qaq_index_cert_file", configString); err != nil {
		return nil, err
	}
	if config.TLS.QaqIndexKeyFile, err = optionalValue(values, "tls.qaq_index_key_file", configString); err != nil {
		return nil, err
	}
	if config.TLS.ServerName, err = optionalValue(values, "tls.server_name", configString); err != nil {
		return nil, err
	}
	if config.Storage.Driver, err = requiredValue(values, "storage.driver", configString); err != nil {
		return nil, err
	}
	if config.Storage.Path, err = requiredValue(values, "storage.path", configString); err != nil {
		return nil, err
	}
	if config.Storage.BusyTimeoutMS, err = requiredValue(values, "storage.busy_timeout_ms", configInt); err != nil {
		return nil, err
	}
	if config.Snapshot.Root, err = requiredValue(values, "snapshot.root", configString); err != nil {
		return nil, err
	}
	if config.Upload.Root, err = requiredValue(values, "upload.root", configString); err != nil {
		return nil, err
	}
	if config.Upload.SessionTTLSeconds, err = requiredValue(values, "upload.session_ttl_seconds", configInt); err != nil {
		return nil, err
	}
	if config.Embedding.BaseURL, err = requiredValue(values, "embedding.base_url", configString); err != nil {
		return nil, err
	}
	if config.Embedding.Model, err = requiredValue(values, "embedding.model", configString); err != nil {
		return nil, err
	}
	if config.Embedding.Dimension, err = requiredValue(values, "embedding.dimension", configInt); err != nil {
		return nil, err
	}
	if config.Embedding.TimeoutMS, err = requiredValue(values, "embedding.timeout_ms", configInt); err != nil {
		return nil, err
	}
	if config.Policy.ProfileDir, err = requiredValue(values, "policy.profile_dir", configString); err != nil {
		return nil, err
	}
	if config.Policy.DefaultProfile, err = requiredValue(values, "policy.default_profile", configString); err != nil {
		return nil, err
	}
	if config.Policy.MergeOrder, err = requiredValue(values, "policy.merge_order", configStringSlice); err != nil {
		return nil, err
	}
	if config.Policy.TenantProfiles, err = optionalValue(values, "policy.tenant_profiles", configStringMap); err != nil {
		return nil, err
	}
	if config.Policy.ProjectProfiles, err = optionalValue(values, "policy.project_profiles", configStringMap); err != nil {
		return nil, err
	}
	if config.KnowledgeProfile.ProfileDir, err = optionalValue(values, "knowledge_profile.profile_dir", configString); err != nil {
		return nil, err
	}
	if config.KnowledgeProfile.DefaultProfile, err = optionalValue(values, "knowledge_profile.default_profile", configString); err != nil {
		return nil, err
	}
	if config.KnowledgeProfile.TenantProfiles, err = optionalValue(values, "knowledge_profile.tenant_profiles", configStringMap); err != nil {
		return nil, err
	}
	if config.KnowledgeProfile.ProjectProfiles, err = optionalValue(values, "knowledge_profile.project_profiles", configStringMap); err != nil {
		return nil, err
	}
	migrationDefault, err := optionalValue(values, "migration.default_mode", configString)
	if err != nil {
		return nil, err
	}
	migrationTenants, err := optionalValue(values, "migration.tenant_modes", configStringMap)
	if err != nil {
		return nil, err
	}
	migrationProjects, err := optionalValue(values, "migration.project_modes", configStringMap)
	if err != nil {
		return nil, err
	}
	migrationScopes, err := optionalValue(values, "migration.scope_modes", configStringMap)
	if err != nil {
		return nil, err
	}
	config.Migration = migrationflag.Config{
		DefaultMode:  migrationflag.Mode(migrationDefault),
		TenantModes:  migrationModeMap(migrationTenants),
		ProjectModes: migrationModeMap(migrationProjects),
		ScopeModes:   migrationModeMap(migrationScopes),
	}
	if config.Migration.DefaultMode == "" {
		config.Migration.DefaultMode = migrationflag.ModeLegacy
	}
	if config.LegacySync.Enabled, err = requiredValue(values, "legacy_sync.enabled", configBool); err != nil {
		return nil, err
	}
	if config.LegacySync.CompatibilityReleases, err = requiredValue(values, "legacy_sync.compatibility_releases", configInt); err != nil {
		return nil, err
	}
	if config.Worker.Concurrency, err = requiredValue(values, "worker.concurrency", configInt); err != nil {
		return nil, err
	}
	if config.Worker.MaxAttempts, err = requiredValue(values, "worker.max_attempts", configInt); err != nil {
		return nil, err
	}
	if config.Worker.LeaseSeconds, err = requiredValue(values, "worker.lease_seconds", configInt); err != nil {
		return nil, err
	}
	if config.Worker.RetryBaseMS, err = requiredValue(values, "worker.retry_base_ms", configInt); err != nil {
		return nil, err
	}
	if config.Worker.RetryMaxMS, err = requiredValue(values, "worker.retry_max_ms", configInt); err != nil {
		return nil, err
	}
	if config.Index.MaxLoadConcurrency, err = requiredValue(values, "index.max_load_concurrency", configInt); err != nil {
		return nil, err
	}
	if config.Observability.OTelEndpoint, err = optionalValue(values, "observability.otel_endpoint", configString); err != nil {
		return nil, err
	}
	if config.Observability.OTelTimeoutMS, err = optionalValue(values, "observability.otel_timeout_ms", configInt); err != nil {
		return nil, err
	}
	if config.Observability.TraceJSONL, err = requiredValue(values, "observability.trace_jsonl", configString); err != nil {
		return nil, err
	}
	if config.Observability.PprofEnabled, err = optionalValue(values, "observability.pprof_enabled", configBool); err != nil {
		return nil, err
	}
	return config, nil
}

func requiredValue[T any](values map[string]configValue, key string, convert func(configValue) (T, error)) (T, error) {
	var zero T
	raw, exists := values[key]
	if !exists {
		return zero, fmt.Errorf("%s is required", key)
	}
	value, err := convert(raw)
	if err != nil {
		return zero, fmt.Errorf("%s: %w", key, err)
	}
	return value, nil
}

func optionalValue[T any](values map[string]configValue, key string, convert func(configValue) (T, error)) (T, error) {
	var zero T
	raw, exists := values[key]
	if !exists {
		return zero, nil
	}
	value, err := convert(raw)
	if err != nil {
		return zero, fmt.Errorf("%s: %w", key, err)
	}
	return value, nil
}

func configString(value configValue) (string, error) {
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("must be a string")
	}
	return text, nil
}

func configBool(value configValue) (bool, error) {
	boolean, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("must be a boolean")
	}
	return boolean, nil
}

func configInt(value configValue) (int, error) {
	number, ok := value.(int64)
	if !ok || int64(int(number)) != number {
		return 0, fmt.Errorf("must be an integer")
	}
	return int(number), nil
}

func configStringSlice(value configValue) ([]string, error) {
	items, ok := value.([]configValue)
	if !ok {
		return nil, fmt.Errorf("must be an array of strings")
	}
	result := make([]string, len(items))
	for index, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("must be an array of strings")
		}
		result[index] = text
	}
	return result, nil
}

func configStringMap(value configValue) (map[string]string, error) {
	items, ok := value.(map[string]configValue)
	if !ok {
		return nil, fmt.Errorf("must be an inline table of strings")
	}
	result := make(map[string]string, len(items))
	for key, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("must be an inline table of strings")
		}
		result[key] = text
	}
	return result, nil
}

func migrationModeMap(values map[string]string) map[string]migrationflag.Mode {
	if len(values) == 0 {
		return nil
	}
	result := make(map[string]migrationflag.Mode, len(values))
	for key, value := range values {
		result[key] = migrationflag.Mode(value)
	}
	return result
}

func knownSection(section string) bool {
	switch section {
	case "", "deployment", "auth", "services.qaqd", "services.qaq_worker", "services.qaq_index",
		"tls", "storage", "snapshot", "upload", "embedding", "policy", "knowledge_profile", "migration", "legacy_sync", "worker", "index", "observability":
		return true
	default:
		return false
	}
}

func knownKey(section, key string) bool {
	allowed := map[string]string{
		"":                    "schema_version",
		"deployment":          "environment",
		"auth":                "mode dev_warning warning_acknowledged",
		"services.qaqd":       "listen admin_listen worker_target index_target",
		"services.qaq_worker": "listen admin_listen",
		"services.qaq_index":  "listen admin_listen",
		"tls":                 "ca_file qaqd_cert_file qaqd_key_file qaq_worker_cert_file qaq_worker_key_file qaq_index_cert_file qaq_index_key_file server_name",
		"storage":             "driver path busy_timeout_ms",
		"snapshot":            "root",
		"upload":              "root session_ttl_seconds",
		"embedding":           "base_url model dimension timeout_ms",
		"policy":              "profile_dir default_profile merge_order tenant_profiles project_profiles",
		"knowledge_profile":   "profile_dir default_profile tenant_profiles project_profiles",
		"migration":           "default_mode tenant_modes project_modes scope_modes",
		"legacy_sync":         "enabled compatibility_releases",
		"worker":              "concurrency max_attempts lease_seconds retry_base_ms retry_max_ms",
		"index":               "max_load_concurrency",
		"observability":       "otel_endpoint otel_timeout_ms trace_jsonl pprof_enabled",
	}
	for _, candidate := range strings.Fields(allowed[section]) {
		if candidate == key {
			return true
		}
	}
	return false
}

func validBareKey(key string) bool {
	if key == "" {
		return false
	}
	for _, char := range key {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || char == '_' || char == '-' {
			continue
		}
		return false
	}
	return true
}

func parseTOMLValue(raw string) (configValue, error) {
	if raw == "" {
		return nil, fmt.Errorf("missing value")
	}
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
	if strings.HasPrefix(raw, "[") {
		if !strings.HasSuffix(raw, "]") {
			return nil, fmt.Errorf("unterminated array")
		}
		body := strings.TrimSpace(raw[1 : len(raw)-1])
		if body == "" {
			return []configValue{}, nil
		}
		parts, err := splitTOMLParts(body)
		if err != nil {
			return nil, err
		}
		items := make([]configValue, 0, len(parts))
		for _, part := range parts {
			item, err := parseTOMLValue(strings.TrimSpace(part))
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return items, nil
	}
	if strings.HasPrefix(raw, "{") {
		if !strings.HasSuffix(raw, "}") {
			return nil, fmt.Errorf("unterminated inline table")
		}
		body := strings.TrimSpace(raw[1 : len(raw)-1])
		table := make(map[string]configValue)
		if body == "" {
			return table, nil
		}
		parts, err := splitTOMLParts(body)
		if err != nil {
			return nil, err
		}
		for _, part := range parts {
			key, rawValue, ok := splitTOMLAssignment(strings.TrimSpace(part))
			if !ok {
				return nil, fmt.Errorf("invalid inline table entry")
			}
			key, err = parseTOMLKey(strings.TrimSpace(key))
			if err != nil {
				return nil, err
			}
			if _, exists := table[key]; exists {
				return nil, fmt.Errorf("duplicate inline table key %q", key)
			}
			value, err := parseTOMLValue(strings.TrimSpace(rawValue))
			if err != nil {
				return nil, err
			}
			table[key] = value
		}
		return table, nil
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

func parseTOMLKey(raw string) (string, error) {
	if strings.HasPrefix(raw, "\"") {
		value, err := strconv.Unquote(raw)
		if err != nil {
			return "", fmt.Errorf("invalid quoted key: %w", err)
		}
		return value, nil
	}
	if strings.HasPrefix(raw, "'") {
		if len(raw) < 2 || !strings.HasSuffix(raw, "'") {
			return "", fmt.Errorf("invalid literal key")
		}
		return raw[1 : len(raw)-1], nil
	}
	if !validBareKey(raw) {
		return "", fmt.Errorf("invalid inline table key %q", raw)
	}
	return raw, nil
}

func splitTOMLAssignment(line string) (string, string, bool) {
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

func splitTOMLParts(value string) ([]string, error) {
	var parts []string
	start := 0
	depth := 0
	quoted := false
	escaped := false
	for index, char := range value {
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
		if quoted {
			continue
		}
		switch char {
		case '[', '{':
			depth++
		case ']', '}':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("unbalanced value")
			}
		case ',':
			if depth == 0 {
				part := strings.TrimSpace(value[start:index])
				if part == "" {
					return nil, fmt.Errorf("empty array or inline table entry")
				}
				parts = append(parts, part)
				start = index + 1
			}
		}
	}
	if quoted || depth != 0 {
		return nil, fmt.Errorf("unterminated value")
	}
	if tail := strings.TrimSpace(value[start:]); tail != "" {
		parts = append(parts, tail)
	}
	return parts, nil
}

func stripTOMLComment(line string) string {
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

func tomlError(path string, line int, format string, args ...any) error {
	return fmt.Errorf("config: %s:%d: %s", path, line, fmt.Sprintf(format, args...))
}
