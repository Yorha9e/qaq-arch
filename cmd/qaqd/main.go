// Command qaqd runs the QAQ HTTP gateway.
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
	"github.com/Yorha9e/qaq-arch/internal/identity"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
	"github.com/Yorha9e/qaq-arch/internal/metricssample"
	"github.com/Yorha9e/qaq-arch/internal/observability"
	"github.com/Yorha9e/qaq-arch/internal/policy"
	"github.com/Yorha9e/qaq-arch/internal/qaqd"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc"
)

func main() {
	if err := run(); err != nil {
		slog.Error("qaqd exited", "error", err)
		os.Exit(1)
	}
}

func run() (runErr error) {
	configPath := flag.String("config", "deploy/config.example.toml", "path to deployment TOML")
	flag.Parse()

	deployment, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	configContent, err := os.ReadFile(*configPath)
	if err != nil {
		return fmt.Errorf("qaqd: read deployment config: %w", err)
	}
	tokensJSON := os.Getenv("QAQ_TOKENS_JSON")
	if tokensJSON == "" {
		return fmt.Errorf("qaqd: QAQ_TOKENS_JSON is required")
	}
	tokens, err := qaqd.ParseTokensJSON([]byte(tokensJSON))
	if err != nil {
		return err
	}

	telemetry, err := observability.New(observability.Config{
		OTelEndpoint:   deployment.Observability.OTelEndpoint,
		OTelTimeoutMS:  deployment.Observability.OTelTimeoutMS,
		TraceJSONL:     deployment.Observability.TraceJSONL,
		ServiceName:    "qaqd",
		ServiceVersion: observability.BuildVersion(),
		Environment:    deployment.Deployment.Environment,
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

	database, err := store.OpenRO(deployment.Storage.Path, deployment.Storage.BusyTimeoutMS)
	if err != nil {
		return fmt.Errorf("qaqd: open read-only fact store: %w", err)
	}
	defer func() { runErr = errors.Join(runErr, database.Close()) }()

	policyLoader, err := policy.NewLoader(policy.LoaderConfig{
		Dir:             deployment.Policy.ProfileDir,
		DefaultProfile:  deployment.Policy.DefaultProfile,
		TenantProfiles:  deployment.Policy.TenantProfiles,
		ProjectProfiles: deployment.Policy.ProjectProfiles,
	})
	if err != nil {
		return fmt.Errorf("qaqd: load policy: %w", err)
	}
	profileLoader, err := kprofile.NewFileProvider(kprofile.FileConfig{
		Dir:             deployment.KnowledgeProfile.ProfileDir,
		DefaultProfile:  deployment.KnowledgeProfile.DefaultProfile,
		TenantProfiles:  deployment.KnowledgeProfile.TenantProfiles,
		ProjectProfiles: deployment.KnowledgeProfile.ProjectProfiles,
	})
	if err != nil {
		return fmt.Errorf("qaqd: load knowledge profiles: %w", err)
	}

	var embedder embed.Embedder
	if deployment.Deployment.Environment == "dev" {
		embedder = embed.NewDeterministic(deployment.Embedding.Model, deployment.Embedding.Dimension)
		telemetry.Logger().Info("using deterministic development embedder", "model", embedder.Model(), "dimension", embedder.Dimension())
	} else {
		embedder = embed.NewOpenAI(
			deployment.Embedding.BaseURL,
			deployment.Embedding.Model,
			os.Getenv("QAQ_EMBEDDING_API_KEY"),
			deployment.Embedding.Dimension,
			time.Duration(deployment.Embedding.TimeoutMS)*time.Millisecond,
		)
	}

	workerConn, err := dial(deployment, deployment.Services.Qaqd.WorkerTarget)
	if err != nil {
		return fmt.Errorf("qaqd: dial worker: %w", err)
	}
	defer func() { runErr = errors.Join(runErr, workerConn.Close()) }()
	indexConn, err := dial(deployment, deployment.Services.Qaqd.IndexTarget)
	if err != nil {
		return fmt.Errorf("qaqd: dial index: %w", err)
	}
	defer func() { runErr = errors.Join(runErr, indexConn.Close()) }()

	server, err := qaqd.New(qaqd.Config{
		Authenticator:     identity.NewStaticAuthenticator(tokens),
		Policy:            policyLoader,
		Profile:           profileLoader,
		ProfileDir:        deployment.KnowledgeProfile.ProfileDir,
		DefaultProfileID:  deployment.KnowledgeProfile.DefaultProfile,
		Migration:         deployment.Migration,
		Embedder:          embedder,
		Index:             indexv1.NewIndexServiceClient(indexConn),
		Worker:            workerv1.NewWorkerCommandClient(workerConn),
		Facts:             database,
		Telemetry:         telemetry,
		Logger:            telemetry.Logger(),
		Deployment:        deployment,
		ConfigPath:        *configPath,
		ConfigContent:     configContent,
		DisableLegacySync: !deployment.LegacySync.Enabled,
	})
	if err != nil {
		return fmt.Errorf("qaqd: build HTTP server: %w", err)
	}
	if signals := migrationReloadSignals(); len(signals) > 0 {
		reload := make(chan os.Signal, 1)
		signal.Notify(reload, signals...)
		defer signal.Stop(reload)
		go func() {
			for range reload {
				if err := server.ReloadConfigFromDisk(context.Background()); err != nil {
					telemetry.Logger().Error("deployment config reload failed", "error", err)
				} else {
					telemetry.Logger().Info("deployment config reloaded")
				}
			}
		}()
	}

	httpServer := &http.Server{
		Addr:              deployment.Services.Qaqd.Listen,
		Handler:           server.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	listener, err := net.Listen("tcp", httpServer.Addr)
	if err != nil {
		return fmt.Errorf("qaqd: listen: %w", err)
	}
	defer func() { _ = listener.Close() }()

	adminAddress, err := deployment.Services.Qaqd.AdminListenAddress()
	if err != nil {
		return fmt.Errorf("qaqd: configure admin listener: %w", err)
	}
	adminHandler := composeAdminHandler(
		telemetry.AdminHandler(deployment.Observability.PprofEnabled),
		server.AdminHandler(),
	)
	adminServer, err := observability.NewAdminServerWithHandler(adminAddress, adminHandler)
	if err != nil {
		return fmt.Errorf("qaqd: configure admin server: %w", err)
	}
	adminListener, err := net.Listen("tcp", adminServer.Addr)
	if err != nil {
		return fmt.Errorf("qaqd: listen admin: %w", err)
	}
	defer func() { _ = adminListener.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	samplerCtx, cancelSampler := context.WithCancel(ctx)
	defer cancelSampler()
	var usageReporter embed.UsageReporter
	if reporter, ok := embedder.(embed.UsageReporter); ok {
		usageReporter = reporter
	}
	go metricssample.Run(samplerCtx, telemetry, metricssample.Config{
		DatabasePath:  deployment.Storage.Path,
		SnapshotRoot:  deployment.Snapshot.Root,
		UploadRoot:    deployment.Upload.Root,
		JobStore:      store.NewJobStore(database),
		UsageReporter: usageReporter,
	})

	serveErrors := make(chan error, 1)
	go func() {
		telemetry.Logger().Info("qaqd listening", "address", listener.Addr().String())
		serveErrors <- httpServer.Serve(listener)
	}()
	adminErrors := make(chan error, 1)
	go func() {
		telemetry.Logger().Info("qaqd admin listening", "address", adminListener.Addr().String())
		adminErrors <- adminServer.Serve(adminListener)
	}()

	select {
	case <-ctx.Done():
		telemetry.Logger().Info("qaqd shutting down")
	case err := <-serveErrors:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			runErr = fmt.Errorf("qaqd: serve: %w", err)
		}
	case err := <-adminErrors:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			runErr = fmt.Errorf("qaqd: serve admin: %w", err)
		}
	}
	cancelSampler()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		runErr = errors.Join(runErr, fmt.Errorf("qaqd: graceful shutdown: %w", err))
	}
	if err := adminServer.Shutdown(shutdownCtx); err != nil {
		runErr = errors.Join(runErr, fmt.Errorf("qaqd: admin graceful shutdown: %w", err))
	}
	return runErr
}

func composeAdminHandler(telemetryHandler, adminHandler http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/v1/admin/", adminHandler)
	mux.Handle("/", telemetryHandler)
	return mux
}

func dial(deployment *config.Config, target string) (*grpc.ClientConn, error) {
	grpcConfig, err := transport.GRPCConfigFromConfig(deployment, transport.ServiceQAQD, target)
	if err != nil {
		return nil, err
	}
	options, err := transport.NewClientOptions(
		grpcConfig,
		qaqd.OutgoingMetadataInterceptor(deployment.Auth.Mode),
		transport.ErrorUnaryClientInterceptor(),
	)
	if err != nil {
		return nil, err
	}
	return grpc.NewClient(target, options...)
}
