package kprofile

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/toml"
)

type profileDocument struct {
	name    string
	path    string
	profile Snapshot
	present map[string]bool
}

// CompileFile parses and validates one knowledge-profile TOML file.
func CompileFile(path string) (*Snapshot, error) {
	document, err := compileFile(path)
	if err != nil {
		return nil, err
	}
	return cloneSnapshot(&document.profile), nil
}

// Compile parses and validates one knowledge-profile TOML document.
func Compile(data []byte) (*Snapshot, error) {
	root, err := toml.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("kprofile: %w", err)
	}
	document, err := compileDocument(root, "<input>", "")
	if err != nil {
		return nil, err
	}
	return cloneSnapshot(&document.profile), nil
}

func compileFile(path string) (*profileDocument, error) {
	root, err := toml.ParseFile(path)
	if err != nil {
		return nil, fmt.Errorf("kprofile: %w", err)
	}
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return compileDocument(root, path, name)
}

func compileDocument(root map[string]any, path, name string) (*profileDocument, error) {
	allowedRoot := stringSet(
		"schema_version", "profile_id", "profile_version", "profile_kind", "description",
		"visibility", "mapping", "status_mapping", "timeline", "liveness", "credit", "defaults", "compatibility",
	)
	if err := rejectUnknownKeys(root, allowedRoot, "root"); err != nil {
		return nil, profileError(path, err)
	}

	schemaVersion, err := requiredString(root, "schema_version")
	if err != nil {
		return nil, profileError(path, err)
	}
	profileID, err := requiredString(root, "profile_id")
	if err != nil {
		return nil, profileError(path, err)
	}
	profileVersion, err := requiredString(root, "profile_version")
	if err != nil {
		return nil, profileError(path, err)
	}
	profileKind, err := requiredString(root, "profile_kind")
	if err != nil {
		return nil, profileError(path, err)
	}
	description, err := requiredString(root, "description")
	if err != nil {
		return nil, profileError(path, err)
	}
	if err := validateDocumentIdentity(schemaVersion, profileID, profileVersion, profileKind, description); err != nil {
		return nil, profileError(path, err)
	}

	profile := Snapshot{
		SchemaVersion:  schemaVersion,
		ProfileID:      profileID,
		ProfileVersion: profileVersion,
	}
	present := make(map[string]bool)

	if raw, exists := root["visibility"]; exists {
		table, err := requiredTable(raw, "visibility")
		if err != nil {
			return nil, profileError(path, err)
		}
		if err := rejectUnknownKeys(table, stringSet("hide", "protect"), "visibility"); err != nil {
			return nil, profileError(path, err)
		}
		if profile.HiddenFields, err = optionalStringSlice(table, "hide"); err != nil {
			return nil, profileError(path, fmt.Errorf("visibility.%w", err))
		}
		if profile.ProtectedFields, err = optionalStringSlice(table, "protect"); err != nil {
			return nil, profileError(path, fmt.Errorf("visibility.%w", err))
		}
		present["visibility"] = true
	}

	if raw, exists := root["mapping"]; exists {
		table, err := requiredTable(raw, "mapping")
		if err != nil {
			return nil, profileError(path, err)
		}
		if profile.FieldMappings, err = stringMap(table, "mapping"); err != nil {
			return nil, profileError(path, err)
		}
		present["mapping"] = true
	}

	if raw, exists := root["status_mapping"]; exists {
		table, err := requiredTable(raw, "status_mapping")
		if err != nil {
			return nil, profileError(path, err)
		}
		if profile.StatusMapping, err = stringMap(table, "status_mapping"); err != nil {
			return nil, profileError(path, err)
		}
		present["status_mapping"] = true
	}

	if raw, exists := root["timeline"]; exists {
		table, err := requiredTable(raw, "timeline")
		if err != nil {
			return nil, profileError(path, err)
		}
		if err := rejectUnknownKeys(table, stringSet(
			"enabled", "use_for_credit", "entity_key", "distance_source", "event_types", "coverage_field", "distance_bands",
		), "timeline"); err != nil {
			return nil, profileError(path, err)
		}
		timeline, err := parseTimeline(table)
		if err != nil {
			return nil, profileError(path, fmt.Errorf("timeline.%w", err))
		}
		profile.Timeline = timeline
		present["timeline"] = true
	}

	if raw, exists := root["liveness"]; exists {
		table, err := requiredTable(raw, "liveness")
		if err != nil {
			return nil, profileError(path, err)
		}
		if err := rejectUnknownKeys(table, stringSet("rule_version", "priority", "stable_requires_human", "rules"), "liveness"); err != nil {
			return nil, profileError(path, err)
		}
		liveness, err := parseLiveness(table)
		if err != nil {
			return nil, profileError(path, fmt.Errorf("liveness.%w", err))
		}
		profile.Liveness = liveness
		present["liveness"] = true
	}

	if raw, exists := root["credit"]; exists {
		table, err := requiredTable(raw, "credit")
		if err != nil {
			return nil, profileError(path, err)
		}
		if err := rejectUnknownKeys(table, stringSet(
			"formula", "fresh_source", "auth_source", "scope_source", "anchor_source", "conflict_source",
		), "credit"); err != nil {
			return nil, profileError(path, err)
		}
		credit, err := parseCredit(table)
		if err != nil {
			return nil, profileError(path, fmt.Errorf("credit.%w", err))
		}
		profile.Credit = credit
		present["credit"] = true
	}

	if raw, exists := root["defaults"]; exists {
		table, err := requiredTable(raw, "defaults")
		if err != nil {
			return nil, profileError(path, err)
		}
		if err := rejectUnknownKeys(table, stringSet("missing_coverage", "unknown_fresh"), "defaults"); err != nil {
			return nil, profileError(path, err)
		}
		defaults, err := parseDefaults(table)
		if err != nil {
			return nil, profileError(path, fmt.Errorf("defaults.%w", err))
		}
		profile.Defaults = defaults
		present["defaults"] = true
	}

	if raw, exists := root["compatibility"]; exists {
		table, err := requiredTable(raw, "compatibility")
		if err != nil {
			return nil, profileError(path, err)
		}
		if err := rejectUnknownKeys(table, stringSet("legacy_sync"), "compatibility"); err != nil {
			return nil, profileError(path, err)
		}
		value, exists := table["legacy_sync"]
		if !exists {
			return nil, profileError(path, fmt.Errorf("compatibility.legacy_sync is required"))
		}
		legacySync, ok := value.(bool)
		if !ok {
			return nil, profileError(path, fmt.Errorf("compatibility.legacy_sync must be a boolean"))
		}
		profile.Compatibility.LegacySync = legacySync
		present["compatibility"] = true
	}

	if err := validateSnapshot(&profile, present); err != nil {
		return nil, profileError(path, err)
	}
	hash, err := ConfigHash(&profile)
	if err != nil {
		return nil, profileError(path, err)
	}
	profile.ConfigHash = hash
	return &profileDocument{name: name, path: path, profile: profile, present: present}, nil
}

func parseTimeline(table map[string]any) (TimelineConfig, error) {
	var timeline TimelineConfig
	var err error
	if timeline.Enabled, err = optionalBool(table, "enabled"); err != nil {
		return timeline, err
	}
	if timeline.UseForCredit, err = optionalBool(table, "use_for_credit"); err != nil {
		return timeline, err
	}
	if timeline.EntityKey, err = optionalStringSlice(table, "entity_key"); err != nil {
		return timeline, fmt.Errorf("entity_key: %w", err)
	}
	if timeline.DistanceSource, err = optionalString(table, "distance_source"); err != nil {
		return timeline, fmt.Errorf("distance_source: %w", err)
	}
	if timeline.EventTypes, err = optionalStringSlice(table, "event_types"); err != nil {
		return timeline, fmt.Errorf("event_types: %w", err)
	}
	if timeline.CoverageField, err = optionalString(table, "coverage_field"); err != nil {
		return timeline, fmt.Errorf("coverage_field: %w", err)
	}
	if raw, exists := table["distance_bands"]; exists {
		items, ok := raw.([]any)
		if !ok {
			return timeline, fmt.Errorf("distance_bands must be an array of tables")
		}
		timeline.DistanceBands = make([]DistanceBand, 0, len(items))
		for index, item := range items {
			bandMap, ok := item.(map[string]any)
			if !ok {
				return timeline, fmt.Errorf("distance_bands[%d] must be a table", index)
			}
			if err := rejectUnknownKeys(bandMap, stringSet("max", "multiplier"), fmt.Sprintf("distance_bands[%d]", index)); err != nil {
				return timeline, err
			}
			maxValue, exists := bandMap["max"]
			if !exists {
				return timeline, fmt.Errorf("distance_bands[%d].max is required", index)
			}
			multiplierValue, exists := bandMap["multiplier"]
			if !exists {
				return timeline, fmt.Errorf("distance_bands[%d].multiplier is required", index)
			}
			max, err := integerValue(maxValue)
			if err != nil {
				return timeline, fmt.Errorf("distance_bands[%d].max: %w", index, err)
			}
			multiplier, err := numberValue(multiplierValue)
			if err != nil {
				return timeline, fmt.Errorf("distance_bands[%d].multiplier: %w", index, err)
			}
			timeline.DistanceBands = append(timeline.DistanceBands, DistanceBand{Max: max, Multiplier: multiplier})
		}
	}
	return timeline, nil
}

func parseLiveness(table map[string]any) (LivenessConfig, error) {
	var liveness LivenessConfig
	var err error
	if liveness.RuleVersion, err = optionalString(table, "rule_version"); err != nil {
		return liveness, fmt.Errorf("rule_version: %w", err)
	}
	if liveness.Priority, err = optionalStringSlice(table, "priority"); err != nil {
		return liveness, fmt.Errorf("priority: %w", err)
	}
	if liveness.StableRequiresHuman, err = optionalBool(table, "stable_requires_human"); err != nil {
		return liveness, fmt.Errorf("stable_requires_human: %w", err)
	}
	if raw, exists := table["rules"]; exists {
		rules, ok := raw.(map[string]any)
		if !ok {
			return liveness, fmt.Errorf("rules must be a table")
		}
		if liveness.Rules, err = stringMap(rules, "rules"); err != nil {
			return liveness, err
		}
	}
	return liveness, nil
}

func parseCredit(table map[string]any) (CreditBindings, error) {
	var credit CreditBindings
	var err error
	if credit.Formula, err = optionalString(table, "formula"); err != nil {
		return credit, fmt.Errorf("formula: %w", err)
	}
	if credit.FreshSource, err = optionalString(table, "fresh_source"); err != nil {
		return credit, fmt.Errorf("fresh_source: %w", err)
	}
	if credit.AuthSource, err = optionalString(table, "auth_source"); err != nil {
		return credit, fmt.Errorf("auth_source: %w", err)
	}
	if credit.ScopeSource, err = optionalString(table, "scope_source"); err != nil {
		return credit, fmt.Errorf("scope_source: %w", err)
	}
	if credit.AnchorSource, err = optionalString(table, "anchor_source"); err != nil {
		return credit, fmt.Errorf("anchor_source: %w", err)
	}
	if credit.ConflictSource, err = optionalString(table, "conflict_source"); err != nil {
		return credit, fmt.Errorf("conflict_source: %w", err)
	}
	return credit, nil
}

func parseDefaults(table map[string]any) (Defaults, error) {
	var defaults Defaults
	var err error
	if defaults.MissingCoverage, err = optionalString(table, "missing_coverage"); err != nil {
		return defaults, fmt.Errorf("missing_coverage: %w", err)
	}
	if raw, exists := table["unknown_fresh"]; exists {
		defaults.UnknownFresh, err = numberValue(raw)
		if err != nil {
			return defaults, fmt.Errorf("unknown_fresh: %w", err)
		}
	}
	return defaults, nil
}

func rejectUnknownKeys(table map[string]any, allowed map[string]bool, path string) error {
	for key := range table {
		if !allowed[key] {
			return fmt.Errorf("unknown %s key %q", path, key)
		}
	}
	return nil
}

func requiredString(table map[string]any, key string) (string, error) {
	raw, exists := table[key]
	if !exists {
		return "", fmt.Errorf("%s is required", key)
	}
	value, ok := raw.(string)
	if !ok || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%s must be a non-empty string", key)
	}
	return value, nil
}

func optionalString(table map[string]any, key string) (string, error) {
	raw, exists := table[key]
	if !exists {
		return "", nil
	}
	value, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", key)
	}
	return value, nil
}

func optionalBool(table map[string]any, key string) (bool, error) {
	raw, exists := table[key]
	if !exists {
		return false, nil
	}
	value, ok := raw.(bool)
	if !ok {
		return false, fmt.Errorf("%s must be a boolean", key)
	}
	return value, nil
}

func optionalStringSlice(table map[string]any, key string) ([]string, error) {
	raw, exists := table[key]
	if !exists {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an array of strings", key)
	}
	result := make([]string, len(items))
	for index, item := range items {
		value, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s must be an array of strings", key)
		}
		result[index] = value
	}
	return result, nil
}

func stringMap(table map[string]any, path string) (map[string]string, error) {
	result := make(map[string]string, len(table))
	for key, raw := range table {
		value, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("%s.%s must be a string", path, key)
		}
		result[key] = value
	}
	return result, nil
}

func requiredTable(raw any, path string) (map[string]any, error) {
	table, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a table", path)
	}
	return table, nil
}

func integerValue(raw any) (int, error) {
	number, ok := raw.(int64)
	if !ok || int64(int(number)) != number {
		return 0, fmt.Errorf("must be an integer")
	}
	return int(number), nil
}

func numberValue(raw any) (float64, error) {
	switch number := raw.(type) {
	case float64:
		return number, nil
	case int64:
		return float64(number), nil
	default:
		return 0, fmt.Errorf("must be a number")
	}
}

func stringSet(values ...string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	return set
}

func profileError(path string, err error) error {
	if path == "" {
		return fmt.Errorf("kprofile: %w", err)
	}
	return fmt.Errorf("kprofile: %s: %w", path, err)
}
