package observability

import (
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"strings"
	"time"
)

// NewAdminServer builds the loopback admin server without opening a listener.
// The caller owns the listener and the server lifecycle.
func NewAdminServer(addr string, telemetry *Telemetry, pprofEnabled bool) (*http.Server, error) {
	if err := validateAdminAddress(addr); err != nil {
		return nil, err
	}
	return newAdminServer(addr, telemetry.AdminHandler(pprofEnabled)), nil
}

// NewAdminServerWithHandler builds a loopback admin server with the supplied
// handler. It shares NewAdminServer's address validation and transport timeouts.
func NewAdminServerWithHandler(addr string, handler http.Handler) (*http.Server, error) {
	if err := validateAdminAddress(addr); err != nil {
		return nil, err
	}
	if handler == nil {
		return nil, fmt.Errorf("observability: admin handler is required")
	}
	return newAdminServer(addr, handler), nil
}

func validateAdminAddress(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("observability: invalid admin listen address %q: %w", addr, err)
	}
	ip := net.ParseIP(host)
	if !strings.EqualFold(strings.TrimSpace(host), "localhost") && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("observability: admin listen address must use a loopback host")
	}
	return nil
}

func newAdminServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
}

// AdminHandler returns the admin mux. Callers must bind it to a loopback-only
// listener; pprof endpoints are registered only when explicitly enabled.
func (t *Telemetry) AdminHandler(pprofEnabled bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", t.HealthHandler)
	mux.HandleFunc("/readyz", t.ReadyHandler)
	mux.Handle("/metrics", t.MetricsHandler())
	if pprofEnabled {
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	}
	return mux
}
