package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/config"
)

func TestParseArgsAdminTokenEnvironmentAndOverride(t *testing.T) {
	t.Setenv("QAQ_ADMIN_TOKEN", "env-admin-secret")
	options, _, err := parseArgs([]string{"knowledge-profile", "list"})
	if err != nil {
		t.Fatalf("parseArgs() error: %v", err)
	}
	if options.adminToken != "env-admin-secret" {
		t.Fatal("admin token did not default to QAQ_ADMIN_TOKEN")
	}

	options, _, err = parseArgs([]string{"--admin-token", "flag-admin-secret", "knowledge-profile", "list"})
	if err != nil {
		t.Fatalf("parseArgs() override error: %v", err)
	}
	if options.adminToken != "flag-admin-secret" {
		t.Fatal("--admin-token did not override QAQ_ADMIN_TOKEN")
	}
}

func TestResolveAdminURL(t *testing.T) {
	deployment := &config.Config{Services: config.ServicesConfig{Qaqd: config.ServiceConfig{
		Listen:      "127.0.0.1:18080",
		AdminListen: "127.0.0.1:19080",
	}}}
	tests := []struct {
		name     string
		override string
		want     string
	}{
		{name: "configured listener", want: "http://127.0.0.1:19080"},
		{name: "override", override: "https://admin.example.test/base/", want: "https://admin.example.test/base"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveAdminURL(test.override, deployment)
			if err != nil {
				t.Fatalf("resolveAdminURL() error: %v", err)
			}
			if got != test.want {
				t.Fatalf("resolveAdminURL() = %q, want %q", got, test.want)
			}
		})
	}

	deployment.Services.Qaqd.AdminListen = ""
	got, err := resolveAdminURL("", deployment)
	if err != nil {
		t.Fatalf("resolveAdminURL() derived error: %v", err)
	}
	if got != "http://127.0.0.1:19080" {
		t.Fatalf("derived admin URL = %q", got)
	}

	const secret = "url-secret-token"
	for _, invalid := range []string{
		"http://user:" + secret + "@admin.example.test",
		"http://admin.example.test?token=" + secret,
		"http://admin.example.test",
	} {
		if _, err := resolveAdminURL(invalid, deployment); err == nil || strings.Contains(err.Error(), secret) {
			t.Fatal("invalid admin URL was accepted or leaked secret text")
		}
	}
}

func TestAdminHTTPClientDoesNotFollowRedirects(t *testing.T) {
	const token = "redirect-secret-token"
	var redirectedCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		redirectedCalls.Add(1)
		if request.Header.Get("Authorization") != "" {
			t.Error("redirect target received Authorization")
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()

	redirect := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer "+token {
			t.Error("admin request did not carry the bearer token")
		}
		if request.Header.Get("Accept") != "application/json" || request.Header.Get("Content-Type") != "application/json" {
			t.Error("admin request did not request JSON")
		}
		http.Redirect(writer, request, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()

	client, err := newAdminHTTPClient(globalOptions{adminURL: redirect.URL, adminToken: token, timeout: time.Second}, nil)
	if err != nil {
		t.Fatalf("newAdminHTTPClient() error: %v", err)
	}
	var response json.RawMessage
	if err := client.doJSON(context.Background(), http.MethodGet, "/v1/admin/knowledge-profile", nil, &response); err == nil {
		t.Fatal("admin client followed a redirect")
	}
	if redirectedCalls.Load() != 0 {
		t.Fatal("admin client forwarded the redirected request")
	}
}

func TestAdminHTTPClientDecodesAndRedactsAuthoritativeErrors(t *testing.T) {
	const token = "error-secret-token"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(writer).Encode(apierr.HTTPEnvelope{
			SchemaVersion: schemaVersion,
			Error: &apierr.Error{
				Code:    apierr.CodeConflict,
				Message: "conflict for " + token,
				Details: map[string]any{"nested": []any{map[string]any{"token": token}}},
			},
		})
	}))
	defer server.Close()

	client, err := newAdminHTTPClient(globalOptions{adminURL: server.URL, adminToken: token, timeout: time.Second}, nil)
	if err != nil {
		t.Fatalf("newAdminHTTPClient() error: %v", err)
	}
	var response json.RawMessage
	err = client.doJSON(context.Background(), http.MethodPost, "/v1/admin/knowledge-profile/reload", map[string]string{"schema_version": schemaVersion}, &response)
	var apiError *apierr.Error
	if !errors.As(err, &apiError) || apiError.Code != apierr.CodeConflict {
		t.Fatalf("admin error = %v, want authoritative conflict", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatal("admin error leaked the bearer token")
	}
	details, err := json.Marshal(apiError.Details)
	if err != nil {
		t.Fatalf("marshal error details: %v", err)
	}
	if strings.Contains(string(details), token) {
		t.Fatal("admin error details leaked the bearer token")
	}
}

func TestAdminHTTPClientMapsMalformedErrorsWithoutBodyText(t *testing.T) {
	const token = "malformed-secret-token"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusServiceUnavailable)
		_, _ = writer.Write([]byte("upstream failed with " + token))
	}))
	defer server.Close()

	client, err := newAdminHTTPClient(globalOptions{adminURL: server.URL, adminToken: token, timeout: time.Second}, nil)
	if err != nil {
		t.Fatalf("newAdminHTTPClient() error: %v", err)
	}
	var response json.RawMessage
	err = client.doJSON(context.Background(), http.MethodGet, "/v1/admin/knowledge-profile", nil, &response)
	var apiError *apierr.Error
	if !errors.As(err, &apiError) || apiError.Code != apierr.CodeInternal {
		t.Fatalf("admin error = %v, want internal mapping", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatal("malformed admin error leaked the bearer token")
	}
}

func TestAdminHTTPClientUsesCommandTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		<-request.Context().Done()
	}))
	defer server.Close()

	client, err := newAdminHTTPClient(globalOptions{adminURL: server.URL, timeout: 25 * time.Millisecond}, nil)
	if err != nil {
		t.Fatalf("newAdminHTTPClient() error: %v", err)
	}
	var response json.RawMessage
	err = client.doJSON(context.Background(), http.MethodGet, "/v1/admin/knowledge-profile", nil, &response)
	var apiError *apierr.Error
	if !errors.As(err, &apiError) || apiError.Code != apierr.CodeRequestTimeout {
		t.Fatalf("admin timeout error = %v, want request_timeout", err)
	}
}
