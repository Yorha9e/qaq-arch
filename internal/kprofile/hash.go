package kprofile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

type cacheKeyIdentity struct {
	PolicyID          string `json:"policy_id"`
	PolicyVersion     string `json:"policy_version"`
	PolicyConfigHash  string `json:"policy_config_hash"`
	ProfileID         string `json:"profile_id"`
	ProfileVersion    string `json:"profile_version"`
	ProfileConfigHash string `json:"profile_config_hash"`
}

// CacheKey returns a deterministic cache identity for a policy/profile pair.
// Both snapshot versions and configuration hashes are included so cached values
// cannot cross either governance boundary.
func CacheKey(policyID, policyVersion, policyConfigHash, profileID, profileVersion, profileConfigHash string) string {
	// A struct containing only strings is always JSON-marshalable.
	encoded, _ := json.Marshal(cacheKeyIdentity{
		PolicyID:          policyID,
		PolicyVersion:     policyVersion,
		PolicyConfigHash:  policyConfigHash,
		ProfileID:         profileID,
		ProfileVersion:    profileVersion,
		ProfileConfigHash: profileConfigHash,
	})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

// ConfigHash returns the stable SHA-256 of the effective profile configuration.
// Description, profile version, tenant, and project are deliberately excluded.
func ConfigHash(snapshot *Snapshot) (string, error) {
	if snapshot == nil {
		return "", fmt.Errorf("kprofile: cannot hash a nil snapshot")
	}
	canonical := map[string]any{
		"schema_version": snapshot.SchemaVersion,
		"profile_id":     snapshot.ProfileID,
		"visibility": map[string]any{
			"visible": nonNilStrings(snapshot.VisibleFields),
			"hide":    nonNilStrings(snapshot.HiddenFields),
			"protect": nonNilStrings(snapshot.ProtectedFields),
		},
		"mapping":        nonNilStringMap(snapshot.FieldMappings),
		"status_mapping": nonNilStringMap(snapshot.StatusMapping),
		"timeline":       canonicalTimeline(snapshot.Timeline),
		"liveness":       canonicalLiveness(snapshot.Liveness),
		"credit":         snapshot.Credit,
		"defaults":       snapshot.Defaults,
		"compatibility":  snapshot.Compatibility,
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("kprofile: canonical JSON: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func configHash(snapshot *Snapshot) (string, error) {
	return ConfigHash(snapshot)
}

func canonicalTimeline(timeline TimelineConfig) TimelineConfig {
	timeline.EntityKey = nonNilStrings(timeline.EntityKey)
	timeline.EventTypes = nonNilStrings(timeline.EventTypes)
	if timeline.DistanceBands == nil {
		timeline.DistanceBands = []DistanceBand{}
	} else {
		bands := timeline.DistanceBands
		timeline.DistanceBands = make([]DistanceBand, len(bands))
		copy(timeline.DistanceBands, bands)
	}
	return timeline
}

func canonicalLiveness(liveness LivenessConfig) LivenessConfig {
	liveness.Priority = nonNilStrings(liveness.Priority)
	liveness.Rules = nonNilStringMap(liveness.Rules)
	return liveness
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	result := make([]string, len(values))
	copy(result, values)
	return result
}

func nonNilStringMap(values map[string]string) map[string]string {
	if values == nil {
		return map[string]string{}
	}
	return cloneStringMap(values)
}

func cloneStringMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	result := make(map[string]string, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}

func cloneStrings(values []string) []string {
	if values == nil {
		return nil
	}
	result := make([]string, len(values))
	copy(result, values)
	return result
}

func cloneSnapshot(snapshot *Snapshot) *Snapshot {
	if snapshot == nil {
		return nil
	}
	result := *snapshot
	result.VisibleFields = cloneStrings(snapshot.VisibleFields)
	result.HiddenFields = cloneStrings(snapshot.HiddenFields)
	result.ProtectedFields = cloneStrings(snapshot.ProtectedFields)
	result.FieldMappings = cloneStringMap(snapshot.FieldMappings)
	result.StatusMapping = cloneStringMap(snapshot.StatusMapping)
	result.Timeline.EntityKey = cloneStrings(snapshot.Timeline.EntityKey)
	result.Timeline.EventTypes = cloneStrings(snapshot.Timeline.EventTypes)
	if snapshot.Timeline.DistanceBands != nil {
		result.Timeline.DistanceBands = make([]DistanceBand, len(snapshot.Timeline.DistanceBands))
		copy(result.Timeline.DistanceBands, snapshot.Timeline.DistanceBands)
	}
	result.Liveness.Priority = cloneStrings(snapshot.Liveness.Priority)
	result.Liveness.Rules = cloneStringMap(snapshot.Liveness.Rules)
	return &result
}
