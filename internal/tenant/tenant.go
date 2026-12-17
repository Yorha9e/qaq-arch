// Package tenant defines tenant identity and stable ID rules.
package tenant

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// InternalTenantID is the stable tenant name for the legacy single-tenant corpus.
const InternalTenantID = "internal"

// ContentHash returns the legacy v1 hash for internal and a tenant-aware v2 hash otherwise.
func ContentHash(tenantID, scope, projectID, path, section string, blockIdx int, text string) string {
	parts := []string{scope, projectID, path, section, strconv.Itoa(blockIdx), text}
	if tenantID != "" && tenantID != InternalTenantID {
		parts = append([]string{tenantID}, parts...)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x1f")))
	return hex.EncodeToString(sum[:])
}

// EntryID derives the stable entry ID from a content hash.
func EntryID(contentHash string) string {
	if len(contentHash) > 24 {
		return "e_" + contentHash[:24]
	}
	return "e_" + contentHash
}

// ChunkID derives the stable chunk ID from an entry ID.
func ChunkID(entryID string) string {
	if strings.HasPrefix(entryID, "e_") {
		return "c_" + strings.TrimPrefix(entryID, "e_")
	}
	return "c_" + entryID
}
