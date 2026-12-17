package observability

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestNewAdminServerConfiguresHandlerWithoutListening(t *testing.T) {
	telemetry, err := New(Config{TraceJSONL: filepath.Join(t.TempDir(), "traces.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := reserved.Addr().String()
	if err := reserved.Close(); err != nil {
		t.Fatal(err)
	}
	server, err := NewAdminServer(address, telemetry, true)
	if err != nil {
		t.Fatalf("NewAdminServer: %v", err)
	}
	if server.Addr != address {
		t.Fatalf("admin address = %q, want %q", server.Addr, address)
	}
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		t.Fatalf("NewAdminServer opened a listener: %v", err)
	}
	_ = listener.Close()
	if server.ReadHeaderTimeout <= 0 || server.ReadTimeout <= 0 || server.WriteTimeout <= 0 || server.IdleTimeout <= 0 {
		t.Fatalf("admin server has unsafe timeouts: %+v", server)
	}
	recorder := httptest.NewRecorder()
	server.Handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("pprof status = %d, want 200", recorder.Code)
	}
}

func TestNewAdminServerRejectsNonLoopback(t *testing.T) {
	telemetry, err := New(Config{TraceJSONL: filepath.Join(t.TempDir(), "traces.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	for _, address := range []string{"0.0.0.0:19080", "192.0.2.10:19080", "bad-address"} {
		if _, err := NewAdminServer(address, telemetry, false); err == nil {
			t.Fatalf("NewAdminServer accepted %q", address)
		}
	}
}

func TestAdminHandlerPprofDisabledAndEnabled(t *testing.T) {
	telemetry, err := New(Config{TraceJSONL: filepath.Join(t.TempDir(), "traces.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	disabled := telemetry.AdminHandler(false)
	for _, path := range []string{"/healthz", "/readyz", "/metrics"} {
		recorder := httptest.NewRecorder()
		disabled.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("disabled admin %s status = %d", path, recorder.Code)
		}
	}
	recorder := httptest.NewRecorder()
	disabled.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("pprof disabled status = %d, want 404", recorder.Code)
	}

	enabled := telemetry.AdminHandler(true)
	recorder = httptest.NewRecorder()
	enabled.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("pprof enabled status = %d, want 200", recorder.Code)
	}
}

func TestNewAdminServerWithHandlerUsesHandlerAndSharedConstraints(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	server, err := NewAdminServerWithHandler("127.0.0.1:0", handler)
	if err != nil {
		t.Fatalf("NewAdminServerWithHandler: %v", err)
	}
	if server.ReadHeaderTimeout != 5*time.Second || server.ReadTimeout != 10*time.Second || server.WriteTimeout != 60*time.Second || server.IdleTimeout != 30*time.Second {
		t.Fatalf("unexpected admin server timeouts: %+v", server)
	}
	recorder := httptest.NewRecorder()
	server.Handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/custom", nil))
	if recorder.Code != http.StatusTeapot {
		t.Fatalf("custom handler status = %d, want %d", recorder.Code, http.StatusTeapot)
	}
	if _, err := NewAdminServerWithHandler("0.0.0.0:19080", handler); err == nil {
		t.Fatal("NewAdminServerWithHandler accepted a non-loopback address")
	}
	if _, err := NewAdminServerWithHandler("127.0.0.1:0", nil); err == nil {
		t.Fatal("NewAdminServerWithHandler accepted a nil handler")
	}
}
