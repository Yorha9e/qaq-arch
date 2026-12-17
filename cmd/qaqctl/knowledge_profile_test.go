package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
)

func TestKnowledgeProfileValidateFileAndDirectory(t *testing.T) {
	t.Setenv("QAQ_ADMIN_TOKEN", "")
	dir := t.TempDir()
	writeKnowledgeProfileFixture(t, dir, "engineering_v1.toml", "engineering_v1", "1.0.0", 0.6)
	writeKnowledgeProfileFixture(t, dir, "alpha_v1.toml", "alpha_v1", "0.9.0", 0.5)
	configPath := writeKnowledgeProfileTestConfig(t, dir)

	result, err := execute([]string{"--config", configPath, "knowledge-profile", "validate"})
	if err != nil {
		t.Fatalf("knowledge-profile validate directory: %v", err)
	}
	response, ok := result.(knowledgeProfileValidateResponse)
	if !ok || !response.Valid || response.SchemaVersion != schemaVersion || len(response.Errors) != 0 {
		t.Fatalf("directory validation response = %#v", result)
	}
	if response.ConfigHash != nil || len(response.Profiles) != 2 {
		t.Fatalf("directory validation metadata = %#v", response)
	}
	if response.Profiles[0].ProfileID != "alpha_v1" || response.Profiles[1].ProfileID != "engineering_v1" {
		t.Fatalf("directory profiles are not sorted: %#v", response.Profiles)
	}

	profilePath := filepath.Join(dir, "engineering_v1.toml")
	result, err = execute([]string{"knowledge-profile", "validate", "--file", profilePath})
	if err != nil {
		t.Fatalf("knowledge-profile validate file: %v", err)
	}
	response, ok = result.(knowledgeProfileValidateResponse)
	if !ok || !response.Valid || response.ConfigHash == nil || len(*response.ConfigHash) != 64 || len(response.Profiles) != 0 {
		t.Fatalf("file validation response = %#v", result)
	}
	content, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := kprofile.Compile(content)
	if err != nil {
		t.Fatal(err)
	}
	wantHash, err := kprofile.ConfigHash(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if *response.ConfigHash != wantHash {
		t.Fatal("file validation returned the wrong config hash")
	}
}

func TestKnowledgeProfileValidateInvalidInputReturnsAuthoritativeError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid.toml")
	if err := os.WriteFile(path, []byte("schema_version ="), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := execute([]string{"knowledge-profile", "validate", "--file", path})
	if err == nil {
		t.Fatal("invalid profile was accepted")
	}
	response, ok := result.(knowledgeProfileValidateResponse)
	if !ok || response.Valid || response.ConfigHash != nil || len(response.Errors) != 1 {
		t.Fatalf("invalid validation response = %#v", result)
	}
	if response.Errors[0].Code != "invalid_toml" || response.Errors[0].Line <= 0 {
		t.Fatalf("invalid validation error = %#v", response.Errors[0])
	}
	var apiError *apierr.Error
	if !errors.As(err, &apiError) || apiError.Code != apierr.CodeValidationFailed {
		t.Fatalf("invalid validation error = %v, want validation_failed", err)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"knowledge-profile", "validate", "--file", path}, &stdout, &stderr); code == 0 {
		t.Fatal("run() returned zero for invalid local input")
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	var envelope errorResponse
	if err := json.Unmarshal(stderr.Bytes(), &envelope); err != nil {
		t.Fatalf("stderr is not JSON: %v", err)
	}
	if envelope.Error == nil || envelope.Error.Code != apierr.CodeValidationFailed {
		t.Fatalf("error envelope = %#v", envelope)
	}
	validation, ok := envelope.Error.Details["validation"].(map[string]any)
	if !ok || validation["valid"] != false {
		t.Fatalf("validation details = %#v", envelope.Error.Details)
	}
}

func TestKnowledgeProfileListDoesNotRequireToken(t *testing.T) {
	t.Setenv("QAQ_ADMIN_TOKEN", "")
	dir := t.TempDir()
	writeKnowledgeProfileFixture(t, dir, "engineering_v1.toml", "engineering_v1", "1.0.0", 0.6)
	writeKnowledgeProfileFixture(t, dir, "alpha_v1.toml", "alpha_v1", "0.9.0", 0.5)
	configPath := writeKnowledgeProfileTestConfig(t, dir)

	result, err := execute([]string{"--config", configPath, "knowledge-profile", "list"})
	if err != nil {
		t.Fatalf("knowledge-profile list: %v", err)
	}
	response, ok := result.(knowledgeProfileListResponse)
	if !ok || response.SchemaVersion != schemaVersion || len(response.Profiles) != 2 {
		t.Fatalf("list response = %#v", result)
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var shape map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &shape); err != nil {
		t.Fatal(err)
	}
	if len(shape) != 2 || shape["schema_version"] == nil || shape["profiles"] == nil {
		t.Fatalf("list response shape = %s", encoded)
	}
}

func TestKnowledgeProfileStatusHTTPDefaultsAndHeaders(t *testing.T) {
	const token = "status-secret-token"
	dir := t.TempDir()
	writeKnowledgeProfileFixture(t, dir, "engineering_v1.toml", "engineering_v1", "1.0.0", 0.6)
	configPath := writeKnowledgeProfileTestConfig(t, dir)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/v1/admin/knowledge-profile/status" {
			t.Errorf("status request = %s %s", request.Method, request.URL.Path)
		}
		query := request.URL.Query()
		if query.Get("tenant") != "" || query.Get("project") != "" || query.Get("profile") != "engineering_v1" {
			t.Errorf("status query = %v", query)
		}
		if request.Header.Get("Authorization") != "Bearer "+token {
			t.Error("status request has the wrong Authorization header")
		}
		if request.Header.Get("Accept") != "application/json" || request.Header.Get("Content-Type") != "application/json" {
			t.Error("status request did not use JSON headers")
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(kprofile.Snapshot{
			SchemaVersion:  schemaVersion,
			ProfileID:      "engineering_v1",
			ProfileVersion: "1.0.0",
			ConfigHash:     strings.Repeat("a", 64),
			TenantID:       "internal",
		})
	}))
	defer server.Close()

	result, err := execute([]string{
		"--config", configPath,
		"--admin-url", server.URL,
		"--admin-token", token,
		"knowledge-profile", "status",
	})
	if err != nil {
		t.Fatalf("knowledge-profile status: %v", err)
	}
	raw, ok := result.(json.RawMessage)
	if !ok {
		t.Fatalf("status result type = %T", result)
	}
	var snapshot kprofile.Snapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.ProfileID != "engineering_v1" || snapshot.TenantID != "internal" || snapshot.ConfigHash != strings.Repeat("a", 64) {
		t.Fatalf("status snapshot = %#v", snapshot)
	}
}

func TestKnowledgeProfileStatusAndReloadRequireToken(t *testing.T) {
	t.Setenv("QAQ_ADMIN_TOKEN", "")
	dir := t.TempDir()
	writeKnowledgeProfileFixture(t, dir, "engineering_v1.toml", "engineering_v1", "1.0.0", 0.6)
	configPath := writeKnowledgeProfileTestConfig(t, dir)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	for _, command := range []string{"status", "reload"} {
		t.Run(command, func(t *testing.T) {
			_, err := execute([]string{"--config", configPath, "--admin-url", server.URL, "knowledge-profile", command})
			var apiError *apierr.Error
			if !errors.As(err, &apiError) || apiError.Code != apierr.CodeUnauthorized {
				t.Fatalf("%s error = %v, want unauthorized", command, err)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatal("admin HTTP request was made without a token")
	}
}

func TestKnowledgeProfileReloadWithExplicitHash(t *testing.T) {
	const token = "reload-secret-token"
	dir := t.TempDir()
	writeKnowledgeProfileFixture(t, dir, "engineering_v1.toml", "engineering_v1", "1.0.0", 0.6)
	configPath := writeKnowledgeProfileTestConfig(t, dir)
	expectedHash := strings.Repeat("b", 64)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls.Add(1)
		if request.Method != http.MethodPost || request.URL.Path != "/v1/admin/knowledge-profile/reload" {
			t.Errorf("reload request = %s %s", request.Method, request.URL.Path)
		}
		if request.Header.Get("Authorization") != "Bearer "+token {
			t.Error("reload request has the wrong Authorization header")
		}
		var body knowledgeProfileReloadRequest
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Errorf("decode reload body: %v", err)
		}
		if body.SchemaVersion != schemaVersion || body.ExpectedConfigHash != expectedHash {
			t.Errorf("reload body = %#v", body)
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(kprofile.Snapshot{
			SchemaVersion:  schemaVersion,
			ProfileID:      "engineering_v1",
			ProfileVersion: "2.0.0",
			ConfigHash:     strings.Repeat("c", 64),
			TenantID:       "internal",
		})
	}))
	defer server.Close()

	result, err := execute([]string{
		"--config", configPath,
		"--admin-url", server.URL,
		"--admin-token", token,
		"knowledge-profile", "reload",
		"--tenant", "tenant-a",
		"--project", "p1",
		"--profile", "alpha_v1",
		"--expected-config-hash", expectedHash,
	})
	if err != nil {
		t.Fatalf("knowledge-profile reload: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("reload HTTP calls = %d, want 1", calls.Load())
	}
	raw, ok := result.(json.RawMessage)
	if !ok {
		t.Fatalf("reload result type = %T", result)
	}
	var snapshot kprofile.Snapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.ProfileVersion != "2.0.0" || snapshot.ConfigHash != strings.Repeat("c", 64) {
		t.Fatalf("reload snapshot = %#v", snapshot)
	}
}

func TestKnowledgeProfileReloadLooksUpHashWhenOmitted(t *testing.T) {
	const token = "reload-lookup-secret-token"
	dir := t.TempDir()
	writeKnowledgeProfileFixture(t, dir, "engineering_v1.toml", "engineering_v1", "1.0.0", 0.6)
	configPath := writeKnowledgeProfileTestConfig(t, dir)
	oldHash := strings.Repeat("d", 64)
	newHash := strings.Repeat("e", 64)
	methods := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		methods <- request.Method
		writer.Header().Set("Content-Type", "application/json")
		switch request.Method {
		case http.MethodGet:
			query := request.URL.Query()
			if query.Get("tenant") != "tenant-a" || query.Get("project") != "p1" || query.Get("profile") != "alpha_v1" {
				t.Errorf("hash lookup query = %v", query)
			}
			_ = json.NewEncoder(writer).Encode(kprofile.Snapshot{ConfigHash: oldHash})
		case http.MethodPost:
			var body knowledgeProfileReloadRequest
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Errorf("decode reload body: %v", err)
			}
			if body.ExpectedConfigHash != oldHash {
				t.Errorf("reload expected hash = %q", body.ExpectedConfigHash)
			}
			_ = json.NewEncoder(writer).Encode(kprofile.Snapshot{ConfigHash: newHash, ProfileVersion: "2.0.0"})
		default:
			t.Errorf("unexpected method %s", request.Method)
		}
	}))
	defer server.Close()

	result, err := execute([]string{
		"--config", configPath,
		"--admin-url", server.URL,
		"--admin-token", token,
		"knowledge-profile", "reload",
		"--tenant", "tenant-a",
		"--project", "p1",
		"--profile", "alpha_v1",
	})
	if err != nil {
		t.Fatalf("knowledge-profile reload lookup: %v", err)
	}
	if first, second := <-methods, <-methods; first != http.MethodGet || second != http.MethodPost {
		t.Fatalf("reload methods = %s, %s", first, second)
	}
	raw := result.(json.RawMessage)
	var snapshot kprofile.Snapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.ConfigHash != newHash {
		t.Fatalf("reload snapshot = %#v", snapshot)
	}
}

func TestKnowledgeProfileHTTPErrorDoesNotLeakToken(t *testing.T) {
	const token = "status-error-secret-token"
	dir := t.TempDir()
	writeKnowledgeProfileFixture(t, dir, "engineering_v1.toml", "engineering_v1", "1.0.0", 0.6)
	configPath := writeKnowledgeProfileTestConfig(t, dir)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(writer).Encode(apierr.HTTPEnvelope{
			SchemaVersion: schemaVersion,
			Error: &apierr.Error{
				Code:    apierr.CodeUnauthorized,
				Message: "invalid token " + token,
				Details: map[string]any{"token": token},
			},
		})
	}))
	defer server.Close()

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"--config", configPath,
		"--admin-url", server.URL,
		"--admin-token", token,
		"knowledge-profile", "status",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatal("status with an admin error returned zero")
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	if strings.Contains(stderr.String(), token) {
		t.Fatal("status error leaked the admin token")
	}
	if !strings.Contains(stderr.String(), "unauthorized") || !strings.Contains(stderr.String(), "[REDACTED]") {
		t.Fatalf("stderr = %s", stderr.String())
	}
}

func writeKnowledgeProfileFixture(t *testing.T, dir, filename, profileID, version string, unknownFresh float64) {
	t.Helper()
	content := fmt.Sprintf(`schema_version = "1"
profile_id = %q
profile_version = %q
profile_kind = "governance"
description = "test profile"
[defaults]
missing_coverage = "NOT_COVERED"
unknown_fresh = %v
`, profileID, version, unknownFresh)
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}
}

func writeKnowledgeProfileTestConfig(t *testing.T, profileDir string) string {
	t.Helper()
	databasePath, _ := newTestDatabase(t)
	configPath := writeTestConfig(t, databasePath, "127.0.0.1:1", "127.0.0.1:1")
	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	section := fmt.Sprintf("[knowledge_profile]\nprofile_dir = %q\ndefault_profile = \"engineering_v1\"\ntenant_profiles = {}\nproject_profiles = {}\n\n", filepath.ToSlash(profileDir))
	content = bytes.Replace(content, []byte("[legacy_sync]"), append([]byte(section), []byte("[legacy_sync]")...), 1)
	if err := os.WriteFile(configPath, content, 0o600); err != nil {
		t.Fatalf("write knowledge-profile config: %v", err)
	}
	return configPath
}
