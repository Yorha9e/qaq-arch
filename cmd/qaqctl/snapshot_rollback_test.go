package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc"
)

func TestSnapshotRollbackCLIUsesAdminHTTPAsyncJob(t *testing.T) {
	var mu sync.Mutex
	var rollbackBody map[string]any
	getCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer admin-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/snapshot/rollback":
			if err := json.NewDecoder(r.Body).Decode(&rollbackBody); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"schema_version":"1","job_id":"job_1","job_type":"snapshot_rollback","status":"committed","stage":"committed"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/jobs/job_1":
			mu.Lock()
			getCalls++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"schema_version":"1","job_id":"job_1","job_type":"snapshot_rollback","status":"succeeded","stage":"succeeded"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	databasePath, _ := newTestDatabase(t)
	configPath := writeTestConfig(t, databasePath, "127.0.0.1:1", "127.0.0.1:1")
	expectedActive := "idx-new"
	result, err := execute([]string{
		"--config", configPath,
		"--admin-url", server.URL,
		"--admin-token", "admin-token",
		"snapshot", "rollback",
		"--tenant", "tenant-a",
		"--index-version", "idx-old",
		"--expected-active-index-version", expectedActive,
		"--reason", "operator rollback",
	})
	if err != nil {
		t.Fatalf("snapshot rollback: %v", err)
	}
	raw, ok := result.(json.RawMessage)
	if !ok {
		t.Fatalf("result type = %T, want json.RawMessage", result)
	}
	var job adminJobStatus
	if err := json.Unmarshal(raw, &job); err != nil {
		t.Fatal(err)
	}
	if job.JobID != "job_1" || job.JobType != "snapshot_rollback" || job.Status != "committed" {
		t.Fatalf("job = %+v", job)
	}
	mu.Lock()
	defer mu.Unlock()
	if rollbackBody["target_index_version"] != "idx-old" || rollbackBody["expected_active_index_version"] != expectedActive || rollbackBody["reason"] != "operator rollback" {
		t.Fatalf("rollback body = %#v", rollbackBody)
	}
	contextBody, ok := rollbackBody["context"].(map[string]any)
	if !ok || contextBody["tenant_id"] != "tenant-a" {
		t.Fatalf("rollback context = %#v", rollbackBody["context"])
	}
	if getCalls != 0 {
		t.Fatalf("GET job calls = %d, want 0 without --wait", getCalls)
	}
}

func TestSnapshotRollbackCLIWaitPollsAdminJob(t *testing.T) {
	var mu sync.Mutex
	getCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/snapshot/rollback":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"schema_version":"1","job_id":"job_wait","job_type":"snapshot_rollback","status":"indexing","stage":"indexing"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/jobs/job_wait":
			mu.Lock()
			getCalls++
			call := getCalls
			mu.Unlock()
			if call == 1 {
				_, _ = w.Write([]byte(`{"schema_version":"1","job_id":"job_wait","job_type":"snapshot_rollback","status":"indexing","stage":"indexing"}`))
				return
			}
			_, _ = w.Write([]byte(`{"schema_version":"1","job_id":"job_wait","job_type":"snapshot_rollback","status":"succeeded","stage":"succeeded"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	databasePath, _ := newTestDatabase(t)
	configPath := writeTestConfig(t, databasePath, "127.0.0.1:1", "127.0.0.1:1")
	result, err := execute([]string{
		"--config", configPath,
		"--admin-url", server.URL,
		"--admin-token", "admin-token",
		"snapshot", "rollback",
		"--tenant", "tenant-a",
		"--index-version", "idx-old",
		"--wait",
	})
	if err != nil {
		t.Fatalf("snapshot rollback --wait: %v", err)
	}
	var job adminJobStatus
	if err := json.Unmarshal(result.(json.RawMessage), &job); err != nil {
		t.Fatal(err)
	}
	if job.Status != "succeeded" {
		t.Fatalf("job = %+v", job)
	}
	mu.Lock()
	defer mu.Unlock()
	if getCalls < 2 {
		t.Fatalf("GET job calls = %d, want at least 2", getCalls)
	}
}

func TestSnapshotStatusCLIUsesAdminHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/admin/snapshot" || r.URL.Query().Get("tenant") != "tenant-a" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schema_version":"1","tenant_id":"tenant-a","active":null,"in_progress":null,"history":[]}`))
	}))
	defer server.Close()
	databasePath, _ := newTestDatabase(t)
	configPath := writeTestConfig(t, databasePath, "127.0.0.1:1", "127.0.0.1:1")
	result, err := execute([]string{
		"--config", configPath,
		"--admin-url", server.URL,
		"--admin-token", "admin-token",
		"snapshot", "status",
		"--tenant", "tenant-a",
	})
	if err != nil {
		t.Fatalf("snapshot status: %v", err)
	}
	if !strings.Contains(string(result.(json.RawMessage)), `"tenant_id":"tenant-a"`) {
		t.Fatalf("status response = %s", result)
	}
}

func TestSnapshotStatusCLIDefaultsToTokenTenant(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/admin/snapshot" || r.URL.Query().Get("tenant") != "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schema_version":"1","tenant_id":"tenant-a","active":null,"in_progress":null,"history":[]}`))
	}))
	defer server.Close()
	databasePath, _ := newTestDatabase(t)
	configPath := writeTestConfig(t, databasePath, "127.0.0.1:1", "127.0.0.1:1")
	if _, err := execute([]string{
		"--config", configPath,
		"--admin-url", server.URL,
		"--admin-token", "admin-token",
		"snapshot", "status",
	}); err != nil {
		t.Fatalf("snapshot status: %v", err)
	}
}

func startSnapshotRollbackTestServer(t *testing.T, register func(*grpc.Server)) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.UnaryInterceptor(transport.UnaryServerInterceptor(transport.IdentityConfig{
		Environment: "dev",
		AuthMode:    transport.AuthModeInsecureDev,
	})))
	register(server)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return listener.Addr().String()
}
