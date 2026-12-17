package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func validConfig() *Config {
	return &Config{
		SchemaVersion: "1",
		Deployment:    DeploymentConfig{Environment: "dev"},
		Auth:          AuthConfig{Mode: "insecure_dev", WarningAcknowledged: true},
		Services: ServicesConfig{
			Qaqd:      ServiceConfig{Listen: "127.0.0.1:8080", WorkerTarget: "127.0.0.1:8081", IndexTarget: "127.0.0.1:8082"},
			QaqWorker: ServiceConfig{Listen: "127.0.0.1:8081"},
			QaqIndex:  ServiceConfig{Listen: "127.0.0.1:8082"},
		},
		Storage:   StorageConfig{Driver: "sqlite", Path: "./var/qaq.db", BusyTimeoutMS: 5000},
		Snapshot:  SnapshotConfig{Root: "./var/snapshots"},
		Upload:    UploadConfig{Root: "./var/uploads", SessionTTLSeconds: 86400},
		Embedding: EmbeddingConfig{BaseURL: "http://127.0.0.1:11434/v1", Model: "model", Dimension: 768, TimeoutMS: 30000},
		Policy: PolicyConfig{
			ProfileDir:     "./deploy/profiles",
			DefaultProfile: "default",
			MergeOrder:     []string{"default", "tenant", "project"},
		},
		LegacySync: LegacySyncConfig{Enabled: true, CompatibilityReleases: 1},
		Worker:     WorkerConfig{Concurrency: 4, MaxAttempts: 5, LeaseSeconds: 30, RetryBaseMS: 100, RetryMaxMS: 5000},
		Index:      IndexConfig{MaxLoadConcurrency: 1},
		Observability: ObservabilityConfig{
			TraceJSONL: "./var/traces.jsonl",
		},
	}
}

func enableMTLS(config *Config) {
	config.Auth.Mode = "mtls"
	config.TLS = TLSConfig{
		CAFile:            "ca.pem",
		QaqdCertFile:      "qaqd.pem",
		QaqdKeyFile:       "qaqd.key",
		QaqWorkerCertFile: "worker.pem",
		QaqWorkerKeyFile:  "worker.key",
		QaqIndexCertFile:  "index.pem",
		QaqIndexKeyFile:   "index.key",
		ServerName:        "qaq.local",
	}
}

func TestLoadExampleConfig(t *testing.T) {
	config, err := Load(filepath.Join("..", "..", "deploy", "config.example.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if config.Deployment.Environment != "dev" || config.Auth.Mode != "insecure_dev" {
		t.Fatalf("unexpected deployment/auth: %+v", config)
	}
	if config.Policy.TenantProfiles["internal"] != "internal" || config.Policy.ProjectProfiles["internal/project-example"] != "project-example" {
		t.Fatalf("inline tables were not decoded: %+v", config.Policy)
	}
	if config.Migration.DefaultMode != "legacy" || config.Migration.TenantModes["internal"] != "dual" {
		t.Fatalf("migration modes were not decoded: %+v", config.Migration)
	}
	if config.KnowledgeProfile.ProfileDir != DefaultKnowledgeProfileDir || config.KnowledgeProfile.DefaultProfile != DefaultKnowledgeProfile {
		t.Fatalf("unexpected knowledge profile config: %+v", config.KnowledgeProfile)
	}
}

func TestInsecureDevRequiresDevAndLoopback(t *testing.T) {
	config := validConfig()
	if err := Validate(config); err != nil {
		t.Fatalf("loopback dev config rejected: %v", err)
	}
	config.Services.Qaqd.Listen = "0.0.0.0:8080"
	if err := Validate(config); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback insecure_dev error = %v", err)
	}
	config = validConfig()
	config.Deployment.Environment = "staging"
	if err := Validate(config); err == nil || !strings.Contains(err.Error(), "mtls") {
		t.Fatalf("staging insecure_dev error = %v", err)
	}
}

func TestStagingAndProductionRequireMTLS(t *testing.T) {
	for _, environment := range []string{"staging", "production"} {
		config := validConfig()
		config.Deployment.Environment = environment
		enableMTLS(config)
		if err := Validate(config); err != nil {
			t.Fatalf("%s mtls config rejected: %v", environment, err)
		}
		config.Auth.Mode = "local_cert"
		if err := Validate(config); err == nil || !strings.Contains(err.Error(), "mtls") {
			t.Fatalf("%s local_cert error = %v", environment, err)
		}
	}
}

func TestLoadRejectsMalformedAndUnknownConfig(t *testing.T) {
	tests := []string{
		"schema_version = \"1\"\n[deployment\nenvironment = \"dev\"\n",
		"schema_version = \"1\"\nunknown = true\n",
		"schema_version = 1\n",
	}
	for index, content := range tests {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Fatalf("case %d: malformed config was accepted", index)
		}
	}
}

func TestValidateNilAndUnsafeEmbedding(t *testing.T) {
	if err := Validate(nil); err == nil {
		t.Fatal("nil config was accepted")
	}
	config := validConfig()
	config.Embedding.BaseURL = "https://embeddings.example/v1"
	if err := Validate(config); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback embedding error = %v", err)
	}
}

func TestKnowledgeProfileConfigDefaultsAndOverrides(t *testing.T) {
	config := validConfig()
	if err := Validate(config); err != nil {
		t.Fatal(err)
	}
	if config.KnowledgeProfile.ProfileDir != DefaultKnowledgeProfileDir || config.KnowledgeProfile.DefaultProfile != DefaultKnowledgeProfile {
		t.Fatalf("defaults were not applied: %+v", config.KnowledgeProfile)
	}

	config.KnowledgeProfile = KnowledgeProfileConfig{
		ProfileDir:      "./profiles/knowledge",
		DefaultProfile:  "product_ops_v1",
		TenantProfiles:  map[string]string{"tenant": "tenant_profile"},
		ProjectProfiles: map[string]string{"tenant/project": "project_profile"},
	}
	if err := Validate(config); err != nil {
		t.Fatalf("explicit knowledge profile config rejected: %v", err)
	}
}

func TestKnowledgeProfileConfigRejectsEmptyReferences(t *testing.T) {
	for _, config := range []*Config{
		func() *Config {
			value := validConfig()
			value.KnowledgeProfile.TenantProfiles = map[string]string{"": "profile"}
			return value
		}(),
		func() *Config {
			value := validConfig()
			value.KnowledgeProfile.ProjectProfiles = map[string]string{"tenant/project": ""}
			return value
		}(),
	} {
		if err := Validate(config); err == nil || !strings.Contains(err.Error(), "knowledge_profile") {
			t.Fatalf("empty reference error = %v", err)
		}
	}
}

func TestLoadKnowledgeProfileOptionalAndStrict(t *testing.T) {
	example, err := os.ReadFile(filepath.Join("..", "..", "deploy", "config.example.toml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(example)
	start := strings.Index(text, "[knowledge_profile]")
	if start < 0 {
		t.Fatal("example config is missing knowledge_profile section")
	}
	end := strings.Index(text[start:], "[migration]")
	if end < 0 {
		t.Fatal("example config is missing migration section")
	}
	withoutSection := text[:start] + text[start+end:]
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(withoutSection), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := Load(path)
	if err != nil {
		t.Fatalf("old config without knowledge_profile failed: %v", err)
	}
	if config.KnowledgeProfile.ProfileDir != DefaultKnowledgeProfileDir || config.KnowledgeProfile.DefaultProfile != DefaultKnowledgeProfile {
		t.Fatalf("old config defaults = %+v", config.KnowledgeProfile)
	}

	unknown := strings.Replace(text, "[knowledge_profile]\n", "[knowledge_profile]\nunknown = true\n", 1)
	if err := os.WriteFile(path, []byte(unknown), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "unknown key") {
		t.Fatalf("unknown knowledge_profile key error = %v", err)
	}
}

func TestServiceConfigAdminListenAddress(t *testing.T) {
	tests := []struct {
		name    string
		service ServiceConfig
		want    string
		wantErr bool
	}{
		{name: "derive ipv4", service: ServiceConfig{Listen: "127.0.0.1:8080"}, want: "127.0.0.1:9080"},
		{name: "derive ipv6", service: ServiceConfig{Listen: "[::1]:8081"}, want: "[::1]:9081"},
		{name: "derive maximum port", service: ServiceConfig{Listen: "127.0.0.1:64535"}, want: "127.0.0.1:65535"},
		{name: "explicit overrides derivation", service: ServiceConfig{Listen: "127.0.0.1:65535", AdminListen: "127.0.0.1:19080"}, want: "127.0.0.1:19080"},
		{name: "overflow", service: ServiceConfig{Listen: "127.0.0.1:64536"}, wantErr: true},
		{name: "invalid explicit port", service: ServiceConfig{Listen: "127.0.0.1:8080", AdminListen: "127.0.0.1:0"}, wantErr: true},
		{name: "invalid listen", service: ServiceConfig{Listen: "127.0.0.1"}, wantErr: true},
		{name: "empty host", service: ServiceConfig{Listen: ":8080"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := test.service.AdminListenAddress()
			if test.wantErr {
				if err == nil {
					t.Fatalf("AdminListenAddress() = %q, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("AdminListenAddress(): %v", err)
			}
			if got != test.want {
				t.Fatalf("AdminListenAddress() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestValidateRejectsNonLoopbackAdminListenersInAllEnvironments(t *testing.T) {
	services := []struct {
		name string
		set  func(*Config, string)
	}{
		{name: "qaqd", set: func(config *Config, address string) { config.Services.Qaqd.AdminListen = address }},
		{name: "qaq_worker", set: func(config *Config, address string) { config.Services.QaqWorker.AdminListen = address }},
		{name: "qaq_index", set: func(config *Config, address string) { config.Services.QaqIndex.AdminListen = address }},
	}
	for _, environment := range []string{"dev", "staging", "production"} {
		for _, service := range services {
			t.Run(environment+"/"+service.name, func(t *testing.T) {
				config := validConfig()
				config.Deployment.Environment = environment
				if environment != "dev" {
					enableMTLS(config)
				}
				service.set(config, "0.0.0.0:19080")
				err := Validate(config)
				if err == nil || !strings.Contains(err.Error(), "services."+service.name+".admin_listen") || !strings.Contains(err.Error(), "loopback") {
					t.Fatalf("non-loopback admin error = %v", err)
				}
			})
		}
	}
}

func TestValidateRejectsInvalidAdminListenPorts(t *testing.T) {
	for _, address := range []string{"127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1"} {
		config := validConfig()
		config.Services.QaqWorker.AdminListen = address
		if err := Validate(config); err == nil || !strings.Contains(err.Error(), "services.qaq_worker.admin_listen") {
			t.Fatalf("admin address %q error = %v", address, err)
		}
	}
}

func TestInsecureDevIncludesAdminListeners(t *testing.T) {
	config := validConfig()
	config.Services.QaqIndex.AdminListen = "0.0.0.0:19082"
	err := Validate(config)
	if err == nil || !strings.Contains(err.Error(), "insecure_dev") || !strings.Contains(err.Error(), "services.qaq_index.admin_listen") {
		t.Fatalf("insecure_dev admin listener error = %v", err)
	}
}

func TestObservabilityTimeoutDefaultAndNegative(t *testing.T) {
	config := validConfig()
	if err := Validate(config); err != nil {
		t.Fatal(err)
	}
	if config.Observability.OTelTimeoutMS != DefaultOTelTimeoutMS {
		t.Fatalf("default otel_timeout_ms = %d, want %d", config.Observability.OTelTimeoutMS, DefaultOTelTimeoutMS)
	}

	config = validConfig()
	config.Observability.OTelTimeoutMS = 2500
	if err := Validate(config); err != nil {
		t.Fatal(err)
	}
	if config.Observability.OTelTimeoutMS != 2500 {
		t.Fatalf("explicit otel_timeout_ms = %d, want 2500", config.Observability.OTelTimeoutMS)
	}

	config = validConfig()
	config.Observability.OTelTimeoutMS = -1
	if err := Validate(config); err == nil || !strings.Contains(err.Error(), "observability.otel_timeout_ms") {
		t.Fatalf("negative otel_timeout_ms error = %v", err)
	}
}

func TestPprofDefaultAndValidation(t *testing.T) {
	config := validConfig()
	if err := Validate(config); err != nil {
		t.Fatal(err)
	}
	if config.Observability.PprofEnabled {
		t.Fatal("pprof_enabled must default to false")
	}

	config = validConfig()
	config.Observability.PprofEnabled = true
	if err := Validate(config); err != nil {
		t.Fatalf("pprof with derived loopback admin rejected: %v", err)
	}

	config = validConfig()
	config.Observability.PprofEnabled = true
	config.Services.Qaqd.AdminListen = "0.0.0.0:19080"
	if err := Validate(config); err == nil || !strings.Contains(err.Error(), "pprof_enabled") || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("pprof with non-loopback admin error = %v", err)
	}

	config = validConfig()
	config.Observability.PprofEnabled = true
	config.Services.QaqWorker.AdminListen = "127.0.0.1:65536"
	if err := Validate(config); err == nil {
		t.Fatal("pprof with invalid admin port was accepted")
	}
}

func TestLoadExampleConfigM4Settings(t *testing.T) {
	config, err := Load(filepath.Join("..", "..", "deploy", "config.example.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if config.Services.Qaqd.AdminListen != "127.0.0.1:19080" ||
		config.Services.QaqWorker.AdminListen != "127.0.0.1:19081" ||
		config.Services.QaqIndex.AdminListen != "127.0.0.1:19082" {
		t.Fatalf("unexpected example admin listeners: %+v", config.Services)
	}
	if config.Observability.OTelTimeoutMS != 10000 {
		t.Fatalf("example otel_timeout_ms = %d, want 10000", config.Observability.OTelTimeoutMS)
	}
	if config.Observability.PprofEnabled {
		t.Fatal("example pprof_enabled must be false")
	}
}

func TestLoadConfigWithoutOptionalM4Settings(t *testing.T) {
	example, err := os.ReadFile(filepath.Join("..", "..", "deploy", "config.example.toml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(example)
	for _, assignment := range []string{
		`admin_listen = "127.0.0.1:19080"`,
		`admin_listen = "127.0.0.1:19081"`,
		`admin_listen = "127.0.0.1:19082"`,
		"otel_timeout_ms = 10000",
		"pprof_enabled = false",
	} {
		if !strings.Contains(text, assignment) {
			t.Fatalf("example config is missing %s", assignment)
		}
		text = strings.Replace(text, assignment+"\n", "", 1)
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := Load(path)
	if err != nil {
		t.Fatalf("config without optional M4 settings failed: %v", err)
	}
	address, err := config.Services.Qaqd.AdminListenAddress()
	if err != nil {
		t.Fatal(err)
	}
	if address != "127.0.0.1:19080" {
		t.Fatalf("derived admin address = %q, want 127.0.0.1:19080", address)
	}
	if config.Observability.OTelTimeoutMS != DefaultOTelTimeoutMS || config.Observability.PprofEnabled {
		t.Fatalf("unexpected M4 defaults: %+v", config.Observability)
	}
}
