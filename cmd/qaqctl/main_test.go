package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc/metadata"
)

func TestParseArgs(t *testing.T) {
	options, command, err := parseArgs([]string{
		"--config", "custom.toml",
		"--timeout", "3s",
		"--admin-url", "http://127.0.0.1:19080",
		"job", "get", "--job-id", "job-1",
	})
	if err != nil {
		t.Fatalf("parseArgs() error: %v", err)
	}
	if options.configPath != "custom.toml" || options.timeout != 3*time.Second || options.adminURL != "http://127.0.0.1:19080" {
		t.Fatal("global options were not parsed correctly")
	}
	want := []string{"job", "get", "--job-id", "job-1"}
	if fmt.Sprint(command) != fmt.Sprint(want) {
		t.Fatalf("command = %v, want %v", command, want)
	}
}

func TestExecuteRejectsInvalidArguments(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "missing command", args: nil, want: "command is required"},
		{name: "unknown command", args: []string{"unknown"}, want: "unknown command"},
		{name: "missing job id", args: []string{"job", "get"}, want: "job-id is required"},
		{name: "missing rollback version", args: []string{"snapshot", "rollback"}, want: "index-version is required"},
		{name: "empty tenant", args: []string{"verify-chain", "--tenant", ""}, want: "tenant must not be empty"},
		{name: "unexpected positional", args: []string{"config", "validate", "extra"}, want: "usage"},
		{name: "missing backup output", args: []string{"backup", "create"}, want: "--output is required"},
		{name: "offline backup confirmation", args: []string{"backup", "create", "--output", "out", "--mode", "offline"}, want: "--confirm-stopped"},
		{name: "missing restore paths", args: []string{"backup", "restore"}, want: "--backup, --database, --snapshot-root, and --upload-root are required"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := execute(test.args)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("execute(%v) error = %v, want substring %q", test.args, err, test.want)
			}
		})
	}
}

func TestRunWritesJSONErrorAndNonZero(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	if code := run([]string{"job", "get"}, &stdout, &stderr); code == 0 {
		t.Fatal("run() returned zero for invalid arguments")
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	var response errorResponse
	if err := json.Unmarshal(stderr.Bytes(), &response); err != nil {
		t.Fatalf("stderr is not JSON: %v (%q)", err, stderr.String())
	}
	if response.OK || response.Error == nil || response.Error.Code != apierr.CodeBadRequest {
		t.Fatalf("error response = %+v", response)
	}
}

func TestConfigValidatePositive(t *testing.T) {
	root := repositoryRoot(t)
	result, err := execute([]string{"--config", filepath.Join(root, "deploy", "config.example.toml"), "config", "validate"})
	if err != nil {
		t.Fatalf("config validate error: %v", err)
	}
	response, ok := result.(configValidateResponse)
	if !ok || !response.OK || response.Environment != "dev" || response.AuthMode != "insecure_dev" {
		t.Fatalf("config validate response = %#v", result)
	}
}

func TestContractAuditPositive(t *testing.T) {
	root := repositoryRoot(t)
	result, err := execute([]string{"contract", "audit", "--root", root})
	if err != nil {
		t.Fatalf("contract audit error: %v", err)
	}
	response, ok := result.(contractAuditResponse)
	if !ok || !response.OK || response.Root != root {
		t.Fatalf("contract audit response = %#v", result)
	}
}

func TestVerifyChainPositive(t *testing.T) {
	databasePath, database := newTestDatabase(t)
	appendTestEvent(t, database, "tenant-a", "actor-a", "one")
	appendTestEvent(t, database, "tenant-a", "actor-a", "two")
	configPath := writeTestConfig(t, databasePath, "127.0.0.1:1", "127.0.0.1:1")

	result, err := execute([]string{"--config", configPath, "verify-chain", "--tenant", "tenant-a"})
	if err != nil {
		t.Fatalf("verify-chain positive error: %v", err)
	}
	response, ok := result.(verifyChainResponse)
	if !ok || !response.OK || !response.Verified || response.Tenant != "tenant-a" {
		t.Fatalf("verify-chain response = %#v", result)
	}
}

func TestVerifyChainNegative(t *testing.T) {
	databasePath, database := newTestDatabase(t)
	appendTestEvent(t, database, "tenant-a", "actor-a", "one")
	appendTestEvent(t, database, "tenant-a", "actor-a", "two")
	if _, err := database.RW().Exec(`UPDATE events SET payload=? WHERE tenant_id=? AND seq=?`, []byte("tampered"), "tenant-a", 2); err != nil {
		t.Fatalf("tamper event: %v", err)
	}
	configPath := writeTestConfig(t, databasePath, "127.0.0.1:1", "127.0.0.1:1")

	_, err := execute([]string{"--config", configPath, "verify-chain", "--tenant", "tenant-a"})
	if err == nil {
		t.Fatal("verify-chain accepted tampered event")
	}
	var envelope *apierr.Error
	if !errors.As(err, &envelope) {
		t.Fatalf("verify-chain error = %T, want *apierr.Error", err)
	}
	cause, _ := envelope.Details["cause"].(string)
	if !strings.Contains(cause, "hash mismatch") {
		t.Fatalf("verify-chain cause = %q, want hash mismatch", cause)
	}
}

func TestDoctorFailsClosed(t *testing.T) {
	databasePath, _ := newTestDatabase(t)
	configPath := writeTestConfig(t, databasePath, unusedTCPAddress(t), unusedTCPAddress(t))

	result, err := execute([]string{"--config", configPath, "doctor"})
	if err == nil {
		t.Fatal("doctor succeeded with unreachable worker and index")
	}
	response, ok := result.(doctorResponse)
	if !ok || response.OK {
		t.Fatalf("doctor response = %#v, want failed report", result)
	}
	checks := make(map[string]doctorCheck)
	for _, check := range response.Checks {
		checks[check.Name] = check
	}
	if !checks["config"].Passed || !checks["sqlite_ro"].Passed {
		t.Fatalf("doctor checks = %+v, want config and sqlite_ro passing", checks)
	}
	if checks["worker_tcp"].Passed || checks["index_tcp"].Passed {
		t.Fatalf("doctor checks = %+v, want TCP checks failing", checks)
	}
}

func TestDevRPCContextUsesQAQCtlIdentity(t *testing.T) {
	deployment := &config.Config{Auth: config.AuthConfig{Mode: transport.AuthModeInsecureDev}}
	ctx, requestContext := rpcContext(context.Background(), deployment, "tenant-a", "request-1", "trace-1")
	md, ok := metadata.FromOutgoingContext(ctx)
	if !ok {
		t.Fatal("outgoing metadata is missing")
	}
	identities := md.Get(transport.ServiceIdentityMetadata)
	if len(identities) != 1 || identities[0] != ctlIdentity {
		t.Fatalf("service identities = %v, want [%s]", identities, ctlIdentity)
	}
	if requestContext.GetActorOrServiceIdentity() != ctlIdentity {
		t.Fatalf("request context identity = %q", requestContext.GetActorOrServiceIdentity())
	}
}

func TestRequireAdminTransportRequiresAdminCertificateOutsideDev(t *testing.T) {
	deployment := &config.Config{Auth: config.AuthConfig{Mode: transport.AuthModeMTLS}}
	if err := requireAdminTransport(deployment, globalOptions{}); err == nil {
		t.Fatal("admin operation accepted a missing admin certificate")
	}
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test source")
	}
	root, err := filepath.Abs(filepath.Join(filepath.Dir(file), "..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	return root
}

func newTestDatabase(t *testing.T) (string, *store.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "qaq.db")
	database, err := store.OpenRW(path, 5000)
	if err != nil {
		t.Fatalf("OpenRW: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return path, database
}

func appendTestEvent(t *testing.T, database *store.DB, tenantID, actor, payload string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.WriteTx(ctx)
	if err != nil {
		t.Fatalf("WriteTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := store.AppendEventTx(ctx, tx, tenantID, actor, []byte(payload)); err != nil {
		t.Fatalf("AppendEventTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit event: %v", err)
	}
}

func writeTestConfig(t *testing.T, databasePath, workerTarget, indexTarget string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "config.toml")
	content := fmt.Sprintf(`schema_version = "1"

[deployment]
environment = "dev"

[auth]
mode = "insecure_dev"
warning_acknowledged = true

[services.qaqd]
listen = "127.0.0.1:18080"
worker_target = %q
index_target = %q

[services.qaq_worker]
listen = "127.0.0.1:18081"

[services.qaq_index]
listen = "127.0.0.1:18082"

[storage]
driver = "sqlite"
path = %q
busy_timeout_ms = 5000

[snapshot]
root = %q

[upload]
root = %q
session_ttl_seconds = 86400

[embedding]
base_url = "http://127.0.0.1:11434/v1"
model = "deterministic-dev"
dimension = 8
timeout_ms = 30000

[policy]
profile_dir = "./deploy/profiles"
default_profile = "default"
merge_order = ["default", "tenant", "project"]

[legacy_sync]
enabled = true
compatibility_releases = 1

[worker]
concurrency = 1
max_attempts = 1
lease_seconds = 30
retry_base_ms = 100
retry_max_ms = 5000

[index]
max_load_concurrency = 1

[observability]
trace_jsonl = %q
`, workerTarget, indexTarget, filepath.ToSlash(databasePath), filepath.ToSlash(filepath.Join(root, "snapshots")), filepath.ToSlash(filepath.Join(root, "uploads")), filepath.ToSlash(filepath.Join(root, "traces.jsonl")))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func unusedTCPAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve TCP port: %v", err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("release TCP port: %v", err)
	}
	return address
}
