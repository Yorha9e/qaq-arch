package transport

import (
	"bytes"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/config"
	"google.golang.org/grpc"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
)

func TestInsecureDevOptionsRequireDevAndLoopback(t *testing.T) {
	var warning bytes.Buffer
	valid := GRPCConfig{
		Environment:   "dev",
		AuthMode:      AuthModeInsecureDev,
		Endpoint:      "127.0.0.1:0",
		WarningWriter: &warning,
	}
	if _, err := NewServerOptions(valid); err != nil {
		t.Fatalf("loopback dev server options rejected: %v", err)
	}
	if _, err := NewClientOptions(valid); err != nil {
		t.Fatalf("loopback dev client options rejected: %v", err)
	}
	if got := strings.Count(warning.String(), "WARNING:"); got != 2 {
		t.Fatalf("explicit warning count = %d, want 2: %q", got, warning.String())
	}
	if !strings.Contains(warning.String(), AuthModeInsecureDev) {
		t.Fatalf("warning does not name insecure_dev: %q", warning.String())
	}

	for _, endpoint := range []string{"0.0.0.0:0", "192.0.2.10:8080", "example.com:8080"} {
		config := valid
		config.Endpoint = endpoint
		if _, err := NewServerOptions(config); err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Errorf("server options for %q error = %v, want loopback rejection", endpoint, err)
		}
		if _, err := NewClientOptions(config); err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Errorf("client options for %q error = %v, want loopback rejection", endpoint, err)
		}
	}

	for _, environment := range []string{"staging", "production"} {
		config := valid
		config.Environment = environment
		if _, err := NewServerOptions(config); err == nil {
			t.Errorf("%s insecure_dev server options were accepted", environment)
		}
		if _, err := NewClientOptions(config); err == nil {
			t.Errorf("%s insecure_dev client options were accepted", environment)
		}
	}
}

func TestCertificateModesFailClosedWithoutCertificates(t *testing.T) {
	for _, mode := range []string{AuthModeMTLS, AuthModeLocalCert} {
		config := GRPCConfig{Environment: "dev", AuthMode: mode, Endpoint: "127.0.0.1:0"}
		if _, err := NewServerOptions(config); err == nil {
			t.Errorf("%s server options accepted without certificates", mode)
		}
		if _, err := NewClientOptions(config); err == nil {
			t.Errorf("%s client options accepted without certificates", mode)
		}
	}
}

func TestGRPCConfigFromConfigSelectsServiceCertificate(t *testing.T) {
	deployment := &config.Config{
		Deployment: config.DeploymentConfig{Environment: "dev"},
		Auth:       config.AuthConfig{Mode: AuthModeLocalCert, DevWarning: "local only"},
		TLS: config.TLSConfig{
			CAFile:            "ca.pem",
			QaqdCertFile:      "qaqd.pem",
			QaqdKeyFile:       "qaqd.key",
			QaqWorkerCertFile: "worker.pem",
			QaqWorkerKeyFile:  "worker.key",
			QaqIndexCertFile:  "index.pem",
			QaqIndexKeyFile:   "index.key",
			ServerName:        "qaq.local",
		},
	}
	got, err := GRPCConfigFromConfig(deployment, ServiceQAQWorker, "127.0.0.1:8081")
	if err != nil {
		t.Fatal(err)
	}
	if got.CertFile != "worker.pem" || got.KeyFile != "worker.key" || got.CAFile != "ca.pem" || got.ServerName != "qaq.local" {
		t.Fatalf("unexpected projected config: %+v", got)
	}
	if got.Environment != "dev" || got.AuthMode != AuthModeLocalCert || got.Endpoint != "127.0.0.1:8081" {
		t.Fatalf("deployment fields were not projected: %+v", got)
	}
	if _, err := GRPCConfigFromConfig(deployment, "unknown", "127.0.0.1:0"); err == nil {
		t.Fatal("unknown service was accepted")
	}
}

func TestGRPCMessageLimitsAllowMessagesOverDefaultFourMiB(t *testing.T) {
	config := GRPCConfig{
		Environment:   "dev",
		AuthMode:      AuthModeInsecureDev,
		Endpoint:      "127.0.0.1:0",
		WarningWriter: io.Discard,
	}
	serverOptions, err := NewServerOptions(config)
	if err != nil {
		t.Fatalf("NewServerOptions: %v", err)
	}
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(serverOptions...)
	indexv1.RegisterIndexServiceServer(server, largeMessageIndexServer{})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	t.Cleanup(func() { _ = listener.Close() })

	clientOptions, err := NewClientOptions(config)
	if err != nil {
		t.Fatalf("NewClientOptions: %v", err)
	}
	clientOptions = append(clientOptions, grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return listener.DialContext(ctx)
	}))
	conn, err := grpc.NewClient("passthrough:///bufnet", clientOptions...)
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	// The echo crosses both directions, proving the server receive/send and
	// client send/receive limits all accept messages above gRPC's 4 MiB default.
	payload := strings.Repeat("x", 5<<20)
	request := &indexv1.SearchRequest{QueryText: payload}
	if size := proto.Size(request); size <= 4<<20 || size >= 32<<20 {
		t.Fatalf("request size = %d, want >4 MiB and <32 MiB", size)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	response, err := indexv1.NewIndexServiceClient(conn).Search(ctx, request)
	if err != nil {
		t.Fatalf("large Search RPC: %v", err)
	}
	if size := proto.Size(response); size <= 4<<20 || size >= 32<<20 {
		t.Fatalf("response size = %d, want >4 MiB and <32 MiB", size)
	}
	if response.GetSchemaVersion() != payload {
		t.Fatal("large response payload was not echoed intact")
	}
}

type largeMessageIndexServer struct {
	indexv1.UnimplementedIndexServiceServer
}

func (largeMessageIndexServer) Search(_ context.Context, request *indexv1.SearchRequest) (*indexv1.SearchResponse, error) {
	return &indexv1.SearchResponse{SchemaVersion: request.GetQueryText()}, nil
}
