// Command qaq-worker runs the asynchronous fact writer and snapshot publisher.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/embed"
	"github.com/Yorha9e/qaq-arch/internal/ingest"
	"github.com/Yorha9e/qaq-arch/internal/metricssample"
	"github.com/Yorha9e/qaq-arch/internal/observability"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"github.com/Yorha9e/qaq-arch/internal/worker"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

const workerIdentity = "qaq-worker"

func main() {
	configPath := flag.String("config", "deploy/config.example.toml", "path to TOML configuration")
	flag.Parse()
	if err := run(*configPath); err != nil {
		slog.Error("qaq-worker stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run(configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	telemetry, err := observability.New(observability.Config{
		OTelEndpoint:   cfg.Observability.OTelEndpoint,
		OTelTimeoutMS:  cfg.Observability.OTelTimeoutMS,
		TraceJSONL:     cfg.Observability.TraceJSONL,
		ServiceName:    "qaq-worker",
		ServiceVersion: observability.BuildVersion(),
		Environment:    cfg.Deployment.Environment,
	})
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := telemetry.Shutdown(ctx); err != nil {
			telemetry.Logger().Error("telemetry_shutdown", "error", err.Error())
		}
	}()
	logger := telemetry.Logger()

	db, err := store.OpenRW(cfg.Storage.Path, cfg.Storage.BusyTimeoutMS)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if err := db.Migrate(context.Background()); err != nil {
		return fmt.Errorf("migrate store: %w", err)
	}

	embedder := newEmbedder(cfg.Embedding)
	clientOptions, err := transport.NewClientOptions(transport.GRPCConfig{
		Environment: cfg.Deployment.Environment,
		AuthMode:    cfg.Auth.Mode,
		Endpoint:    cfg.Services.Qaqd.IndexTarget,
		CAFile:      cfg.TLS.CAFile,
		CertFile:    cfg.TLS.QaqWorkerCertFile,
		KeyFile:     cfg.TLS.QaqWorkerKeyFile,
		ServerName:  cfg.TLS.ServerName,
		DevWarning:  cfg.Auth.DevWarning,
	}, transport.TraceContextUnaryClientInterceptor(), workerIdentityInterceptor(), transport.ErrorUnaryClientInterceptor())
	if err != nil {
		return fmt.Errorf("configure index client: %w", err)
	}
	indexConn, err := grpc.NewClient(cfg.Services.Qaqd.IndexTarget, clientOptions...)
	if err != nil {
		return fmt.Errorf("create index client: %w", err)
	}
	defer func() { _ = indexConn.Close() }()

	service, err := worker.NewService(
		db,
		nil,
		ingest.NewService(db, embedder, ""),
		indexv1.NewIndexServiceClient(indexConn),
		cfg.Snapshot.Root,
		embedder.Model(),
		embedder.Dimension(),
	)
	if err != nil {
		return err
	}
	service.ConfigureTelemetry(telemetry)
	if err := service.ConfigureUploads(cfg.Upload.Root, time.Duration(cfg.Upload.SessionTTLSeconds)*time.Second); err != nil {
		return fmt.Errorf("configure uploads: %w", err)
	}
	if err := service.ConfigureRuntime(
		cfg.Worker.MaxAttempts,
		time.Duration(cfg.Worker.LeaseSeconds)*time.Second,
		time.Duration(cfg.Worker.RetryBaseMS)*time.Millisecond,
		time.Duration(cfg.Worker.RetryMaxMS)*time.Millisecond,
	); err != nil {
		return fmt.Errorf("configure worker runtime: %w", err)
	}

	grpcListener, err := net.Listen("tcp", cfg.Services.QaqWorker.Listen)
	if err != nil {
		return fmt.Errorf("listen gRPC: %w", err)
	}
	defer func() { _ = grpcListener.Close() }()
	serverOptions, err := transport.NewServerOptions(transport.GRPCConfig{
		Environment: cfg.Deployment.Environment,
		AuthMode:    cfg.Auth.Mode,
		Endpoint:    cfg.Services.QaqWorker.Listen,
		CAFile:      cfg.TLS.CAFile,
		CertFile:    cfg.TLS.QaqWorkerCertFile,
		KeyFile:     cfg.TLS.QaqWorkerKeyFile,
		ServerName:  cfg.TLS.ServerName,
		DevWarning:  cfg.Auth.DevWarning,
	}, transport.UnaryServerTelemetryInterceptor(telemetry), transport.UnaryServerInterceptor(transport.IdentityConfig{
		Environment: cfg.Deployment.Environment,
		AuthMode:    cfg.Auth.Mode,
	}))
	if err != nil {
		return fmt.Errorf("configure gRPC server: %w", err)
	}
	grpcServer := grpc.NewServer(serverOptions...)
	workerv1.RegisterWorkerCommandServer(grpcServer, service)
	defer grpcServer.Stop()

	adminAddress, err := cfg.Services.QaqWorker.AdminListenAddress()
	if err != nil {
		return fmt.Errorf("configure admin listener: %w", err)
	}
	adminServer, err := observability.NewAdminServer(adminAddress, telemetry, cfg.Observability.PprofEnabled)
	if err != nil {
		return fmt.Errorf("configure admin server: %w", err)
	}
	adminListener, err := net.Listen("tcp", adminServer.Addr)
	if err != nil {
		return fmt.Errorf("listen admin HTTP: %w", err)
	}
	defer func() { _ = adminListener.Close() }()
	defer adminServer.Close()

	loopCtx, cancelLoop := context.WithCancel(context.Background())
	defer cancelLoop()
	samplerCtx, cancelSampler := context.WithCancel(loopCtx)
	defer cancelSampler()
	var usageReporter embed.UsageReporter
	if reporter, ok := embedder.(embed.UsageReporter); ok {
		usageReporter = reporter
	}
	go metricssample.Run(samplerCtx, telemetry, metricssample.Config{
		DatabasePath:  cfg.Storage.Path,
		SnapshotRoot:  cfg.Snapshot.Root,
		UploadRoot:    cfg.Upload.Root,
		JobStore:      store.NewJobStore(db),
		UsageReporter: usageReporter,
	})
	loopDone := make(chan error, 1)
	go func() {
		loopDone <- service.Run(loopCtx, workerIdentity, cfg.Worker.Concurrency)
	}()

	grpcErrors := make(chan error, 1)
	go func() { grpcErrors <- grpcServer.Serve(grpcListener) }()
	adminErrors := make(chan error, 1)
	go func() { adminErrors <- adminServer.Serve(adminListener) }()

	logger.Info("qaq-worker started",
		"grpc_listen", cfg.Services.QaqWorker.Listen,
		"admin_listen", adminAddress,
		"concurrency", cfg.Worker.Concurrency,
	)
	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	var runErr error
	loopDoneChannel := (<-chan error)(loopDone)
	select {
	case <-signalCtx.Done():
	case err := <-grpcErrors:
		if err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			runErr = fmt.Errorf("serve gRPC: %w", err)
		}
	case err := <-adminErrors:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			runErr = fmt.Errorf("serve admin HTTP: %w", err)
		}
	case err := <-loopDoneChannel:
		loopDoneChannel = nil
		if err != nil {
			runErr = fmt.Errorf("run worker loop: %w", err)
		}
	}
	cancelSampler()

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	grpcStopped := make(chan struct{})
	go func() {
		grpcServer.GracefulStop()
		close(grpcStopped)
	}()
	select {
	case <-grpcStopped:
	case <-shutdownCtx.Done():
		grpcServer.Stop()
	}
	if err := adminServer.Shutdown(shutdownCtx); err != nil {
		runErr = errors.Join(runErr, fmt.Errorf("shutdown admin HTTP: %w", err))
	}

	cancelLoop()
	if loopDoneChannel != nil {
		select {
		case err := <-loopDoneChannel:
			if err != nil {
				runErr = errors.Join(runErr, fmt.Errorf("stop worker loop: %w", err))
			}
		case <-shutdownCtx.Done():
			runErr = errors.Join(runErr, errors.New("worker loop shutdown timed out"))
		}
	}
	return runErr
}

func newEmbedder(cfg config.EmbeddingConfig) embed.Embedder {
	if cfg.Model == "deterministic-dev" {
		return embed.NewDeterministic(cfg.Model, cfg.Dimension)
	}
	apiKey := os.Getenv("QAQ_EMBEDDING_API_KEY")
	if apiKey == "" {
		apiKey = os.Getenv("OPENAI_API_KEY")
	}
	return embed.NewOpenAI(cfg.BaseURL, cfg.Model, apiKey, cfg.Dimension, time.Duration(cfg.TimeoutMS)*time.Millisecond)
}

func workerIdentityInterceptor() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		md, _ := metadata.FromOutgoingContext(ctx)
		md = md.Copy()
		md.Set(transport.ServiceIdentityMetadata, workerIdentity)
		return invoker(metadata.NewOutgoingContext(ctx, md), method, req, reply, cc, opts...)
	}
}
