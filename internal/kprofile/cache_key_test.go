package kprofile

import (
	"encoding/hex"
	"testing"
)

func TestCacheKeyIsStableAndCoversEveryIdentityField(t *testing.T) {
	fields := []string{
		"policy-1",
		"policy-v1",
		"policy-config-1",
		"engineering_v1",
		"profile-v1",
		"profile-config-1",
	}
	key := CacheKey(fields[0], fields[1], fields[2], fields[3], fields[4], fields[5])
	const wantLength = 64
	if len(key) != wantLength {
		t.Fatalf("cache key length = %d, want %d", len(key), wantLength)
	}
	if _, err := hex.DecodeString(key); err != nil {
		t.Fatalf("cache key is not hexadecimal: %v", err)
	}
	if repeated := CacheKey(fields[0], fields[1], fields[2], fields[3], fields[4], fields[5]); repeated != key {
		t.Fatalf("cache key is unstable: %q != %q", repeated, key)
	}

	seen := map[string]bool{key: true}
	for index := range fields {
		changed := append([]string(nil), fields...)
		changed[index] += "-changed"
		changedKey := CacheKey(changed[0], changed[1], changed[2], changed[3], changed[4], changed[5])
		if seen[changedKey] {
			t.Fatalf("changing identity field %d did not change cache key", index)
		}
		seen[changedKey] = true
	}
}
