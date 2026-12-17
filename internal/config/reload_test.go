package config

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func exampleConfigContent(t *testing.T) []byte {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("..", "..", "deploy", "config.example.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func validatedReloadConfig(t *testing.T) *Config {
	t.Helper()
	config := validConfig()
	config.Auth.Mode = "mtls"
	enableMTLS(config)
	if err := Validate(config); err != nil {
		t.Fatal(err)
	}
	return config
}

func TestParseLoadParityAndLineNumbers(t *testing.T) {
	content := exampleConfigContent(t)
	path := filepath.Join("..", "..", "deploy", "config.example.toml")
	parsed, err := Parse(content)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parsed, loaded) {
		t.Fatalf("Parse and Load differ:\nparsed=%+v\nloaded=%+v", parsed, loaded)
	}

	_, err = Parse([]byte("schema_version = \"1\"\n[deployment\nenvironment = \"dev\"\n"))
	if err == nil || !strings.Contains(err.Error(), ":2:") {
		t.Fatalf("Parse line-number error = %v", err)
	}
}

func TestHashStableAcrossFormattingAndMapOrder(t *testing.T) {
	content := exampleConfigContent(t)
	base := string(content)
	formatted := "# formatting-only variant\n\n" + strings.Replace(base, "[deployment]\n", "[deployment] # same section\n", 1) + "\n# trailing comment\n"
	baseConfig, err := Parse([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	formattedConfig, err := Parse([]byte(formatted))
	if err != nil {
		t.Fatal(err)
	}
	baseHash, err := Hash(baseConfig)
	if err != nil {
		t.Fatal(err)
	}
	formattedHash, err := Hash(formattedConfig)
	if err != nil {
		t.Fatal(err)
	}
	if baseHash != formattedHash {
		t.Fatalf("formatting changed hash: %s != %s", baseHash, formattedHash)
	}
	decoded, err := hex.DecodeString(baseHash)
	if err != nil || len(decoded) != 32 || strings.ToLower(baseHash) != baseHash {
		t.Fatalf("Hash() = %q, want lowercase SHA-256 hex", baseHash)
	}

	left := strings.Replace(base, `tenant_profiles = { internal = "internal" }`, `tenant_profiles = { beta = "beta", alpha = "alpha" }`, 1)
	right := strings.Replace(base, `tenant_profiles = { internal = "internal" }`, `tenant_profiles = { alpha = "alpha", beta = "beta" }`, 1)
	leftConfig, err := Parse([]byte(left))
	if err != nil {
		t.Fatal(err)
	}
	rightConfig, err := Parse([]byte(right))
	if err != nil {
		t.Fatal(err)
	}
	leftHash, err := Hash(leftConfig)
	if err != nil {
		t.Fatal(err)
	}
	rightHash, err := Hash(rightConfig)
	if err != nil {
		t.Fatal(err)
	}
	if leftHash != rightHash {
		t.Fatalf("map order changed hash: %s != %s", leftHash, rightHash)
	}

	changed := strings.Replace(base, "concurrency = 4", "concurrency = 8", 1)
	if changed == base {
		t.Fatal("test fixture did not change worker concurrency")
	}
	changedConfig, err := Parse([]byte(changed))
	if err != nil {
		t.Fatal(err)
	}
	changedHash, err := Hash(changedConfig)
	if err != nil {
		t.Fatal(err)
	}
	if changedHash == baseHash {
		t.Fatalf("value change did not change hash: %s", changedHash)
	}
	if _, err := Hash(nil); err == nil {
		t.Fatal("Hash(nil) was accepted")
	}
}

func TestParseExpandsDefaults(t *testing.T) {
	text := string(exampleConfigContent(t))
	start := strings.Index(text, "[knowledge_profile]")
	if start < 0 {
		t.Fatal("example config is missing knowledge_profile section")
	}
	end := strings.Index(text[start:], "[migration]")
	if end < 0 {
		t.Fatal("example config is missing migration section")
	}
	text = text[:start] + text[start+end:]
	text = strings.Replace(text, "otel_timeout_ms = 10000\n", "", 1)
	text = strings.Replace(text, "default_mode = \"legacy\"\n", "", 1)

	config, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if config.KnowledgeProfile.ProfileDir != DefaultKnowledgeProfileDir || config.KnowledgeProfile.DefaultProfile != DefaultKnowledgeProfile {
		t.Fatalf("knowledge profile defaults = %+v", config.KnowledgeProfile)
	}
	if config.Observability.OTelTimeoutMS != DefaultOTelTimeoutMS {
		t.Fatalf("otel_timeout_ms = %d, want %d", config.Observability.OTelTimeoutMS, DefaultOTelTimeoutMS)
	}
	if config.Migration.DefaultMode != "legacy" {
		t.Fatalf("migration.default_mode = %q, want legacy", config.Migration.DefaultMode)
	}
}

func TestValidateReloadAllowsHotUpdatesWithoutMutation(t *testing.T) {
	active := validatedReloadConfig(t)
	candidate := cloneConfig(active)
	candidate.Policy.DefaultProfile = "alternate"
	candidate.KnowledgeProfile.TenantProfiles = map[string]string{"tenant": "tenant-profile"}
	candidate.Migration.DefaultMode = "dual"
	if err := Validate(candidate); err != nil {
		t.Fatal(err)
	}
	activeHash, err := Hash(active)
	if err != nil {
		t.Fatal(err)
	}
	candidateHash, err := Hash(candidate)
	if err != nil {
		t.Fatal(err)
	}

	if errors := ValidateReload(active, candidate); len(errors) != 0 {
		t.Fatalf("hot updates rejected: %+v", errors)
	}
	afterActiveHash, err := Hash(active)
	if err != nil {
		t.Fatal(err)
	}
	afterCandidateHash, err := Hash(candidate)
	if err != nil {
		t.Fatal(err)
	}
	if activeHash != afterActiveHash || candidateHash != afterCandidateHash {
		t.Fatal("ValidateReload mutated its inputs")
	}
}

func TestValidateReloadRejectsImmutableFields(t *testing.T) {
	active := validatedReloadConfig(t)
	tests := []struct {
		name   string
		field  string
		mutate func(*Config)
	}{
		{name: "deployment", field: "deployment", mutate: func(config *Config) { config.Deployment.Environment = "staging" }},
		{name: "auth", field: "auth", mutate: func(config *Config) { config.Auth.Mode = "local_cert" }},
		{name: "services", field: "services", mutate: func(config *Config) { config.Services.Qaqd.Listen = "127.0.0.1:28080" }},
		{name: "tls", field: "tls", mutate: func(config *Config) { config.TLS.CAFile = "other-ca.pem" }},
		{name: "storage", field: "storage", mutate: func(config *Config) { config.Storage.Path = "./var/other.db" }},
		{name: "snapshot", field: "snapshot", mutate: func(config *Config) { config.Snapshot.Root = "./var/other-snapshots" }},
		{name: "upload", field: "upload", mutate: func(config *Config) { config.Upload.Root = "./var/other-uploads" }},
		{name: "embedding", field: "embedding", mutate: func(config *Config) { config.Embedding.Model = "other-model" }},
		{name: "legacy sync", field: "legacy_sync", mutate: func(config *Config) { config.LegacySync.Enabled = false }},
		{name: "worker", field: "worker", mutate: func(config *Config) { config.Worker.Concurrency = 8 }},
		{name: "index", field: "index", mutate: func(config *Config) { config.Index.MaxLoadConcurrency = 2 }},
		{name: "observability", field: "observability", mutate: func(config *Config) { config.Observability.TraceJSONL = "./var/other-traces.jsonl" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := cloneConfig(active)
			test.mutate(candidate)
			if err := Validate(candidate); err != nil {
				t.Fatalf("mutated candidate is invalid: %v", err)
			}
			errors := ValidateReload(active, candidate)
			if len(errors) != 1 {
				t.Fatalf("ValidateReload() = %+v, want one field error", errors)
			}
			if errors[0].Field != test.field || errors[0].Code != "immutable_field" {
				t.Fatalf("field error = %+v, want %s immutable_field", errors[0], test.field)
			}
		})
	}
}

func TestValidateReloadRejectsNilAndUnvalidatedConfigs(t *testing.T) {
	validated := validatedReloadConfig(t)
	unvalidated := validConfig()
	tests := []struct {
		name      string
		active    *Config
		candidate *Config
	}{
		{name: "nil active", active: nil, candidate: validated},
		{name: "nil candidate", active: validated, candidate: nil},
		{name: "both nil", active: nil, candidate: nil},
		{name: "unvalidated active", active: unvalidated, candidate: validated},
		{name: "unvalidated candidate", active: validated, candidate: unvalidated},
		{name: "invalid candidate", active: validated, candidate: &Config{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			errors := ValidateReload(test.active, test.candidate)
			if len(errors) == 0 {
				t.Fatal("invalid reload input was accepted")
			}
			if errors[0].Field != "$" || errors[0].Code == "immutable_field" {
				t.Fatalf("field error = %+v, want config-level validation error", errors[0])
			}
		})
	}
	if unvalidated.Observability.OTelTimeoutMS != 0 || unvalidated.KnowledgeProfile.ProfileDir != "" || unvalidated.Migration.DefaultMode != "" {
		t.Fatal("ValidateReload expanded defaults in an unvalidated input")
	}
}

func TestWriteFileAtomicPreservesContentAndMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := WriteFileAtomic(path, []byte("first")); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "first" {
		t.Fatalf("content = %q, want first", content)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("new file mode = %o, want 600", info.Mode().Perm())
		}
	}

	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("second")); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("file mode changed from %o to %o", before.Mode().Perm(), after.Mode().Perm())
	}
	content, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "second" {
		t.Fatalf("content = %q, want second", content)
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".qaq-config-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("temporary files were not cleaned up: %v", matches)
	}
}

func TestWriteFileAtomicCleansTempFileOnRenameFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(target, []byte("content")); err == nil {
		t.Fatal("replacing a directory was accepted")
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".qaq-config-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("temporary files were not cleaned up: %v", matches)
	}
}

func TestValidateAdminContentRejectsSecretsAndURLUserInfo(t *testing.T) {
	content := exampleConfigContent(t)
	if err := ValidateAdminContent(content); err != nil {
		t.Fatalf("valid config with TLS key file paths rejected: %v", err)
	}

	userInfo := strings.Replace(string(content), "http://127.0.0.1:11434/v1", "http://user:password@127.0.0.1:11434/v1", 1)
	if err := ValidateAdminContent([]byte(userInfo)); err == nil || !strings.Contains(err.Error(), "user info") {
		t.Fatalf("URL user info error = %v", err)
	}

	for _, secretContent := range []string{
		"api_key = \"secret\"\n",
		"api_key_file = \"/path/to/key\"\n",
		"[auth]\nadmin_token = \"secret\"\n",
		"[auth]\ntoken_value = \"secret\"\n",
		"[tls]\nprivate_key = \"secret\"\n",
	} {
		if err := ValidateAdminContent([]byte(secretContent)); err == nil || !strings.Contains(err.Error(), "secret-like key") {
			t.Fatalf("secret content %q error = %v", secretContent, err)
		}
	}

	dataMapKey := strings.Replace(string(content), `tenant_profiles = { internal = "internal" }`, `tenant_profiles = { token = "profile" }`, 1)
	if err := ValidateAdminContent([]byte(dataMapKey)); err != nil {
		t.Fatalf("tenant map key was treated as a secret field: %v", err)
	}
}

func TestRedactAdminContentMasksPrivatePaths(t *testing.T) {
	content := exampleConfigContent(t)
	redacted := string(RedactAdminContent(content))
	for _, secret := range []string{"./deploy/certs/qaqd.key", "./var/qaq.db", "./var/snapshots", "./var/uploads", "./var/traces.jsonl"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("redacted config still contains %q: %s", secret, redacted)
		}
	}
	if !strings.Contains(redacted, "[REDACTED]") || !strings.Contains(redacted, "./deploy/certs/ca.pem") {
		t.Fatalf("unexpected redacted config: %s", redacted)
	}
	crlf := bytes.ReplaceAll(content, []byte("\n"), []byte("\r\n"))
	redactedCRLF := RedactAdminContent(crlf)
	if bytes.Count(redactedCRLF, []byte("\r\n")) != bytes.Count(crlf, []byte("\r\n")) {
		t.Fatal("redaction changed CRLF line endings")
	}
}
