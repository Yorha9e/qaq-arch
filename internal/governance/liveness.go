package governance

import (
	"fmt"
	"math"
	"strings"
)

// Historical markers identify a non-current-intent candidate. Only explicit
// new/current-version markers can veto a historical marker.
var historicalMarkers = []string{
	"历史", "旧版", "旧版本", "老版", "老版本", "以前", "过往", "最初版本",
	"legacy", "historical", "old version", "older version", "previous version",
}

var newVersionMarkers = []string{
	"新版本", "新版", "最新版", "当前版本", "现行版本", "本版本",
	"new version", "current version", "latest version",
}

// IsCurrentIntent distinguishes explicit historical intent from current
// intent. Unmarked questions are current by default.
func IsCurrentIntent(question string) bool {
	q := strings.ToLower(question)
	if !containsAny(q, historicalMarkers) {
		return true
	}
	return containsAny(q, newVersionMarkers)
}

func containsAny(s string, markers []string) bool {
	for _, marker := range markers {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

// LivenessInput is the raw input to the machine state machine.
type LivenessInput struct {
	Covered        bool
	Conflict       bool
	Deprecated     bool
	Historical     bool
	Active         bool
	AnchorState    string
	CommitDistance *int
}

// Liveness is the pure governance liveness result and audit shape.
type Liveness struct {
	State             string   `json:"state"`
	MachineState      string   `json:"machine_state,omitempty"`
	Confidence        float64  `json:"confidence"`
	Source            string   `json:"source"`
	EvidenceRefs      []string `json:"evidence_refs"`
	HumanLabel        string   `json:"human_label,omitempty"`
	LabeledBy         string   `json:"labeled_by,omitempty"`
	LabeledAt         string   `json:"labeled_at,omitempty"`
	ValidatedAtCommit string   `json:"validated_at_commit,omitempty"`
	SupersededBy      string   `json:"superseded_by,omitempty"`
}

// EvaluateMachineLiveness implements the legacy V0 state machine. STABLE can
// only be introduced by a human label and is therefore never returned here.
func EvaluateMachineLiveness(in LivenessInput) Liveness {
	l := Liveness{Source: SourceMachine, EvidenceRefs: []string{}}
	switch {
	case !in.Covered:
		l.State, l.Confidence = StateNotCovered, 0
	case in.Conflict:
		l.State, l.Confidence = StateConflict, 0.99
		l.EvidenceRefs = append(l.EvidenceRefs, "conflict:unresolved")
	case in.Deprecated:
		l.State, l.Confidence = StateStale, 0.95
		l.EvidenceRefs = append(l.EvidenceRefs, "status:deprecated")
	case in.Historical:
		l.State, l.Confidence = StateStale, 0.90
		l.EvidenceRefs = append(l.EvidenceRefs, "status:historical")
	case in.AnchorState == AnchorUnresolved:
		l.State, l.Confidence = StateSuspect, 0.85
		l.EvidenceRefs = append(l.EvidenceRefs, "anchor:unresolved")
	case in.AnchorState == AnchorDrifted:
		l.State, l.Confidence = StateSuspect, 0.75
		l.EvidenceRefs = append(l.EvidenceRefs, "anchor:drifted")
	case in.Active && in.AnchorState == AnchorResolved && in.CommitDistance != nil && *in.CommitDistance == 0:
		l.State, l.Confidence = StateCurrent, 0.80
		l.EvidenceRefs = append(l.EvidenceRefs, "git:head-equals-anchor")
	default:
		l.State, l.Confidence = StateUnknown, 0.40
		l.EvidenceRefs = append(l.EvidenceRefs, "evidence:insufficient")
	}
	l.MachineState = l.State
	return l
}

// EntryLivenessStatus maps one entry status to liveness.
func EntryLivenessStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case StatusActive:
		return StateCurrent
	case StatusPending:
		return StateSuspect
	case StatusHistorical, StatusDeprecated:
		return StateStale
	default:
		return StateUnknown
	}
}

// EntryLivenessState determines effective entry liveness from the document
// state and entry status. Document CONFLICT never spills over to other entries.
func EntryLivenessState(docLivenessState, entryStatus string) string {
	switch docLivenessState {
	case StateStable, StateStale, StateUnknown, StateNotCovered:
		return docLivenessState
	case StateConflict:
		return EntryLivenessStatus(entryStatus)
	default:
		if s := EntryLivenessStatus(entryStatus); s != StateUnknown {
			return s
		}
		if docLivenessState != "" {
			return docLivenessState
		}
		return StateUnknown
	}
}

// ValidateLiveness validates state, source, confidence, and audit evidence.
func ValidateLiveness(l Liveness) error {
	switch l.State {
	case StateNotCovered, StateUnknown, StateCurrent, StateStable, StateSuspect, StateStale, StateConflict:
	default:
		return fmt.Errorf("gov: invalid liveness state %q", l.State)
	}
	if l.Source != SourceMachine && l.Source != SourceHuman {
		return fmt.Errorf("gov: invalid liveness source %q", l.Source)
	}
	if math.IsNaN(l.Confidence) || math.IsInf(l.Confidence, 0) || l.Confidence < 0 || l.Confidence > 1 {
		return fmt.Errorf("gov: liveness confidence out of range")
	}
	if l.State == StateStable {
		if l.Source != SourceHuman || l.LabeledBy == "" || l.LabeledAt == "" || l.ValidatedAtCommit == "" || len(l.EvidenceRefs) == 0 {
			return fmt.Errorf("gov: STABLE requires audited human label")
		}
	}
	if l.State == StateStale && l.Source == SourceHuman {
		if l.LabeledBy == "" || l.LabeledAt == "" || l.ValidatedAtCommit == "" || len(l.EvidenceRefs) == 0 {
			return fmt.Errorf("gov: human STALE requires audited label")
		}
	}
	if l.State == StateStale && l.Source == SourceMachine && len(l.EvidenceRefs) == 0 {
		return fmt.Errorf("gov: machine STALE requires evidence_refs")
	}
	return nil
}

var allowedTransitions = map[string]map[string]bool{
	StateNotCovered: {StateUnknown: true, StateCurrent: true, StateStable: true, StateSuspect: true, StateStale: true, StateConflict: true},
	StateUnknown:    {StateNotCovered: true, StateCurrent: true, StateStable: true, StateSuspect: true, StateStale: true, StateConflict: true},
	StateCurrent:    {StateUnknown: true, StateStable: true, StateSuspect: true, StateStale: true, StateConflict: true},
	StateStable:     {StateUnknown: true, StateCurrent: true, StateSuspect: true, StateStale: true, StateConflict: true},
	StateSuspect:    {StateUnknown: true, StateCurrent: true, StateStable: true, StateStale: true, StateConflict: true},
	StateStale:      {StateUnknown: true, StateCurrent: true, StateStable: true, StateConflict: true},
	StateConflict:   {StateUnknown: true, StateCurrent: true, StateStable: true, StateSuspect: true, StateStale: true},
}

// ValidateTransition validates a liveness transition. Same-state transitions
// are idempotent, including same unrecognized state strings.
func ValidateTransition(from, to string) error {
	if from == to {
		return nil
	}
	if !allowedTransitions[from][to] {
		return fmt.Errorf("gov: invalid liveness transition %s -> %s", from, to)
	}
	return nil
}
