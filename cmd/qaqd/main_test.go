package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestComposeAdminHandlerRoutesAdminAndTelemetrySeparately(t *testing.T) {
	telemetryHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Handler", "telemetry")
		w.WriteHeader(http.StatusNoContent)
	})
	adminHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Handler", "admin")
		w.WriteHeader(http.StatusAccepted)
	})
	handler := composeAdminHandler(telemetryHandler, adminHandler)

	for _, path := range []string{"/v1/admin/knowledge-profile", "/v1/admin/jobs/job-1/retry"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusAccepted || recorder.Header().Get("X-Handler") != "admin" {
			t.Fatalf("admin path %s status=%d handler=%q", path, recorder.Code, recorder.Header().Get("X-Handler"))
		}
	}
	for _, path := range []string{"/healthz", "/readyz", "/metrics", "/debug/pprof/"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusNoContent || recorder.Header().Get("X-Handler") != "telemetry" {
			t.Fatalf("telemetry path %s status=%d handler=%q", path, recorder.Code, recorder.Header().Get("X-Handler"))
		}
	}
}
