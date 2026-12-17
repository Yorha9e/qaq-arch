package transport

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/identity"
	"go.opentelemetry.io/otel/propagation"
)

const (
	// RequestIDHeader is the HTTP request correlation header.
	RequestIDHeader = "X-Request-ID"
	// TraceIDHeader is the HTTP trace correlation header.
	TraceIDHeader = "X-Trace-ID"
)

// Middleware is the standard net/http middleware shape.
type Middleware func(http.Handler) http.Handler

// RequestContextMiddleware ensures every request has request and trace IDs,
// extracts W3C trace context, and echoes correlation IDs in response headers.
func RequestContextMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requestID := strings.TrimSpace(request.Header.Get(RequestIDHeader))
		if !validIdentifier(requestID) {
			requestID = newID()
		}
		traceID := strings.TrimSpace(request.Header.Get(TraceIDHeader))
		if !validIdentifier(traceID) {
			traceID = traceIDFromTraceparent(request.Header.Get("traceparent"))
		}
		if !validIdentifier(traceID) {
			traceID = newID()
		}

		writer.Header().Set(RequestIDHeader, requestID)
		writer.Header().Set(TraceIDHeader, traceID)
		ctx := withRemoteSpanContext(request.Context(), propagation.HeaderCarrier(request.Header))
		ctx = WithRequestID(ctx, requestID)
		ctx = WithTraceID(ctx, traceID)
		next.ServeHTTP(writer, request.WithContext(ctx))
	})
}

// BearerAuthMiddleware authenticates a Bearer token and injects its claims.
// Missing and invalid credentials fail closed with the authoritative 401 body.
func BearerAuthMiddleware(authenticator identity.Authenticator) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			requestID := RequestIDFromContext(request.Context())
			token, ok := identity.ParseBearer(request.Header.Get("Authorization"))
			if !ok || authenticator == nil {
				apierr.WriteHTTP(writer, requestID, apierr.New(apierr.CodeUnauthorized, "missing or invalid Authorization: Bearer <token>"))
				return
			}
			claims, err := authenticator.Authenticate(request.Context(), token)
			if err != nil {
				apierr.WriteHTTP(writer, requestID, err)
				return
			}
			if strings.TrimSpace(claims.Subject) == "" {
				apierr.WriteHTTP(writer, requestID, apierr.New(apierr.CodeUnauthorized, "authenticated identity has no subject"))
				return
			}
			ctx := WithClaims(request.Context(), claims)
			next.ServeHTTP(writer, request.WithContext(ctx))
		})
	}
}

// RecoveryMiddleware converts panics into the authoritative 500 envelope. The
// panic value and stack are logged, never returned to the client.
func RecoveryMiddleware(logger *slog.Logger) Middleware {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			defer func() {
				recovered := recover()
				if recovered == nil {
					return
				}
				if recovered == http.ErrAbortHandler {
					panic(recovered)
				}
				requestID := RequestIDFromContext(request.Context())
				logger.Error("http handler panic",
					"request_id", requestID,
					"trace_id", TraceIDFromContext(request.Context()),
					"panic", fmt.Sprint(recovered),
					"stack", string(debug.Stack()),
				)
				apierr.WriteHTTP(writer, requestID, apierr.New(apierr.CodeInternal, "internal server error"))
			}()
			next.ServeHTTP(writer, request)
		})
	}
}

// NewHTTPMiddleware returns the canonical middleware stack: request
// correlation is outermost, followed by panic recovery and Bearer auth.
func NewHTTPMiddleware(authenticator identity.Authenticator, logger *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return RequestContextMiddleware(RecoveryMiddleware(logger)(BearerAuthMiddleware(authenticator)(next)))
	}
}
