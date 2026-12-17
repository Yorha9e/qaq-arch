package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/index"
	"github.com/Yorha9e/qaq-arch/internal/indexserver"
	"github.com/Yorha9e/qaq-arch/internal/metricssample"
	"github.com/Yorha9e/qaq-arch/internal/observability"
	"github.com/Yorha9e/qaq-arch/internal/store"
	"github.com/Yorha9e/qaq-arch/internal/transport"
	"google.golang.org/grpc"
)

func main() {
	configPath := flag.String("config", "deploy/config.example.toml", "path to TOML configuration")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *configPath); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "qaq-index: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, configPath string) error {
	deployment, err := config.Load(configPath)
	if err != nil {
		return err
	}
	telemetry, err := observability.New(observability.Config{
		OTelEndpoint:   deployment.Observability.OTelEndpoint,
		OTelTimeoutMS:  deployment.Observability.OTelTimeoutMS,
		TraceJSONL:     deployment.Observability.TraceJSONL,
		ServiceName:    "qaq-index",
		ServiceVersion: observability.BuildVersion(),
		Environment:    deployment.Deployment.Environment,
	})
	if err != nil {
		return fmt.Errorf("initialize telemetry: %w", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := telemetry.Shutdown(shutdownCtx); err != nil {
			telemetry.Logger().Error("telemetry_shutdown", "error", err.Error())
		}
	}()

	if err := os.MkdirAll(deployment.Snapshot.Root, 0o700); err != nil {
		return fmt.Errorf("create snapshot root: %w", err)
	}
	backend := index.NewMemoryBackend()
	service, err := indexserver.New(indexserver.Config{
		SnapshotRoot: deployment.Snapshot.Root,
		Telemetry:    telemetry,
	}, backend)
	if err != nil {
		return fmt.Errorf("initialize index service: %w", err)
	}
	activeSnapshots, err := loadActiveSnapshotsWithRetry(ctx, deployment, telemetry, 30*time.Second)
	if err != nil {
		return fmt.Errorf("load active snapshots: %w", err)
	}
	manifests := make([]index.SnapshotManifest, 0, len(activeSnapshots))
	for _, manifest := range activeSnapshots {
		manifests = append(manifests, index.SnapshotManifest{
			TenantID:       manifest.TenantID,
			IndexVersion:   manifest.IndexVersion,
			FactSeq:        manifest.FactSeq,
			SchemaVersion:  manifest.SchemaVersion,
			Checksum:       manifest.Checksum,
			ArtifactURI:    manifest.ArtifactURI,
			CreatedAt:      manifest.CreatedAt,
			EmbeddingModel: manifest.EmbeddingModel,
			Dimension:      manifest.Dimension,
		})
	}
	if err := service.RestoreActiveSnapshots(ctx, manifests); err != nil {
		return fmt.Errorf("restore active snapshots: %w", err)
	}

	transportConfig, err := transport.GRPCConfigFromConfig(deployment, transport.ServiceQAQIndex, deployment.Services.QaqIndex.Listen)
	if err != nil {
		return fmt.Errorf("configure index transport: %w", err)
	}
	serverOptions, err := transport.NewServerOptions(
		transportConfig,
		transport.UnaryServerTelemetryInterceptor(telemetry),
		transport.UnaryServerInterceptor(transport.IdentityConfig{
			Environment: deployment.Deployment.Environment,
			AuthMode:    deployment.Auth.Mode,
		}),
	)
	if err != nil {
		return fmt.Errorf("configure index gRPC server: %w", err)
	}
	grpcServer := grpc.NewServer(serverOptions...)
	indexv1.RegisterIndexServiceServer(grpcServer, service)

	grpcListener, err := net.Listen("tcp", deployment.Services.QaqIndex.Listen)
	if err != nil {
		return fmt.Errorf("listen gRPC: %w", err)
	}
	defer grpcListener.Close()

	adminAddress, err := deployment.Services.QaqIndex.AdminListenAddress()
	if err != nil {
		return fmt.Errorf("configure admin listener: %w", err)
	}
	adminServer, err := observability.NewAdminServer(adminAddress, telemetry, deployment.Observability.PprofEnabled)
	if err != nil {
		return fmt.Errorf("configure admin server: %w", err)
	}
	adminListener, err := net.Listen("tcp", adminServer.Addr)
	if err != nil {
		return fmt.Errorf("listen admin HTTP: %w", err)
	}
	defer adminListener.Close()
	defer adminServer.Close()

	samplerCtx, cancelSampler := context.WithCancel(ctx)
	defer cancelSampler()
	go metricssample.Run(samplerCtx, telemetry, metricssample.Config{
		SnapshotRoot: deployment.Snapshot.Root,
	})

	serveErrors := make(chan error, 2)
	go func() {
		serveErrors <- grpcServer.Serve(grpcListener)
	}()
	go func() {
		serveErrors <- adminServer.Serve(adminListener)
	}()

	logger := telemetry.Logger()
	logger.Info("qaq-index started", "grpc_address", grpcListener.Addr().String(), "admin_address", adminListener.Addr().String())

	var serveErr error
	select {
	case <-ctx.Done():
	case err := <-serveErrors:
		if !expectedServerStop(err) {
			serveErr = err
		}
	}
	cancelSampler()
	logger.Info("qaq-index shutting down")

	grpcStopped := make(chan struct{})
	go func() {
		grpcServer.GracefulStop()
		close(grpcStopped)
	}()
	select {
	case <-grpcStopped:
	case <-time.After(10 * time.Second):
		grpcServer.Stop()
		<-grpcStopped
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := adminServer.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return errors.Join(serveErr, fmt.Errorf("shutdown admin HTTP: %w", err))
	}
	return serveErr
}

func loadActiveSnapshotsWithRetry(ctx context.Context, deployment *config.Config, telemetry *observability.Telemetry, timeout time.Duration) ([]store.SnapshotManifest, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		database, err := store.OpenRO(deployment.Storage.Path, deployment.Storage.BusyTimeoutMS)
		if err == nil {
			var schemaVersion int
			versionErr := database.RO().GetContext(ctx, &schemaVersion, `PRAGMA user_version`)
			if versionErr == nil && schemaVersion < 8 {
				lastErr = fmt.Errorf("fact store schema version = %d, want 8", schemaVersion)
			} else if versionErr != nil {
				lastErr = versionErr
			} else {
				manifests, listErr := store.ListActiveSnapshots(ctx, database)
				closeErr := database.Close()
				if listErr == nil && closeErr == nil {
					return manifests, nil
				}
				if listErr != nil {
					return nil, listErr
				}
				lastErr = closeErr
			}
			if closeErr := database.Close(); closeErr != nil && lastErr == nil {
				lastErr = closeErr
			}
		} else {
			lastErr = err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("qaq-worker must create and migrate the fact store to schema v8 before qaq-index starts: %w", lastErr)
		}
		telemetry.Logger().Warn("waiting for fact store active snapshot recovery", "error", lastErr.Error())
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func expectedServerStop(err error) bool {
	return errors.Is(err, grpc.ErrServerStopped) || errors.Is(err, http.ErrServerClosed)
}
