package governance

import (
	"fmt"
	"strings"
)

// AuthFor maps source authority. Alias pointers receive the legacy 0.9
// multiplier; unknown source types fail closed at the minimum authority.
func AuthFor(sourceType string, alias bool) float64 {
	var base float64
	switch sourceType {
	case SourceFormal:
		base = 1.0
	case SourceProjectDoc:
		base = 0.9
	case SourceMeeting:
		base = 0.7
	case SourceChat:
		base = 0.5
	default:
		base = 0.5
	}
	if alias {
		base *= 0.9
	}
	return base
}

// FreshFor maps entry status to the legacy freshness signal.
func FreshFor(status string) float64 {
	switch status {
	case StatusActive:
		return 1.0
	case StatusPending:
		return 0.6
	case StatusHistorical:
		return 0.25
	case StatusDeprecated:
		return 0.0
	default:
		return 0.6
	}
}

// AnchorFor maps anchor state to the legacy anchor-completeness signal.
func AnchorFor(state string) float64 {
	switch state {
	case AnchorResolved:
		return 1.0
	case AnchorDrifted, AnchorUnknown:
		return 0.6
	case AnchorUnresolved:
		return 0.0
	default:
		return 0.0
	}
}

// ScopeFitFor is the single-project wrapper around ScopeFitForProjects.
func ScopeFitFor(entryScope, queryProject string) float64 {
	return ScopeFitForProjects(entryScope, []string{queryProject})
}

// ScopeFitForProjects returns 0.7 for global scope, 1.0 when any query project
// matches, and 0.4 otherwise (including an empty project set).
func ScopeFitForProjects(entryScope string, projects []string) float64 {
	if entryScope == ScopeGlobal {
		return 0.7
	}
	for _, p := range projects {
		if entryScope == ScopeProjPfx+p {
			return 1.0
		}
	}
	return 0.4
}

// QualMode selects the shared qualification-gate semantics.
type QualMode string

// ParseQualMode parses a qualification mode. Empty input freezes to legacy.
func ParseQualMode(s string) (QualMode, error) {
	switch QualMode(strings.ToLower(strings.TrimSpace(s))) {
	case "":
		return QualModeLegacy, nil
	case QualModeLegacy:
		return QualModeLegacy, nil
	case QualModeBeta:
		return QualModeBeta, nil
	default:
		return "", fmt.Errorf("signals: unknown qualification mode %q (want legacy|beta)", s)
	}
}

// QualifiedInput is the local minimal hit shape used by the shared gate.
type QualifiedInput struct {
	Sim       float64
	MatchedBy []string
	Qualified bool
}

// QualifiedFor preserves the legacy raw-sim gate unless beta mode receives a
// non-empty matched_by list, in which case the server qualification is used.
func QualifiedFor(in QualifiedInput, minSim float64, mode QualMode) bool {
	if mode == QualModeBeta && len(in.MatchedBy) > 0 {
		return in.Qualified
	}
	return in.Sim >= minSim
}
