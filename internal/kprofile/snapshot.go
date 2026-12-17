// Package kprofile compiles and resolves versioned knowledge governance
// profiles. A knowledge profile projects canonical facts; it does not own a
// second fact store or a second credit/state-machine implementation.
package kprofile

// Snapshot is an immutable knowledge-profile resolution for one tenant and
// project. Visibility is flattened to match the knowledge-profile contract.
type Snapshot struct {
	SchemaVersion   string              `json:"schema_version"`
	ProfileID       string              `json:"profile_id"`
	ProfileVersion  string              `json:"profile_version"`
	ConfigHash      string              `json:"config_hash"`
	TenantID        string              `json:"tenant_id"`
	ProjectID       string              `json:"project_id"`
	VisibleFields   []string            `json:"visible_fields"`
	HiddenFields    []string            `json:"hidden_fields"`
	ProtectedFields []string            `json:"protected_fields"`
	FieldMappings   map[string]string   `json:"field_mappings"`
	StatusMapping   map[string]string   `json:"status_mapping"`
	Timeline        TimelineConfig      `json:"timeline"`
	Liveness        LivenessConfig      `json:"liveness"`
	Credit          CreditBindings      `json:"credit"`
	Defaults        Defaults            `json:"defaults"`
	Compatibility   CompatibilityConfig `json:"compatibility"`

	// overlayApplied records whether a tenant or project overlay participated in
	// this resolution. It is runtime-only: it must not affect serialization,
	// protobuf conversion, or configuration hashing.
	overlayApplied bool
}

// IsIdentity reports whether projection can preserve the default engineering
// view byte-for-byte. An engineering base with any tenant/project overlay is not
// an identity projection, even though its profile ID remains engineering_v1.
func (s *Snapshot) IsIdentity() bool {
	return s != nil && s.ProfileID == "engineering_v1" && !s.overlayApplied
}

// VisibilityConfig is the TOML-facing visibility table. Snapshot keeps the
// same data flattened for the Phase A2 wire contract.
type VisibilityConfig struct {
	Hide    []string `json:"hide"`
	Protect []string `json:"protect"`
}

// DistanceBand maps an inclusive distance upper bound to a credit multiplier.
// Max == -1 denotes the final unbounded band.
type DistanceBand struct {
	Max        int     `json:"max"`
	Multiplier float64 `json:"multiplier"`
}

// TimelineDistanceBand is an alias retained for callers that prefer the
// timeline-qualified name.
type TimelineDistanceBand = DistanceBand

// TimelineBand is a concise alias for DistanceBand.
type TimelineBand = DistanceBand

// TimelineConfig selects business or engineering timeline signals.
type TimelineConfig struct {
	Enabled        bool           `json:"enabled"`
	UseForCredit   bool           `json:"use_for_credit"`
	EntityKey      []string       `json:"entity_key"`
	DistanceSource string         `json:"distance_source"`
	EventTypes     []string       `json:"event_types"`
	CoverageField  string         `json:"coverage_field"`
	DistanceBands  []DistanceBand `json:"distance_bands"`
}

// LivenessConfig binds the shared seven-state liveness vocabulary to rules.
type LivenessConfig struct {
	RuleVersion         string            `json:"rule_version"`
	Priority            []string          `json:"priority"`
	StableRequiresHuman bool              `json:"stable_requires_human"`
	Rules               map[string]string `json:"rules"`
}

// CreditBindings selects signal sources for the frozen credit-v1 formula.
type CreditBindings struct {
	Formula        string `json:"formula"`
	FreshSource    string `json:"fresh_source"`
	AuthSource     string `json:"auth_source"`
	ScopeSource    string `json:"scope_source"`
	AnchorSource   string `json:"anchor_source"`
	ConflictSource string `json:"conflict_source"`
}

// CreditConfig is an alias for CreditBindings.
type CreditConfig = CreditBindings

// Defaults defines explicit behavior when governance coverage is missing.
type Defaults struct {
	MissingCoverage string  `json:"missing_coverage"`
	UnknownFresh    float64 `json:"unknown_fresh"`
}

// CompatibilityConfig controls the one-release legacy adapter.
type CompatibilityConfig struct {
	LegacySync bool `json:"legacy_sync"`
}
