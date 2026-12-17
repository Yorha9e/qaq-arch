package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
)

type jobRetryWorkerServer struct {
	workerv1.UnimplementedWorkerCommandServer
	requests chan *workerv1.RetryJobRequest
}

func (s *jobRetryWorkerServer) RetryJob(_ context.Context, request *workerv1.RetryJobRequest) (*workerv1.RetryJobResponse, error) {
	s.requests <- request
	return &workerv1.RetryJobResponse{
		Job: &workerv1.JobStatus{
			JobId:         request.JobId,
			Context:       request.Context,
			Status:        workerv1.JobState_JOB_STATE_VALIDATING,
			SchemaVersion: schemaVersion,
		},
		SchemaVersion: schemaVersion,
	}, nil
}

func TestJobRetryCLIUsesWorkerRPC(t *testing.T) {
	worker := &jobRetryWorkerServer{requests: make(chan *workerv1.RetryJobRequest, 1)}
	workerTarget := startSnapshotRollbackTestServer(t, func(server *grpc.Server) {
		workerv1.RegisterWorkerCommandServer(server, worker)
	})
	databasePath, _ := newTestDatabase(t)
	configPath := writeTestConfig(t, databasePath, workerTarget, "127.0.0.1:1")

	result, err := execute([]string{
		"--config", configPath,
		"job", "retry",
		"--job-id", "job-1",
		"--tenant", "internal",
		"--reason", "operator requested retry",
	})
	if err != nil {
		t.Fatalf("job retry: %v", err)
	}
	raw, ok := result.(json.RawMessage)
	if !ok {
		t.Fatalf("retry result type = %T", result)
	}
	var response workerv1.RetryJobResponse
	if err := protojson.Unmarshal(raw, &response); err != nil {
		t.Fatalf("decode retry response: %v", err)
	}
	if response.GetJob().GetJobId() != "job-1" || response.GetJob().GetStatus() != workerv1.JobState_JOB_STATE_VALIDATING || response.GetSchemaVersion() != schemaVersion {
		t.Fatalf("retry response = %v", response.String())
	}

	select {
	case request := <-worker.requests:
		if request.GetJobId() != "job-1" || request.GetReason() != "operator requested retry" || request.GetSchemaVersion() != schemaVersion {
			t.Fatalf("RetryJob request = %v", request.String())
		}
		if request.GetContext().GetTenantId() != "internal" || request.GetContext().GetActorOrServiceIdentity() != ctlIdentity {
			t.Fatalf("RetryJob context = %v", request.GetContext().String())
		}
	default:
		t.Fatal("worker RetryJob was not called")
	}
}

func TestJobRetryValidatesReason(t *testing.T) {
	tests := []struct {
		name   string
		reason string
		want   string
	}{
		{name: "missing", want: "reason must contain between 1 and 1024 characters"},
		{name: "blank", reason: "   ", want: "reason must contain between 1 and 1024 characters"},
		{name: "too long", reason: strings.Repeat("x", 1025), want: "reason must contain between 1 and 1024 characters"},
		{name: "too many unicode characters", reason: strings.Repeat("界", 1025), want: "reason must contain between 1 and 1024 characters"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			args := []string{"job", "retry", "--job-id", "job-1", "--tenant", "internal"}
			if test.reason != "" {
				args = append(args, "--reason", test.reason)
			}
			_, err := execute(args)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("job retry error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestJobRetryRequiresTenant(t *testing.T) {
	_, err := execute([]string{"job", "retry", "--job-id", "job-1", "--reason", "operator requested retry"})
	if err == nil || !strings.Contains(err.Error(), "tenant is required") {
		t.Fatalf("job retry error = %v, want tenant requirement", err)
	}
}

func TestJobRetryRequiresAdminCertificateOutsideDev(t *testing.T) {
	configPath := writeMTLSJobRetryTestConfig(t)
	_, err := execute([]string{
		"--config", configPath,
		"job", "retry",
		"--job-id", "job-1",
		"--tenant", "internal",
		"--reason", "operator requested retry",
	})
	var apiError *apierr.Error
	if !errors.As(err, &apiError) || apiError.Code != apierr.CodeForbidden {
		t.Fatalf("job retry cert gate error = %v, want forbidden", err)
	}
	if !strings.Contains(err.Error(), "--cert and --key") || strings.Contains(err.Error(), "snapshot rollback") {
		t.Fatalf("job retry cert gate error = %v", err)
	}
}

func writeMTLSJobRetryTestConfig(t *testing.T) string {
	t.Helper()
	databasePath, _ := newTestDatabase(t)
	configPath := writeTestConfig(t, databasePath, "127.0.0.1:1", "127.0.0.1:1")
	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(content), `environment = "dev"`, `environment = "production"`, 1)
	text = strings.Replace(text, "mode = \"insecure_dev\"\nwarning_acknowledged = true", `mode = "mtls"`, 1)
	tlsSection := `[tls]
ca_file = "test-ca.pem"
qaqd_cert_file = "test-qaqd.pem"
qaqd_key_file = "test-qaqd.key"
qaq_worker_cert_file = "test-worker.pem"
qaq_worker_key_file = "test-worker.key"
qaq_index_cert_file = "test-index.pem"
qaq_index_key_file = "test-index.key"
server_name = "qaqd"

`
	text = strings.Replace(text, "[storage]", tlsSection+"[storage]", 1)
	if err := os.WriteFile(configPath, []byte(text), 0o600); err != nil {
		t.Fatalf("write mTLS config: %v", err)
	}
	return configPath
}
