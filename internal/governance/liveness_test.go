package governance

import (
	"fmt"
	"math"
	"reflect"
	"testing"
)

func TestIsCurrentIntentNegativeRules(t *testing.T) {
	current := []string{
		"旧版本与新版本差异",
		"旧版和新版有什么区别",
		"历史版本和当前版本的差异",
		"现在这个配置项是什么",
		"最新版的行为",
		"现状是什么",
		"what is the difference between old version and current version",
		"current behavior",
		"OLD VERSION VS NEW VERSION",
	}
	for _, q := range current {
		if !IsCurrentIntent(q) {
			t.Fatalf("%q 应判为当前意图", q)
		}
	}
	historical := []string{
		"历史版本是怎么实现的",
		"旧版的发布流程",
		"以前的行为是什么",
		"the old version of the policy",
		"legacy behavior",
		"LEGACY behavior",
	}
	for _, q := range historical {
		if IsCurrentIntent(q) {
			t.Fatalf("%q 应判为历史意图", q)
		}
	}
}

func TestIsCurrentIntentTightenedVeto(t *testing.T) {
	historical := []string{
		"对比旧版本的发布流程",
		"旧版本相比现在有什么不同",
		"更新后旧版本的数据还在吗",
		"旧版本现在的发布流程是什么",
	}
	for _, q := range historical {
		if IsCurrentIntent(q) {
			t.Fatalf("%q 应判为历史意图（主语是旧版本，不是新/当前版本）", q)
		}
	}
	current := []string{
		"旧版本与新版本差异",
		"旧版和新版的发布流程",
		"历史版本和当前版本有什么不同",
		"old version vs new version",
	}
	for _, q := range current {
		if !IsCurrentIntent(q) {
			t.Fatalf("%q 应判为当前意图（旧版 vs 新版/当前版本）", q)
		}
	}
}

func intPointer(value int) *int { return &value }

func TestEvaluateMachineLivenessAllBranches(t *testing.T) {
	cases := []struct {
		name string
		in   LivenessInput
		want Liveness
	}{
		{
			name: "not_covered_precedes_all",
			in:   LivenessInput{Conflict: true, Deprecated: true, Historical: true, Active: true, AnchorState: AnchorResolved, CommitDistance: intPointer(0)},
			want: Liveness{State: StateNotCovered, MachineState: StateNotCovered, Confidence: 0, Source: SourceMachine, EvidenceRefs: []string{}},
		},
		{
			name: "conflict_precedes_status",
			in:   LivenessInput{Covered: true, Conflict: true, Deprecated: true, Historical: true, AnchorState: AnchorUnresolved},
			want: Liveness{State: StateConflict, MachineState: StateConflict, Confidence: 0.99, Source: SourceMachine, EvidenceRefs: []string{"conflict:unresolved"}},
		},
		{
			name: "deprecated_precedes_historical",
			in:   LivenessInput{Covered: true, Deprecated: true, Historical: true, AnchorState: AnchorUnresolved},
			want: Liveness{State: StateStale, MachineState: StateStale, Confidence: 0.95, Source: SourceMachine, EvidenceRefs: []string{"status:deprecated"}},
		},
		{
			name: "historical_precedes_anchor",
			in:   LivenessInput{Covered: true, Historical: true, AnchorState: AnchorUnresolved},
			want: Liveness{State: StateStale, MachineState: StateStale, Confidence: 0.90, Source: SourceMachine, EvidenceRefs: []string{"status:historical"}},
		},
		{
			name: "anchor_unresolved",
			in:   LivenessInput{Covered: true, Active: true, AnchorState: AnchorUnresolved, CommitDistance: intPointer(0)},
			want: Liveness{State: StateSuspect, MachineState: StateSuspect, Confidence: 0.85, Source: SourceMachine, EvidenceRefs: []string{"anchor:unresolved"}},
		},
		{
			name: "anchor_drifted",
			in:   LivenessInput{Covered: true, Active: true, AnchorState: AnchorDrifted, CommitDistance: intPointer(0)},
			want: Liveness{State: StateSuspect, MachineState: StateSuspect, Confidence: 0.75, Source: SourceMachine, EvidenceRefs: []string{"anchor:drifted"}},
		},
		{
			name: "current_at_head",
			in:   LivenessInput{Covered: true, Active: true, AnchorState: AnchorResolved, CommitDistance: intPointer(0)},
			want: Liveness{State: StateCurrent, MachineState: StateCurrent, Confidence: 0.80, Source: SourceMachine, EvidenceRefs: []string{"git:head-equals-anchor"}},
		},
		{
			name: "unknown_without_distance",
			in:   LivenessInput{Covered: true, Active: true, AnchorState: AnchorResolved},
			want: Liveness{State: StateUnknown, MachineState: StateUnknown, Confidence: 0.40, Source: SourceMachine, EvidenceRefs: []string{"evidence:insufficient"}},
		},
		{
			name: "unknown_distance_one",
			in:   LivenessInput{Covered: true, Active: true, AnchorState: AnchorResolved, CommitDistance: intPointer(1)},
			want: Liveness{State: StateUnknown, MachineState: StateUnknown, Confidence: 0.40, Source: SourceMachine, EvidenceRefs: []string{"evidence:insufficient"}},
		},
		{
			name: "unknown_inactive",
			in:   LivenessInput{Covered: true, AnchorState: AnchorResolved, CommitDistance: intPointer(0)},
			want: Liveness{State: StateUnknown, MachineState: StateUnknown, Confidence: 0.40, Source: SourceMachine, EvidenceRefs: []string{"evidence:insufficient"}},
		},
		{
			name: "unknown_anchor_state",
			in:   LivenessInput{Covered: true, Active: true, AnchorState: AnchorUnknown, CommitDistance: intPointer(0)},
			want: Liveness{State: StateUnknown, MachineState: StateUnknown, Confidence: 0.40, Source: SourceMachine, EvidenceRefs: []string{"evidence:insufficient"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EvaluateMachineLiveness(tc.in); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("EvaluateMachineLiveness() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestEntryLivenessStatus(t *testing.T) {
	cases := map[string]string{
		"active": StateCurrent, " ACTIVE ": StateCurrent,
		"pending": StateSuspect, "Pending": StateSuspect,
		"historical": StateStale, "deprecated": StateStale,
		"": StateUnknown, "unknown": StateUnknown, "stable": StateUnknown,
	}
	for status, want := range cases {
		if got := EntryLivenessStatus(status); got != want {
			t.Errorf("EntryLivenessStatus(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestEntryLivenessStateAllBranches(t *testing.T) {
	cases := []struct {
		docState string
		entry    string
		want     string
	}{
		{StateStable, "unknown", StateStable},
		{StateStale, StatusActive, StateStale},
		{StateUnknown, StatusActive, StateUnknown},
		{StateNotCovered, StatusHistorical, StateNotCovered},
		{StateConflict, StatusActive, StateCurrent},
		{StateConflict, " PENDING ", StateSuspect},
		{StateConflict, StatusHistorical, StateStale},
		{StateConflict, StatusDeprecated, StateStale},
		{StateConflict, "other", StateUnknown},
		{StateCurrent, StatusActive, StateCurrent},
		{StateCurrent, "other", StateCurrent},
		{StateSuspect, StatusPending, StateSuspect},
		{StateSuspect, "other", StateSuspect},
		{"", "other", StateUnknown},
		{"CUSTOM", StatusActive, StateCurrent},
		{"CUSTOM", "other", "CUSTOM"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s_%s", tc.docState, tc.entry), func(t *testing.T) {
			if got := EntryLivenessState(tc.docState, tc.entry); got != tc.want {
				t.Fatalf("EntryLivenessState(%q, %q) = %q, want %q", tc.docState, tc.entry, got, tc.want)
			}
		})
	}
}

func auditedStable() Liveness {
	return Liveness{
		State: StateStable, Source: SourceHuman, Confidence: 1,
		LabeledBy: "alice", LabeledAt: "2026-12-01T00:00:00Z",
		ValidatedAtCommit: "abc123", EvidenceRefs: []string{"review:1"},
	}
}

func TestValidateLivenessValidCases(t *testing.T) {
	cases := []Liveness{
		{State: StateNotCovered, Source: SourceMachine, Confidence: 0},
		{State: StateUnknown, Source: SourceMachine, Confidence: 0.4},
		{State: StateCurrent, Source: SourceMachine, Confidence: 0.8},
		{State: StateCurrent, Source: SourceHuman, Confidence: 1},
		{State: StateSuspect, Source: SourceMachine, Confidence: 0.75},
		{State: StateConflict, Source: SourceMachine, Confidence: 0.99},
		auditedStable(),
		{State: StateStale, Source: SourceHuman, Confidence: 1, LabeledBy: "alice", LabeledAt: "now", ValidatedAtCommit: "abc", EvidenceRefs: []string{"review:1"}},
		{State: StateStale, Source: SourceMachine, Confidence: 0.9, EvidenceRefs: []string{"status:historical"}},
	}
	for i, l := range cases {
		if err := ValidateLiveness(l); err != nil {
			t.Errorf("valid case %d rejected: %+v: %v", i, l, err)
		}
	}
}

func TestValidateLivenessErrorBranches(t *testing.T) {
	stable := auditedStable()
	cases := []struct {
		name string
		l    Liveness
		want string
	}{
		{"invalid_state", Liveness{State: "BAD", Source: SourceMachine}, `gov: invalid liveness state "BAD"`},
		{"invalid_source", Liveness{State: StateCurrent, Source: "bad"}, `gov: invalid liveness source "bad"`},
		{"confidence_nan", Liveness{State: StateCurrent, Source: SourceMachine, Confidence: math.NaN()}, "gov: liveness confidence out of range"},
		{"confidence_pos_inf", Liveness{State: StateCurrent, Source: SourceMachine, Confidence: math.Inf(1)}, "gov: liveness confidence out of range"},
		{"confidence_neg_inf", Liveness{State: StateCurrent, Source: SourceMachine, Confidence: math.Inf(-1)}, "gov: liveness confidence out of range"},
		{"confidence_negative", Liveness{State: StateCurrent, Source: SourceMachine, Confidence: -0.01}, "gov: liveness confidence out of range"},
		{"confidence_above_one", Liveness{State: StateCurrent, Source: SourceMachine, Confidence: 1.01}, "gov: liveness confidence out of range"},
		{"stable_machine", Liveness{State: StateStable, Source: SourceMachine, Confidence: 1}, "gov: STABLE requires audited human label"},
	}
	for _, mutate := range []struct {
		name string
		fn   func(*Liveness)
	}{
		{"stable_missing_labeled_by", func(l *Liveness) { l.LabeledBy = "" }},
		{"stable_missing_labeled_at", func(l *Liveness) { l.LabeledAt = "" }},
		{"stable_missing_commit", func(l *Liveness) { l.ValidatedAtCommit = "" }},
		{"stable_missing_refs", func(l *Liveness) { l.EvidenceRefs = nil }},
	} {
		l := stable
		mutate.fn(&l)
		cases = append(cases, struct {
			name string
			l    Liveness
			want string
		}{mutate.name, l, "gov: STABLE requires audited human label"})
	}
	cases = append(cases,
		struct {
			name string
			l    Liveness
			want string
		}{"human_stale_missing_audit", Liveness{State: StateStale, Source: SourceHuman, Confidence: 1}, "gov: human STALE requires audited label"},
		struct {
			name string
			l    Liveness
			want string
		}{"machine_stale_missing_refs", Liveness{State: StateStale, Source: SourceMachine, Confidence: 0.9}, "gov: machine STALE requires evidence_refs"},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateLiveness(tc.l)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("ValidateLiveness() error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestValidateTransitionMatrix(t *testing.T) {
	states := []string{StateNotCovered, StateUnknown, StateCurrent, StateStable, StateSuspect, StateStale, StateConflict}
	for _, from := range states {
		for _, to := range states {
			allowed := from == to
			switch from {
			case StateNotCovered, StateUnknown:
				allowed = true
			case StateCurrent:
				allowed = to != StateNotCovered
			case StateStable:
				allowed = to != StateNotCovered
			case StateSuspect:
				allowed = to != StateNotCovered
			case StateStale:
				allowed = to != StateNotCovered && to != StateSuspect
			case StateConflict:
				allowed = to != StateNotCovered
			}
			err := ValidateTransition(from, to)
			if allowed && err != nil {
				t.Errorf("allowed transition %s -> %s rejected: %v", from, to, err)
			}
			if !allowed && (err == nil || err.Error() != fmt.Sprintf("gov: invalid liveness transition %s -> %s", from, to)) {
				t.Errorf("forbidden transition %s -> %s error = %v", from, to, err)
			}
		}
	}
}

func TestValidateTransitionInvalidStateStrings(t *testing.T) {
	if err := ValidateTransition("BOGUS", "BOGUS"); err != nil {
		t.Fatalf("same-state idempotence must apply before validation: %v", err)
	}
	if err := ValidateTransition("BOGUS", StateCurrent); err == nil || err.Error() != "gov: invalid liveness transition BOGUS -> CURRENT" {
		t.Fatalf("invalid from error = %v", err)
	}
	if err := ValidateTransition(StateCurrent, "BOGUS"); err == nil || err.Error() != "gov: invalid liveness transition CURRENT -> BOGUS" {
		t.Fatalf("invalid to error = %v", err)
	}
}
