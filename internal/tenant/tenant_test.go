package tenant_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/tenant"
)

func TestInternalKeepsV1ContentHash(t *testing.T) {
	scope, projectID, path, section, text := "project:p1", "p1", "doc.md", "s", "body"
	key := strings.Join([]string{scope, projectID, path, section, strconv.Itoa(0), text}, "\x1f")
	sum := sha256.Sum256([]byte(key))
	want := hex.EncodeToString(sum[:])
	if got := tenant.ContentHash(tenant.InternalTenantID, scope, projectID, path, section, 0, text); got != want {
		t.Fatalf("internal hash = %s, want v1 %s", got, want)
	}
}

func TestNonInternalUsesTenantAwareV2(t *testing.T) {
	args := []any{"project:p1", "p1", "doc.md", "s", 0, "body"}
	hashFor := func(tenantID string) string {
		return tenant.ContentHash(tenantID, args[0].(string), args[1].(string), args[2].(string), args[3].(string), args[4].(int), args[5].(string))
	}
	a := hashFor("tenant-a")
	b := hashFor("tenant-b")
	if a == b {
		t.Fatal("different tenants produced the same content hash")
	}
	if tenant.EntryID(a) == tenant.EntryID(b) || tenant.ChunkID(tenant.EntryID(a)) == tenant.ChunkID(tenant.EntryID(b)) {
		t.Fatal("different tenants produced colliding entry/chunk IDs")
	}
	if hashFor("tenant-a") != a {
		t.Fatal("v2 hash is not deterministic")
	}
}
