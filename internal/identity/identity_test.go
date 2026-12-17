package identity

import (
	"context"
	"errors"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
)

func TestAuthorizationPredicates(t *testing.T) {
	claims := Claims{Projects: []string{"p1"}, Orgs: []string{"o1"}, GlobalWrite: true, Scopes: []string{"read"}}
	tests := []struct {
		name string
		got  bool
		want bool
	}{
		{"global read", claims.CanSee("global", ""), true},
		{"project read", claims.CanSee("project:p1", "p1"), true},
		{"other project read", claims.CanSee("project:p2", "p2"), false},
		{"org read", claims.CanSee("org:o1", ""), true},
		{"other org read", claims.CanSee("org:o2", ""), false},
		{"global write", claims.CanWriteScope("global", ""), true},
		{"project write", claims.CanWriteScope("project:p1", "p1"), true},
		{"scope membership", claims.HasScope("read"), true},
		{"missing scope", claims.HasScope("admin"), false},
		{"write any", claims.CanWriteAnyScope(), true},
		{"see any", claims.CanSeeAnyScope(), true},
	}
	for _, test := range tests {
		if test.got != test.want {
			t.Errorf("%s = %v, want %v", test.name, test.got, test.want)
		}
	}

	withoutGlobal := Claims{Projects: []string{"p1"}}
	if withoutGlobal.CanWriteScope("global", "") {
		t.Fatal("global write was allowed without an explicit grant")
	}
	if withoutGlobal.CanWriteScope("", "p1") {
		t.Fatal("empty scope must retain legacy global-write semantics")
	}
	if !(Claims{AllAccess: true}).CanWriteScope("global", "") {
		t.Fatal("AllAccess must bypass the global-write gate")
	}
}

func TestParseBearerLegacySemantics(t *testing.T) {
	tests := []struct {
		header string
		token  string
		ok     bool
	}{
		{"Bearer abc", "abc", true},
		{"Bearer   abc  ", "abc", true},
		{"bearer abc", "", false},
		{"Bearer\tabc", "", false},
		{"Bearer ", "", false},
		{"", "", false},
	}
	for _, test := range tests {
		token, ok := ParseBearer(test.header)
		if token != test.token || ok != test.ok {
			t.Errorf("ParseBearer(%q) = %q, %v; want %q, %v", test.header, token, ok, test.token, test.ok)
		}
	}
}

func TestStaticAuthenticator(t *testing.T) {
	authenticator := NewStaticAuthenticator([]Token{{Token: "secret", Claims: Claims{Subject: "user", Projects: []string{"p1"}}}})
	claims, err := authenticator.Authenticate(context.Background(), "secret")
	if err != nil || claims.Subject != "user" {
		t.Fatalf("Authenticate() = %+v, %v", claims, err)
	}
	claims.Projects[0] = "mutated"
	again, err := authenticator.Authenticate(context.Background(), "secret")
	if err != nil || again.Projects[0] != "p1" {
		t.Fatal("authenticator leaked mutable claims")
	}

	for _, token := range []string{"", "unknown"} {
		_, err := authenticator.Authenticate(context.Background(), token)
		var apiErr *apierr.Error
		if !errors.As(err, &apiErr) || apiErr.Code != apierr.CodeUnauthorized {
			t.Fatalf("token %q error = %v, want unauthorized", token, err)
		}
	}
}

func TestServiceClaims(t *testing.T) {
	claims := ServiceClaims("qaq-worker", "internal", "jobs:write")
	if claims.Subject != "qaq-worker" || claims.TenantID != "internal" || !claims.HasScope("jobs:write") {
		t.Fatalf("unexpected service claims: %+v", claims)
	}
	if claims.AllAccess || claims.GlobalWrite {
		t.Fatal("service claims must not imply unrestricted access")
	}
}
