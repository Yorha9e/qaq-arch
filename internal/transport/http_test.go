package transport

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/identity"
)

func TestHTTPMiddlewareInjectsRequestTraceAndClaims(t *testing.T) {
	authenticator := identity.NewStaticAuthenticator([]identity.Token{{
		Token:  "secret",
		Claims: identity.Claims{Subject: "user-1", TenantID: "tenant-1", Projects: []string{"p1"}},
	}})
	var sawClaims bool
	handler := NewHTTPMiddleware(authenticator, slog.New(slog.NewTextHandler(io.Discard, nil)))(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if got := RequestIDFromContext(request.Context()); got != "req-1" {
			t.Fatalf("request ID = %q", got)
		}
		if got := TraceIDFromContext(request.Context()); got != "0123456789abcdef0123456789abcdef" {
			t.Fatalf("trace ID = %q", got)
		}
		claims, ok := ClaimsFromContext(request.Context())
		if !ok || claims.Subject != "user-1" || claims.TenantID != "tenant-1" || !claims.CanSee("project:p1", "p1") {
			t.Fatalf("claims = %+v, %v", claims, ok)
		}
		sawClaims = true
		writer.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequest(http.MethodGet, "/v1/search", nil)
	request.Header.Set("Authorization", "Bearer secret")
	request.Header.Set(RequestIDHeader, "req-1")
	request.Header.Set("traceparent", "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent || !sawClaims {
		t.Fatalf("status=%d claims=%v", recorder.Code, sawClaims)
	}
	if recorder.Header().Get(RequestIDHeader) != "req-1" || recorder.Header().Get(TraceIDHeader) != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("response correlation headers = %+v", recorder.Header())
	}
}

func TestHTTPMiddlewareGeneratesCorrelationIDs(t *testing.T) {
	authenticator := identity.NewStaticAuthenticator([]identity.Token{{Token: "secret", Claims: identity.Claims{Subject: "user"}}})
	handler := NewHTTPMiddleware(authenticator, nil)(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if RequestIDFromContext(request.Context()) == "" || TraceIDFromContext(request.Context()) == "" {
			t.Fatal("correlation IDs were not generated")
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Authorization", "Bearer secret")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent || recorder.Header().Get(RequestIDHeader) == "" || recorder.Header().Get(TraceIDHeader) == "" {
		t.Fatalf("generated response = %d %+v", recorder.Code, recorder.Header())
	}
}

func TestBearerMiddlewareRejectsMissingAndUnknownTokens(t *testing.T) {
	authenticator := identity.NewStaticAuthenticator([]identity.Token{{Token: "secret", Claims: identity.Claims{Subject: "user"}}})
	handler := NewHTTPMiddleware(authenticator, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("handler was called without valid Bearer credentials")
	}))
	for _, authorization := range []string{"", "Bearer unknown", "Basic secret"} {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Header.Set("Authorization", authorization)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("Authorization %q status = %d", authorization, recorder.Code)
		}
		var envelope apierr.HTTPEnvelope
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.Error.Code != apierr.CodeUnauthorized || envelope.Error.RequestID == "" {
			t.Fatalf("Authorization %q envelope = %+v", authorization, envelope)
		}
	}
}

func TestRecoveryMiddlewareReturnsInternalEnvelope(t *testing.T) {
	authenticator := identity.NewStaticAuthenticator([]identity.Token{{Token: "secret", Claims: identity.Claims{Subject: "user"}}})
	handler := NewHTTPMiddleware(authenticator, slog.New(slog.NewTextHandler(io.Discard, nil)))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("sensitive panic detail")
	}))
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Authorization", "Bearer secret")
	request.Header.Set(RequestIDHeader, "req-panic")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", recorder.Code)
	}
	if strings.Contains(recorder.Body.String(), "sensitive panic detail") {
		t.Fatalf("panic detail leaked to client: %s", recorder.Body.String())
	}
	var envelope apierr.HTTPEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error.Code != apierr.CodeInternal || envelope.Error.RequestID != "req-panic" {
		t.Fatalf("unexpected recovery envelope: %+v", envelope)
	}
}

func TestClaimsContextReturnsCopy(t *testing.T) {
	claims := identity.Claims{Subject: "user", Projects: []string{"p1"}}
	ctx := WithClaims(context.Background(), claims)
	claims.Projects[0] = "mutated"
	got, ok := ClaimsFromContext(ctx)
	if !ok || got.Projects[0] != "p1" {
		t.Fatalf("context claims were mutated: %+v", got)
	}
	got.Projects[0] = "changed-again"
	again, _ := ClaimsFromContext(ctx)
	if again.Projects[0] != "p1" {
		t.Fatalf("ClaimsFromContext leaked mutable state: %+v", again)
	}
}
