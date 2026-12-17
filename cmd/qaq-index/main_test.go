package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/observability"
)

func TestConfiguredAdminListenAddress(t *testing.T) {
	service := config.ServiceConfig{Listen: "127.0.0.1:8082"}
	got, err := service.AdminListenAddress()
	if err != nil {
		t.Fatal(err)
	}
	if got != "127.0.0.1:9082" {
		t.Fatalf("admin address = %q, want 127.0.0.1:9082", got)
	}
	service.AdminListen = "127.0.0.1:19082"
	got, err = service.AdminListenAddress()
	if err != nil || got != service.AdminListen {
		t.Fatalf("explicit admin address = %q, %v", got, err)
	}
	if _, err := (config.ServiceConfig{Listen: "127.0.0.1:65000"}).AdminListenAddress(); err == nil {
		t.Fatal("overflowing admin port was accepted")
	}
	if _, err := (config.ServiceConfig{Listen: "invalid"}).AdminListenAddress(); err == nil {
		t.Fatal("invalid listen address was accepted")
	}
}

func TestLoadActiveSnapshotsWaitsForWorkerMigration(t *testing.T) {
	telemetry, err := observability.New(observability.Config{
		TraceJSONL:  filepath.Join(t.TempDir(), "traces.jsonl"),
		ServiceName: "qaq-index-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = telemetry.Shutdown(ctx)
	})
	deployment := &config.Config{Storage: config.StorageConfig{
		Path:          filepath.Join(t.TempDir(), "missing.db"),
		BusyTimeoutMS: 100,
	}}
	_, err = loadActiveSnapshotsWithRetry(context.Background(), deployment, telemetry, 20*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "schema v8") {
		t.Fatalf("loadActiveSnapshotsWithRetry error = %v", err)
	}
}

func TestAdminHandlerRoutes(t *testing.T) {
	telemetry, err := observability.New(observability.Config{
		TraceJSONL:  filepath.Join(t.TempDir(), "traces.jsonl"),
		ServiceName: "qaq-index",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := telemetry.Shutdown(ctx); err != nil {
			t.Errorf("shutdown telemetry: %v", err)
		}
	})

	handler := telemetry.AdminHandler(false)
	for _, path := range []string{"/healthz", "/readyz", "/metrics"} {
		t.Run(path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
			}
		})
	}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("pprof disabled status = %d, want 404", recorder.Code)
	}
	recorder = httptest.NewRecorder()
	telemetry.AdminHandler(true).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("pprof enabled status = %d, want 200", recorder.Code)
	}
}
