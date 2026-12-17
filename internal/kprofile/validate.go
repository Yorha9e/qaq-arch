package kprofile

import (
	"fmt"
	"math"
	"strings"
)

var canonicalStatuses = stringSet("active", "pending", "historical", "deprecated")

var livenessStates = []string{
	"not_covered",
	"conflict",
	"stale",
	"suspect",
	"current",
	"stable",
	"unknown",
}

var livenessRules = map[string]string{
	"not_covered": "no_timeline_or_governance_signal",
	"conflict":    "unresolved_current_candidates",
	"stale":       "superseded_or_deprecated_or_historical",
	"suspect":     "proposed_or_pending_or_overdue",
	"current":     "confirmed_and_effective",
	"stable":      "human_confirmed_with_review_evidence",
	"unknown":     "insufficient_evidence",
}

var timelineEventTypes = stringSet(
	"document_updated",
	"meeting_decision",
	"chat_confirmed",
	"approval_recorded",
	"rule_effective",
	"project_status_changed",
	"knowledge_superseded",
	"conflict_opened",
	"knowledge_confirmed_stable",
)

// Validate checks a compiled snapshot. Compilation supplies explicit section
// presence information; callers constructing a snapshot directly get the same
// validation with zero-valued optional sections treated as absent.
func Validate(snapshot *Snapshot) error {
	if snapshot == nil {
		return fmt.Errorf("kprofile: snapshot is nil")
	}
	return validateSnapshot(snapshot, inferPresence(snapshot))
}

func validateDocumentIdentity(schemaVersion, profileID, profileVersion, profileKind, description string) error {
	if schemaVersion != "1" {
		return fmt.Errorf("schema_version must be %q", "1")
	}
	if profileKind != "governance" {
		return fmt.Errorf("profile_kind must be %q", "governance")
	}
	if !validProfileID(profileID) {
		return fmt.Errorf("invalid profile_id %q", profileID)
	}
	if !validProfileVersion(profileVersion) {
		return fmt.Errorf("invalid profile_version %q", profileVersion)
	}
	if strings.TrimSpace(description) == "" {
		return fmt.Errorf("description must be a non-empty string")
	}
	return nil
}

func validateSnapshot(snapshot *Snapshot, present map[string]bool) error {
	if snapshot.SchemaVersion != "1" {
		return fmt.Errorf("schema_version must be %q", "1")
	}
	if !validProfileID(snapshot.ProfileID) {
		return fmt.Errorf("invalid profile_id %q", snapshot.ProfileID)
	}
	if !validProfileVersion(snapshot.ProfileVersion) {
		return fmt.Errorf("invalid profile_version %q", snapshot.ProfileVersion)
	}

	if present["visibility"] {
		if err := validateVisibility(snapshot.VisibleFields, snapshot.HiddenFields, snapshot.ProtectedFields); err != nil {
			return err
		}
	}
	if present["mapping"] {
		if err := validateMappings(snapshot.FieldMappings); err != nil {
			return err
		}
	}
	if present["status_mapping"] {
		if err := validateStatusMapping(snapshot.StatusMapping); err != nil {
			return err
		}
	}
	if present["timeline"] {
		if err := validateTimeline(snapshot.Timeline); err != nil {
			return err
		}
	}
	if present["liveness"] {
		if err := validateLiveness(snapshot.Liveness); err != nil {
			return err
		}
	}
	if present["credit"] {
		if err := validateCredit(snapshot.Credit); err != nil {
			return err
		}
	}
	if present["defaults"] {
		if err := validateDefaults(snapshot.Defaults); err != nil {
			return err
		}
	}
	return nil
}

func validateVisibility(visible, hidden, protected []string) error {
	for _, group := range []struct {
		name   string
		fields []string
	}{
		{name: "visible", fields: visible},
		{name: "hide", fields: hidden},
		{name: "protect", fields: protected},
	} {
		seen := make(map[string]bool, len(group.fields))
		for _, field := range group.fields {
			if !IsCanonicalField(field) {
				return fmt.Errorf("visibility.%s contains unknown canonical field %q", group.name, field)
			}
			if seen[field] {
				return fmt.Errorf("visibility.%s contains duplicate field %q", group.name, field)
			}
			seen[field] = true
		}
	}
	hiddenSet := make(map[string]bool, len(hidden))
	for _, field := range hidden {
		hiddenSet[field] = true
	}
	for _, field := range protected {
		if hiddenSet[field] {
			return fmt.Errorf("visibility field %q cannot be both hidden and protected", field)
		}
	}
	return nil
}

func validateMappings(mappings map[string]string) error {
	targets := make(map[string]string, len(mappings))
	for source, target := range mappings {
		if previous, exists := targets[target]; exists {
			return fmt.Errorf("mapping sources %q and %q target the same field %q", previous, source, target)
		}
		targets[target] = source
		if !validFieldReference(source) {
			return fmt.Errorf("mapping source %q is not a valid field reference", source)
		}
		switch target {
		case "credit", "trust_score", "freshness_score":
			return fmt.Errorf("mapping %q cannot target final score field %q", source, target)
		}
		if source == "recorded_at" && target == "effective_at" {
			return fmt.Errorf("mapping recorded_at to effective_at is forbidden")
		}
		if source == "meeting_date" && target == "confirmed_at" {
			return fmt.Errorf("mapping meeting_date to confirmed_at is forbidden")
		}
		if !IsCanonicalField(target) {
			return fmt.Errorf("mapping %q targets unknown canonical field %q", source, target)
		}
	}
	return nil
}

func validateStatusMapping(mapping map[string]string) error {
	for source, target := range mapping {
		if !validFieldReference(source) {
			return fmt.Errorf("status_mapping source %q is not a valid status identifier", source)
		}
		if !canonicalStatuses[target] {
			return fmt.Errorf("status_mapping %q has invalid canonical status %q", source, target)
		}
	}
	return nil
}

func validateTimeline(timeline TimelineConfig) error {
	if timeline.DistanceSource != "" && timeline.DistanceSource != "git_events" && timeline.DistanceSource != "relevant_events" {
		return fmt.Errorf("timeline.distance_source must be git_events or relevant_events")
	}
	for _, field := range timeline.EntityKey {
		if !IsCanonicalField(field) {
			return fmt.Errorf("timeline.entity_key contains unknown canonical field %q", field)
		}
	}
	for _, eventType := range timeline.EventTypes {
		if !timelineEventTypes[eventType] {
			return fmt.Errorf("timeline.event_types contains unknown event type %q", eventType)
		}
	}
	if timeline.CoverageField != "" && !IsCanonicalField(timeline.CoverageField) {
		return fmt.Errorf("timeline.coverage_field contains unknown canonical field %q", timeline.CoverageField)
	}

	previousMax := -1
	previousMultiplier := 1.0
	for index, band := range timeline.DistanceBands {
		if math.IsNaN(band.Multiplier) || math.IsInf(band.Multiplier, 0) || band.Multiplier < 0 || band.Multiplier > 1 {
			return fmt.Errorf("timeline.distance_bands[%d].multiplier must be between 0 and 1", index)
		}
		if band.Max == -1 {
			if index != len(timeline.DistanceBands)-1 {
				return fmt.Errorf("timeline.distance_bands max=-1 must be the final band")
			}
		} else {
			if band.Max < 0 {
				return fmt.Errorf("timeline.distance_bands[%d].max must be non-negative or -1", index)
			}
			if band.Max > math.MaxInt32 {
				return fmt.Errorf("timeline.distance_bands[%d].max must not exceed %d", index, int64(math.MaxInt32))
			}
			if band.Max <= previousMax {
				return fmt.Errorf("timeline.distance_bands must be strictly ordered and non-overlapping")
			}
			previousMax = band.Max
		}
		if band.Multiplier > previousMultiplier {
			return fmt.Errorf("timeline.distance_bands multipliers must be monotonically non-increasing")
		}
		previousMultiplier = band.Multiplier
	}
	return nil
}

func validateLiveness(liveness LivenessConfig) error {
	if liveness.RuleVersion != "liveness-v1" && liveness.RuleVersion != "business-liveness-v1" {
		return fmt.Errorf("liveness.rule_version must be liveness-v1 or business-liveness-v1")
	}
	if !equalStrings(liveness.Priority, livenessStates) {
		return fmt.Errorf("liveness.priority must contain the seven canonical states in contract order")
	}
	if !liveness.StableRequiresHuman {
		return fmt.Errorf("liveness.stable_requires_human must be true")
	}
	if len(liveness.Rules) != len(livenessRules) {
		return fmt.Errorf("liveness.rules must contain exactly the seven canonical states")
	}
	for state, rule := range livenessRules {
		if got, ok := liveness.Rules[state]; !ok || got != rule {
			return fmt.Errorf("liveness.rules.%s must be %q", state, rule)
		}
	}
	for state := range liveness.Rules {
		if _, ok := livenessRules[state]; !ok {
			return fmt.Errorf("liveness.rules contains unknown state %q", state)
		}
	}
	return nil
}

func validateCredit(credit CreditBindings) error {
	if credit.Formula != "credit-v1" {
		return fmt.Errorf("credit.formula must be credit-v1")
	}
	if credit.FreshSource != "entry_status" && credit.FreshSource != "business_timeline" {
		return fmt.Errorf("credit.fresh_source must be entry_status or business_timeline")
	}
	if credit.AuthSource != "source_type" {
		return fmt.Errorf("credit.auth_source must be source_type")
	}
	if credit.ScopeSource != "project_scope" {
		return fmt.Errorf("credit.scope_source must be project_scope")
	}
	if credit.AnchorSource != "anchor_state" && credit.AnchorSource != "source_precision" {
		return fmt.Errorf("credit.anchor_source must be anchor_state or source_precision")
	}
	if credit.ConflictSource != "relation" {
		return fmt.Errorf("credit.conflict_source must be relation")
	}
	return nil
}

func validateDefaults(defaults Defaults) error {
	if defaults.MissingCoverage != "NOT_COVERED" {
		return fmt.Errorf("defaults.missing_coverage must be NOT_COVERED")
	}
	if math.IsNaN(defaults.UnknownFresh) || math.IsInf(defaults.UnknownFresh, 0) || defaults.UnknownFresh < 0 || defaults.UnknownFresh > 1 {
		return fmt.Errorf("defaults.unknown_fresh must be between 0 and 1")
	}
	return nil
}

func inferPresence(snapshot *Snapshot) map[string]bool {
	return map[string]bool{
		"visibility":     snapshot.VisibleFields != nil || snapshot.HiddenFields != nil || snapshot.ProtectedFields != nil,
		"mapping":        snapshot.FieldMappings != nil,
		"status_mapping": snapshot.StatusMapping != nil,
		"timeline": snapshot.Timeline.Enabled || snapshot.Timeline.UseForCredit ||
			snapshot.Timeline.EntityKey != nil || snapshot.Timeline.DistanceSource != "" ||
			snapshot.Timeline.EventTypes != nil || snapshot.Timeline.CoverageField != "" ||
			snapshot.Timeline.DistanceBands != nil,
		"liveness": snapshot.Liveness.RuleVersion != "" || snapshot.Liveness.Priority != nil ||
			snapshot.Liveness.StableRequiresHuman || snapshot.Liveness.Rules != nil,
		"credit": snapshot.Credit.Formula != "" || snapshot.Credit.FreshSource != "" ||
			snapshot.Credit.AuthSource != "" || snapshot.Credit.ScopeSource != "" ||
			snapshot.Credit.AnchorSource != "" || snapshot.Credit.ConflictSource != "",
		"defaults": snapshot.Defaults.MissingCoverage != "" || snapshot.Defaults.UnknownFresh != 0,
	}
}

func validProfileID(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for index, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') {
			continue
		}
		if index > 0 && (char == '-' || char == '_' || char == '.') {
			continue
		}
		return false
	}
	return true
}

func validProfileVersion(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for index, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') {
			continue
		}
		if index > 0 && (char == '-' || char == '_' || char == '.' || char == '+') {
			continue
		}
		return false
	}
	return true
}

func validFieldReference(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') {
			continue
		}
		if char == '_' || char == '-' || char == '.' {
			continue
		}
		return false
	}
	return true
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
