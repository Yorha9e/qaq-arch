// Package transport contains the HTTP and gRPC transport adapters shared by
// qaq services.
package transport

import (
	"context"

	"github.com/Yorha9e/qaq-arch/internal/identity"
)

type contextKey uint8

const (
	requestIDContextKey contextKey = iota
	traceIDContextKey
	claimsContextKey
	serviceIdentityContextKey
)

// WithRequestID returns a context carrying the authoritative request ID.
func WithRequestID(ctx context.Context, requestID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, requestIDContextKey, requestID)
}

// RequestIDFromContext returns the request ID stored in ctx.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	requestID, _ := ctx.Value(requestIDContextKey).(string)
	return requestID
}

// WithTraceID returns a context carrying the authoritative trace ID.
func WithTraceID(ctx context.Context, traceID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, traceIDContextKey, traceID)
}

// TraceIDFromContext returns the trace ID stored in ctx.
func TraceIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	traceID, _ := ctx.Value(traceIDContextKey).(string)
	return traceID
}

// WithClaims returns a context carrying authenticated claims.
func WithClaims(ctx context.Context, claims identity.Claims) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, claimsContextKey, cloneClaims(claims))
}

// ClaimsFromContext returns a copy of the authenticated claims in ctx.
func ClaimsFromContext(ctx context.Context) (identity.Claims, bool) {
	if ctx == nil {
		return identity.Claims{}, false
	}
	claims, ok := ctx.Value(claimsContextKey).(identity.Claims)
	if !ok {
		return identity.Claims{}, false
	}
	return cloneClaims(claims), true
}

// WithServiceIdentity returns a context carrying the authenticated service
// identity. The value must originate from mTLS or the explicit dev metadata.
func WithServiceIdentity(ctx context.Context, serviceIdentity string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, serviceIdentityContextKey, serviceIdentity)
}

// ServiceIdentityFromContext returns the authenticated service identity in ctx.
func ServiceIdentityFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	serviceIdentity, ok := ctx.Value(serviceIdentityContextKey).(string)
	return serviceIdentity, ok && serviceIdentity != ""
}

func cloneClaims(claims identity.Claims) identity.Claims {
	claims.Projects = append([]string(nil), claims.Projects...)
	claims.Orgs = append([]string(nil), claims.Orgs...)
	claims.Scopes = append([]string(nil), claims.Scopes...)
	return claims
}
