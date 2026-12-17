package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestConfigReloadCLIUsesActiveHashAndUploadsCandidate(t *testing.T) {
	var mu sync.Mutex
	getCalls := 0
	var reloadBody configReloadRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer config-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/config":
			mu.Lock()
			getCalls++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"schema_version":"1","config_hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","policy_id":"default","policy_version":"v1","content_type":"application/toml","content":"old"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/config/reload":
			if err := json.NewDecoder(r.Body).Decode(&reloadBody); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"schema_version":"1","policy_id":"default","policy_version":"v1","config_hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","reloaded_at":"2026-12-06T00:00:00Z"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	databasePath, _ := newTestDatabase(t)
	configPath := writeTestConfig(t, databasePath, "127.0.0.1:1", "127.0.0.1:1")
	candidatePath := filepath.Join(t.TempDir(), "candidate.toml")
	if err := os.WriteFile(candidatePath, []byte("candidate-config"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := execute([]string{
		"--config", configPath,
		"--admin-url", server.URL,
		"--admin-token", "config-token",
		"config", "reload",
		"--file", candidatePath,
	})
	if err != nil {
		t.Fatalf("config reload: %v", err)
	}
	if !json.Valid(result.(json.RawMessage)) {
		t.Fatalf("result = %s", result)
	}
	mu.Lock()
	defer mu.Unlock()
	if getCalls != 1 {
		t.Fatalf("GET calls = %d, want 1", getCalls)
	}
	if reloadBody.ExpectedConfigHash != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || reloadBody.Content != "candidate-config" || reloadBody.ContentType != "application/toml" {
		t.Fatalf("reload body = %+v", reloadBody)
	}
}

func TestConfigReloadCLIExplicitHashSkipsGet(t *testing.T) {
	getCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			getCalls++
			http.Error(w, "unexpected GET", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"schema_version":"1","policy_id":"default","policy_version":"v1","config_hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","reloaded_at":"2026-12-06T00:00:00Z"}`))
	}))
	defer server.Close()
	databasePath, _ := newTestDatabase(t)
	configPath := writeTestConfig(t, databasePath, "127.0.0.1:1", "127.0.0.1:1")
	candidatePath := filepath.Join(t.TempDir(), "candidate.toml")
	if err := os.WriteFile(candidatePath, []byte("candidate-config"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := execute([]string{
		"--config", configPath,
		"--admin-url", server.URL,
		"--admin-token", "config-token",
		"config", "reload",
		"--file", candidatePath,
		"--expected-config-hash", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if err != nil {
		t.Fatalf("config reload: %v", err)
	}
	if getCalls != 0 {
		t.Fatalf("GET calls = %d, want 0", getCalls)
	}
}
