// Package governance contains the pure credit, signal, selection, and liveness
// baseline ported from qaq-agent. It has no I/O or runtime service dependencies.
package governance

// Entry status vocabulary shared by the signal and liveness mappings.
const (
	StatusActive     = "active"
	StatusPending    = "pending"
	StatusHistorical = "historical"
	StatusDeprecated = "deprecated"
)

// Source authority vocabulary used by AuthFor.
const (
	SourceFormal     = "formal"
	SourceProjectDoc = "project_doc"
	SourceMeeting    = "meeting"
	SourceChat       = "chat"
)

// Scope vocabulary used by the scope-fit mappings.
const (
	ScopeGlobal        = "global"
	ScopeOrgPfx        = "org:"
	ScopeProjPfx       = "project:"
	ScopeOrgPrefix     = ScopeOrgPfx
	ScopeProjectPrefix = ScopeProjPfx
)

// Anchor state vocabulary shared by AnchorFor and liveness evaluation.
const (
	AnchorResolved   = "resolved"
	AnchorDrifted    = "drifted"
	AnchorUnresolved = "unresolved"
	AnchorUnknown    = "unknown"
)

// Evidence selection strategies and the frozen baseline top-k.
const (
	SelectionFuseDesc        = "fuse_desc"
	SelectionDocumentDiverse = "document_diverse"
	BaselineContextBudget    = 6
)

// Qualification gate modes.
const (
	QualModeLegacy QualMode = "legacy"
	QualModeBeta   QualMode = "beta"
)

// Credit actions.
const (
	ActionA0 = "A0"
	ActionA1 = "A1"
	ActionA2 = "A2"
	ActionA3 = "A3"
	ActionA4 = "A4"
)

// Liveness states.
const (
	StateNotCovered = "NOT_COVERED"
	StateUnknown    = "UNKNOWN"
	StateCurrent    = "CURRENT"
	StateStable     = "STABLE"
	StateSuspect    = "SUSPECT"
	StateStale      = "STALE"
	StateConflict   = "CONFLICT"
)

// Liveness sources.
const (
	SourceMachine = "machine"
	SourceHuman   = "human"
)
