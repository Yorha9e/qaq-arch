// Package identity implements the static Bearer identity and authorization
// predicates shared by qaq services.
package identity

import (
	"context"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
)

// Claims is the authenticated identity used by authorization predicates.
type Claims struct {
	Subject     string
	TenantID    string
	Projects    []string
	Orgs        []string
	Scopes      []string
	GlobalWrite bool
	AllAccess   bool
}

// CanSee reports whether the identity can read a scope. Global data is visible
// to every authenticated identity, matching the legacy server semantics.
func (c Claims) CanSee(scope, projectID string) bool {
	if c.AllAccess {
		return true
	}
	switch {
	case scope == "" || scope == "global":
		return true
	case strings.HasPrefix(scope, "project:"):
		return contains(c.Projects, strings.TrimPrefix(scope, "project:"))
	case strings.HasPrefix(scope, "org:"):
		return contains(c.Orgs, strings.TrimPrefix(scope, "org:"))
	default:
		return projectID == "" || contains(c.Projects, projectID)
	}
}

// CanWriteScope reports whether the identity can write a scope. Writing global
// data always requires an explicit grant.
func (c Claims) CanWriteScope(scope, projectID string) bool {
	if c.AllAccess {
		return true
	}
	if scope == "" || scope == "global" {
		return c.GlobalWrite
	}
	return c.CanSee(scope, projectID)
}

// CanWriteAnyScope is the legacy scope-less feedback write gate.
func (c Claims) CanWriteAnyScope() bool {
	if c.AllAccess || c.GlobalWrite {
		return true
	}
	return len(c.Projects) > 0 || len(c.Orgs) > 0
}

// CanSeeAnyScope reports whether the identity can see at least one governed
// project or organization scope.
func (c Claims) CanSeeAnyScope() bool {
	if c.AllAccess || c.GlobalWrite {
		return true
	}
	return len(c.Projects) > 0 || len(c.Orgs) > 0
}

// HasScope reports whether the identity has scope. AllAccess is the internal
// unrestricted identity and therefore satisfies every scope check.
func (c Claims) HasScope(scope string) bool {
	return c.AllAccess || contains(c.Scopes, scope)
}

// Token maps a static Bearer token to its claims.
type Token struct {
	Token  string
	Claims Claims
}

// Authenticator authenticates a Bearer token.
type Authenticator interface {
	Authenticate(ctx context.Context, token string) (Claims, error)
}

// StaticAuthenticator is an immutable in-memory token index.
type StaticAuthenticator struct {
	byToken map[string]Claims
}

// NewStaticAuthenticator builds a static authenticator. Later duplicate tokens
// replace earlier entries, matching map assignment semantics.
func NewStaticAuthenticator(tokens []Token) *StaticAuthenticator {
	authenticator := &StaticAuthenticator{byToken: make(map[string]Claims, len(tokens))}
	for _, token := range tokens {
		if token.Token == "" {
			continue
		}
		authenticator.byToken[token.Token] = cloneClaims(token.Claims)
	}
	return authenticator
}

// Authenticate returns 401 for both missing and unknown tokens.
func (a *StaticAuthenticator) Authenticate(ctx context.Context, token string) (Claims, error) {
	if token == "" {
		return Claims{}, apierr.New(apierr.CodeUnauthorized, "缺少 Authorization: Bearer <token>")
	}
	if a == nil {
		return Claims{}, apierr.New(apierr.CodeUnauthorized, "token 无效")
	}
	claims, ok := a.byToken[token]
	if !ok {
		return Claims{}, apierr.New(apierr.CodeUnauthorized, "token 无效")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return Claims{}, err
		}
	}
	return cloneClaims(claims), nil
}

// ParseBearer parses the legacy case-sensitive "Bearer <token>" header.
func ParseBearer(header string) (string, bool) {
	if !strings.HasPrefix(header, "Bearer ") {
		return "", false
	}
	token := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	if token == "" {
		return "", false
	}
	return token, true
}

// ServiceClaims constructs claims for an authenticated service identity.
func ServiceClaims(serviceName, tenantID string, scopes ...string) Claims {
	return Claims{
		Subject:  serviceName,
		TenantID: tenantID,
		Scopes:   append([]string(nil), scopes...),
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func cloneClaims(claims Claims) Claims {
	claims.Projects = append([]string(nil), claims.Projects...)
	claims.Orgs = append([]string(nil), claims.Orgs...)
	claims.Scopes = append([]string(nil), claims.Scopes...)
	return claims
}
