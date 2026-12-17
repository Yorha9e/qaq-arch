// Package config loads and validates qaq deployment configuration.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/migrationflag"
)

// Config is the root deployment configuration.
type Config struct {
	SchemaVersion    string
	Deployment       DeploymentConfig
	Auth             AuthConfig
	Services         ServicesConfig
	TLS              TLSConfig
	Storage          StorageConfig
	Snapshot         SnapshotConfig
	Upload           UploadConfig
	Embedding        EmbeddingConfig
	Policy           PolicyConfig
	KnowledgeProfile KnowledgeProfileConfig
	Migration        migrationflag.Config
	LegacySync       LegacySyncConfig
	Worker           WorkerConfig
	Index            IndexConfig
	Observability    ObservabilityConfig
}

// DeploymentConfig selects the deployment environment.
type DeploymentConfig struct {
	Environment string
}

// AuthConfig selects the service authentication mode.
type AuthConfig struct {
	Mode                string
	DevWarning          string
	WarningAcknowledged bool
}

// ServicesConfig contains the three process endpoints.
type ServicesConfig struct {
	Qaqd      ServiceConfig
	QaqWorker ServiceConfig
	QaqIndex  ServiceConfig
}

// ServiceConfig contains a listen address and optional outbound targets.
type ServiceConfig struct {
	Listen       string
	AdminListen  string
	WorkerTarget string
	IndexTarget  string
}

// AdminListenAddress returns the configured admin listener or derives one by
// adding 1000 to the service listen port.
func (c ServiceConfig) AdminListenAddress() (string, error) {
	if c.AdminListen != "" {
		if err := validateListen("admin_listen", c.AdminListen); err != nil {
			return "", err
		}
		return c.AdminListen, nil
	}
	if err := validateListen("listen", c.Listen); err != nil {
		return "", err
	}
	host, portText, _ := net.SplitHostPort(c.Listen)
	port, _ := strconv.Atoi(portText)
	if port > 65535-1000 {
		return "", fmt.Errorf("admin_listen: derived port %d exceeds 65535", port+1000)
	}
	address := net.JoinHostPort(host, strconv.Itoa(port+1000))
	if err := validateListen("admin_listen", address); err != nil {
		return "", err
	}
	return address, nil
}

// TLSConfig contains certificate paths. Private keys must never be committed.
type TLSConfig struct {
	CAFile            string
	QaqdCertFile      string
	QaqdKeyFile       string
	QaqWorkerCertFile string
	QaqWorkerKeyFile  string
	QaqIndexCertFile  string
	QaqIndexKeyFile   string
	ServerName        string
}

// StorageConfig configures the SQLite fact store.
type StorageConfig struct {
	Driver        string
	Path          string
	BusyTimeoutMS int
}

// SnapshotConfig configures immutable snapshot artifacts.
type SnapshotConfig struct {
	Root string
}

// UploadConfig configures worker-owned upload artifacts and session expiry.
type UploadConfig struct {
	Root              string
	SessionTTLSeconds int
}

// EmbeddingConfig configures the approved embedding endpoint.
type EmbeddingConfig struct {
	BaseURL   string
	Model     string
	Dimension int
	TimeoutMS int
}

// PolicyConfig configures profile discovery and overlays.
type PolicyConfig struct {
	ProfileDir      string
	DefaultProfile  string
	MergeOrder      []string
	TenantProfiles  map[string]string
	ProjectProfiles map[string]string
}

const (
	// DefaultKnowledgeProfileDir is the default knowledge-profile directory.
	DefaultKnowledgeProfileDir = "./deploy/knowledge-profiles"
	// DefaultKnowledgeProfile is the backward-compatible engineering profile.
	DefaultKnowledgeProfile = "engineering_v1"
	// DefaultOTelTimeoutMS is the default OTLP export timeout.
	DefaultOTelTimeoutMS = 10000
)

// KnowledgeProfileConfig configures knowledge-profile discovery and overlays.
// The entire section is optional for backward compatibility.
type KnowledgeProfileConfig struct {
	ProfileDir      string
	DefaultProfile  string
	TenantProfiles  map[string]string
	ProjectProfiles map[string]string
}

// LegacySyncConfig controls the one-release compatibility adapter.
type LegacySyncConfig struct {
	Enabled               bool
	CompatibilityReleases int
}

// WorkerConfig configures worker concurrency and retry leases.
type WorkerConfig struct {
	Concurrency  int
	MaxAttempts  int
	LeaseSeconds int
	RetryBaseMS  int
	RetryMaxMS   int
}

// IndexConfig configures snapshot loading.
type IndexConfig struct {
	MaxLoadConcurrency int
}

// ObservabilityConfig configures OTel, pprof, and JSONL tracing.
type ObservabilityConfig struct {
	OTelEndpoint  string
	OTelTimeoutMS int
	TraceJSONL    string
	PprofEnabled  bool
}

// Load reads and validates a TOML configuration file.
func Load(path string) (*Config, error) {
	values, err := parseTOML(path)
	if err != nil {
		return nil, err
	}
	return decodeAndValidate(path, values)
}

// Parse reads and validates an in-memory TOML configuration.
func Parse(content []byte) (*Config, error) {
	const source = "<memory>"
	values, err := parseTOMLReader(bytes.NewReader(content), source)
	if err != nil {
		return nil, err
	}
	return decodeAndValidate(source, values)
}

func decodeAndValidate(source string, values map[string]configValue) (*Config, error) {
	config, err := decodeConfig(values)
	if err != nil {
		return nil, fmt.Errorf("config: %s: %w", source, err)
	}
	if err := Validate(config); err != nil {
		return nil, fmt.Errorf("config: %s: %w", source, err)
	}
	return config, nil
}

// FieldError describes a configuration reload validation failure.
type FieldError struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error implements error.
func (e FieldError) Error() string {
	if e.Field == "" || e.Field == "$" {
		return fmt.Sprintf("config: %s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("config: %s: %s: %s", e.Field, e.Code, e.Message)
}

var reloadableConfigFields = map[string]bool{
	"Policy":           true,
	"KnowledgeProfile": true,
	"Migration":        true,
}

var configFieldNames = map[string]string{
	"SchemaVersion": "schema_version",
	"Deployment":    "deployment",
	"Auth":          "auth",
	"Services":      "services",
	"TLS":           "tls",
	"Storage":       "storage",
	"Snapshot":      "snapshot",
	"Upload":        "upload",
	"Embedding":     "embedding",
	"LegacySync":    "legacy_sync",
	"Worker":        "worker",
	"Index":         "index",
	"Observability": "observability",
}

// ValidateReload checks that candidate only changes hot-reloadable sections.
// Both inputs must already have passed Validate so defaults are expanded.
func ValidateReload(active, candidate *Config) []FieldError {
	if active == nil || candidate == nil {
		return []FieldError{{
			Field:   "$",
			Code:    "nil_config",
			Message: "active and candidate configurations must be non-nil",
		}}
	}

	activeCopy, err := validatedReloadCopy("active", active)
	if err != nil {
		return []FieldError{{Field: "$", Code: "not_validated", Message: err.Error()}}
	}
	candidateCopy, err := validatedReloadCopy("candidate", candidate)
	if err != nil {
		return []FieldError{{Field: "$", Code: "not_validated", Message: err.Error()}}
	}

	zeroReloadableSections(activeCopy)
	zeroReloadableSections(candidateCopy)
	activeValue := reflect.ValueOf(activeCopy).Elem()
	candidateValue := reflect.ValueOf(candidateCopy).Elem()
	configType := activeValue.Type()
	var fieldErrors []FieldError
	for index := 0; index < configType.NumField(); index++ {
		field := configType.Field(index)
		if reloadableConfigFields[field.Name] {
			continue
		}
		if reflect.DeepEqual(activeValue.Field(index).Interface(), candidateValue.Field(index).Interface()) {
			continue
		}
		name := configFieldNames[field.Name]
		if name == "" {
			name = field.Name
		}
		fieldErrors = append(fieldErrors, FieldError{
			Field:   name,
			Code:    "immutable_field",
			Message: fmt.Sprintf("%s cannot be changed by reload", name),
		})
	}
	return fieldErrors
}

func validatedReloadCopy(label string, config *Config) (*Config, error) {
	cloned := cloneConfig(config)
	if err := Validate(cloned); err != nil {
		return nil, fmt.Errorf("%s configuration is invalid: %w", label, err)
	}
	if !reflect.DeepEqual(cloned, config) {
		return nil, fmt.Errorf("%s configuration has not been validated; defaults are not expanded", label)
	}
	return cloned, nil
}

func zeroReloadableSections(config *Config) {
	config.Policy = PolicyConfig{}
	config.KnowledgeProfile = KnowledgeProfileConfig{}
	config.Migration = migrationflag.Config{}
}

func cloneConfig(config *Config) *Config {
	if config == nil {
		return nil
	}
	cloned := *config
	cloned.Policy.MergeOrder = slices.Clone(config.Policy.MergeOrder)
	cloned.Policy.TenantProfiles = maps.Clone(config.Policy.TenantProfiles)
	cloned.Policy.ProjectProfiles = maps.Clone(config.Policy.ProjectProfiles)
	cloned.KnowledgeProfile.TenantProfiles = maps.Clone(config.KnowledgeProfile.TenantProfiles)
	cloned.KnowledgeProfile.ProjectProfiles = maps.Clone(config.KnowledgeProfile.ProjectProfiles)
	cloned.Migration.TenantModes = maps.Clone(config.Migration.TenantModes)
	cloned.Migration.ProjectModes = maps.Clone(config.Migration.ProjectModes)
	cloned.Migration.ScopeModes = maps.Clone(config.Migration.ScopeModes)
	return &cloned
}

// Hash returns the lowercase SHA-256 of the validated configuration's JSON.
// encoding/json sorts string map keys, so equivalent maps hash identically.
func Hash(config *Config) (string, error) {
	if config == nil {
		return "", fmt.Errorf("config: cannot hash a nil configuration")
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		return "", fmt.Errorf("config: canonical JSON: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// WriteFileAtomic replaces path with content using a same-directory temp file.
func WriteFileAtomic(path string, content []byte) error {
	dir := filepath.Dir(path)
	mode := os.FileMode(0o600)
	info, err := os.Stat(path)
	if err == nil {
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("config: stat %s: %w", path, err)
	}

	file, err := os.CreateTemp(dir, ".qaq-config-*")
	if err != nil {
		return fmt.Errorf("config: create temporary file for %s: %w", path, err)
	}
	tempPath := file.Name()
	defer func() { _ = os.Remove(tempPath) }()

	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		return fmt.Errorf("config: write temporary file for %s: %w", path, err)
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return fmt.Errorf("config: chmod temporary file for %s: %w", path, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("config: sync temporary file for %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("config: close temporary file for %s: %w", path, err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("config: replace %s: %w", path, err)
	}

	if runtime.GOOS != "windows" {
		if directory, err := os.Open(dir); err == nil {
			_ = directory.Sync()
			_ = directory.Close()
		}
	}
	return nil
}

// Validate fails closed on unsupported or unsafe deployment settings.
func Validate(config *Config) error {
	if config == nil {
		return fmt.Errorf("configuration is nil")
	}
	if config.SchemaVersion != "1" {
		return fmt.Errorf("unsupported schema_version %q", config.SchemaVersion)
	}

	environment := config.Deployment.Environment
	switch environment {
	case "dev", "staging", "production":
	default:
		return fmt.Errorf("deployment.environment must be dev, staging, or production")
	}
	switch config.Auth.Mode {
	case "insecure_dev", "local_cert", "mtls":
	default:
		return fmt.Errorf("auth.mode must be insecure_dev, local_cert, or mtls")
	}
	if (environment == "staging" || environment == "production") && config.Auth.Mode != "mtls" {
		return fmt.Errorf("staging and production require auth.mode = mtls")
	}
	if config.Auth.Mode == "insecure_dev" && environment != "dev" {
		return fmt.Errorf("insecure_dev is only allowed in dev")
	}
	if config.Auth.Mode == "insecure_dev" && !config.Auth.WarningAcknowledged {
		return fmt.Errorf("insecure_dev requires auth.warning_acknowledged = true")
	}

	if config.Auth.Mode == "local_cert" || config.Auth.Mode == "mtls" {
		if err := validateTLS(config.TLS); err != nil {
			return err
		}
	}

	if err := validateListen("services.qaqd.listen", config.Services.Qaqd.Listen); err != nil {
		return err
	}
	if err := validateListen("services.qaq_worker.listen", config.Services.QaqWorker.Listen); err != nil {
		return err
	}
	if err := validateListen("services.qaq_index.listen", config.Services.QaqIndex.Listen); err != nil {
		return err
	}
	qaqdAdminListen, err := config.Services.Qaqd.AdminListenAddress()
	if err != nil {
		return fmt.Errorf("services.qaqd.admin_listen: %w", err)
	}
	qaqWorkerAdminListen, err := config.Services.QaqWorker.AdminListenAddress()
	if err != nil {
		return fmt.Errorf("services.qaq_worker.admin_listen: %w", err)
	}
	qaqIndexAdminListen, err := config.Services.QaqIndex.AdminListenAddress()
	if err != nil {
		return fmt.Errorf("services.qaq_index.admin_listen: %w", err)
	}
	adminListeners := []struct {
		field string
		value string
	}{
		{"services.qaqd.admin_listen", qaqdAdminListen},
		{"services.qaq_worker.admin_listen", qaqWorkerAdminListen},
		{"services.qaq_index.admin_listen", qaqIndexAdminListen},
	}
	if config.Observability.PprofEnabled {
		for _, endpoint := range adminListeners {
			if !isLoopbackEndpoint(endpoint.value) {
				return fmt.Errorf("observability.pprof_enabled requires %s to use a loopback address", endpoint.field)
			}
		}
	}
	if err := validateTarget("services.qaqd.worker_target", config.Services.Qaqd.WorkerTarget); err != nil {
		return err
	}
	if err := validateTarget("services.qaqd.index_target", config.Services.Qaqd.IndexTarget); err != nil {
		return err
	}
	if err := validateHTTPURL("embedding.base_url", config.Embedding.BaseURL, false); err != nil {
		return err
	}
	if config.Embedding.Model == "" {
		return fmt.Errorf("embedding.model is required")
	}
	if config.Embedding.Dimension <= 0 {
		return fmt.Errorf("embedding.dimension must be positive")
	}
	if config.Embedding.TimeoutMS <= 0 {
		return fmt.Errorf("embedding.timeout_ms must be positive")
	}
	if err := validateHTTPURL("observability.otel_endpoint", config.Observability.OTelEndpoint, true); err != nil {
		return err
	}
	if config.Observability.OTelTimeoutMS == 0 {
		config.Observability.OTelTimeoutMS = DefaultOTelTimeoutMS
	}
	if config.Observability.OTelTimeoutMS < 0 {
		return fmt.Errorf("observability.otel_timeout_ms must be non-negative")
	}
	if strings.TrimSpace(config.Observability.TraceJSONL) == "" {
		return fmt.Errorf("observability.trace_jsonl is required")
	}

	if config.Auth.Mode == "insecure_dev" {
		endpoints := []struct {
			field string
			value string
		}{
			{"services.qaqd.listen", config.Services.Qaqd.Listen},
			{"services.qaq_worker.listen", config.Services.QaqWorker.Listen},
			{"services.qaq_index.listen", config.Services.QaqIndex.Listen},
			{"services.qaqd.worker_target", config.Services.Qaqd.WorkerTarget},
			{"services.qaqd.index_target", config.Services.Qaqd.IndexTarget},
		}
		endpoints = append(endpoints, adminListeners...)
		for _, endpoint := range endpoints {
			if !isLoopbackEndpoint(endpoint.value) {
				return fmt.Errorf("insecure_dev requires %s to use a loopback address", endpoint.field)
			}
		}
		embeddingURL, _ := url.Parse(config.Embedding.BaseURL)
		if !isLoopbackHost(embeddingURL.Hostname()) {
			return fmt.Errorf("insecure_dev requires embedding.base_url to use a loopback address")
		}
		if config.Observability.OTelEndpoint != "" {
			otelURL, _ := url.Parse(config.Observability.OTelEndpoint)
			if !isLoopbackHost(otelURL.Hostname()) {
				return fmt.Errorf("insecure_dev requires observability.otel_endpoint to use a loopback address")
			}
		}
	}
	for _, endpoint := range adminListeners {
		if !isLoopbackEndpoint(endpoint.value) {
			return fmt.Errorf("%s must use a loopback address in M4-1", endpoint.field)
		}
	}

	if config.Storage.Driver != "sqlite" {
		return fmt.Errorf("storage.driver must be sqlite")
	}
	if strings.TrimSpace(config.Storage.Path) == "" {
		return fmt.Errorf("storage.path is required")
	}
	if config.Storage.BusyTimeoutMS <= 0 {
		return fmt.Errorf("storage.busy_timeout_ms must be positive")
	}
	if strings.TrimSpace(config.Snapshot.Root) == "" {
		return fmt.Errorf("snapshot.root is required")
	}
	if strings.TrimSpace(config.Upload.Root) == "" {
		return fmt.Errorf("upload.root is required")
	}
	if config.Upload.SessionTTLSeconds <= 0 {
		return fmt.Errorf("upload.session_ttl_seconds must be positive")
	}
	if strings.TrimSpace(config.Policy.ProfileDir) == "" {
		return fmt.Errorf("policy.profile_dir is required")
	}
	if strings.TrimSpace(config.Policy.DefaultProfile) == "" {
		return fmt.Errorf("policy.default_profile is required")
	}
	if !equalStrings(config.Policy.MergeOrder, []string{"default", "tenant", "project"}) {
		return fmt.Errorf("policy.merge_order must be [default, tenant, project]")
	}
	for tenantID, profile := range config.Policy.TenantProfiles {
		if tenantID == "" || strings.TrimSpace(profile) == "" {
			return fmt.Errorf("policy.tenant_profiles contains an empty key or value")
		}
	}
	for projectKey, profile := range config.Policy.ProjectProfiles {
		if projectKey == "" || strings.TrimSpace(profile) == "" {
			return fmt.Errorf("policy.project_profiles contains an empty key or value")
		}
	}
	if err := validateKnowledgeProfile(&config.KnowledgeProfile); err != nil {
		return err
	}
	if err := config.Migration.Validate(); err != nil {
		return err
	}
	if config.LegacySync.CompatibilityReleases < 0 {
		return fmt.Errorf("legacy_sync.compatibility_releases must be non-negative")
	}
	if config.LegacySync.Enabled && config.LegacySync.CompatibilityReleases != 1 {
		return fmt.Errorf("legacy_sync compatibility is limited to exactly one release")
	}
	if config.Worker.Concurrency <= 0 {
		return fmt.Errorf("worker.concurrency must be positive")
	}
	if config.Worker.MaxAttempts <= 0 {
		return fmt.Errorf("worker.max_attempts must be positive")
	}
	if config.Worker.LeaseSeconds <= 0 {
		return fmt.Errorf("worker.lease_seconds must be positive")
	}
	if config.Worker.RetryBaseMS <= 0 || config.Worker.RetryMaxMS <= 0 {
		return fmt.Errorf("worker.retry_base_ms and worker.retry_max_ms must be positive")
	}
	if config.Worker.RetryMaxMS < config.Worker.RetryBaseMS {
		return fmt.Errorf("worker.retry_max_ms must be at least worker.retry_base_ms")
	}
	if config.Index.MaxLoadConcurrency <= 0 {
		return fmt.Errorf("index.max_load_concurrency must be positive")
	}
	return nil
}

func validateKnowledgeProfile(config *KnowledgeProfileConfig) error {
	if config.ProfileDir == "" {
		config.ProfileDir = DefaultKnowledgeProfileDir
	}
	if config.DefaultProfile == "" {
		config.DefaultProfile = DefaultKnowledgeProfile
	}
	if strings.TrimSpace(config.ProfileDir) == "" {
		return fmt.Errorf("knowledge_profile.profile_dir is required")
	}
	if strings.TrimSpace(config.DefaultProfile) == "" {
		return fmt.Errorf("knowledge_profile.default_profile is required")
	}
	for tenantID, profile := range config.TenantProfiles {
		if tenantID == "" || strings.TrimSpace(profile) == "" {
			return fmt.Errorf("knowledge_profile.tenant_profiles contains an empty key or value")
		}
	}
	for projectKey, profile := range config.ProjectProfiles {
		if projectKey == "" || strings.TrimSpace(profile) == "" {
			return fmt.Errorf("knowledge_profile.project_profiles contains an empty key or value")
		}
	}
	return nil
}

func validateTLS(tls TLSConfig) error {
	for field, value := range map[string]string{
		"tls.ca_file":              tls.CAFile,
		"tls.qaqd_cert_file":       tls.QaqdCertFile,
		"tls.qaqd_key_file":        tls.QaqdKeyFile,
		"tls.qaq_worker_cert_file": tls.QaqWorkerCertFile,
		"tls.qaq_worker_key_file":  tls.QaqWorkerKeyFile,
		"tls.qaq_index_cert_file":  tls.QaqIndexCertFile,
		"tls.qaq_index_key_file":   tls.QaqIndexKeyFile,
		"tls.server_name":          tls.ServerName,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s is required for certificate authentication", field)
		}
	}
	return nil
}

func validateListen(field, address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%s must be host:port", field)
	}
	if host == "" {
		return fmt.Errorf("%s must include a host", field)
	}
	if err := validatePort(port); err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	return nil
}

func validateTarget(field, target string) error {
	_, port, err := net.SplitHostPort(target)
	if err != nil {
		return fmt.Errorf("%s must be host:port", field)
	}
	return validatePort(port)
}

func validatePort(port string) error {
	value, err := strconv.Atoi(port)
	if err != nil || value < 1 || value > 65535 {
		return fmt.Errorf("port must be between 1 and 65535")
	}
	return nil
}

func validateHTTPURL(field, raw string, allowEmpty bool) error {
	if raw == "" && allowEmpty {
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s is not a valid URL", field)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return fmt.Errorf("%s must be an absolute http(s) URL without user info or fragment", field)
	}
	return nil
}

func isLoopbackEndpoint(endpoint string) bool {
	if strings.Contains(endpoint, "://") {
		parsed, err := url.Parse(endpoint)
		return err == nil && isLoopbackHost(parsed.Hostname())
	}
	host, _, err := net.SplitHostPort(endpoint)
	return err == nil && isLoopbackHost(host)
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
