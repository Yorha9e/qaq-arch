//go:build legacygolden

package gov

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/Yorha9e/qaq-agent/internal/config"
	"github.com/Yorha9e/qaq-agent/internal/credit"
	"github.com/Yorha9e/qaq-agent/internal/model"
	"github.com/Yorha9e/qaq-agent/internal/signals"
)

type governanceGoldenDocument struct {
	SchemaVersion int                    `json:"schema_version"`
	Source        string                 `json:"source"`
	Cases         []governanceGoldenCase `json:"cases"`
}

type governanceGoldenCase struct {
	Name  string          `json:"name"`
	Op    string          `json:"op"`
	Input json.RawMessage `json:"input"`
	Want  json.RawMessage `json:"want"`
}

type governanceGoldenExporter struct {
	t     *testing.T
	cases []governanceGoldenCase
}

type governanceGoldenCreditParams struct {
	WFresh, WAuth, WScope, WAnchor        float64
	PenaltyConflict                       float64
	AlphaSim, BetaCredit                  float64
	BandAnswer, BandCaveat, BandClarify   float64
	AnswerWMax, AnswerWMean, AnswerWCount float64
	AnswerPenaltyConflict                 float64
}

type governanceGoldenCreditSignalInput struct {
	Signal credit.Signal                 `json:"signal"`
	Params *governanceGoldenCreditParams `json:"params,omitempty"`
}

type governanceGoldenCreditAnswerInput struct {
	Gate         int                           `json:"gate"`
	Credits      []float64                     `json:"credits"`
	ConflictFlag bool                          `json:"conflict_flag"`
	Params       *governanceGoldenCreditParams `json:"params,omitempty"`
}

type governanceGoldenCreditFuseInput struct {
	NormSim float64                       `json:"norm_sim"`
	Credit  float64                       `json:"credit"`
	Params  *governanceGoldenCreditParams `json:"params,omitempty"`
}

type governanceGoldenCreditTriggerInput struct {
	Gate         int                           `json:"gate"`
	AnswerCredit float64                       `json:"answer_credit"`
	ConflictFlag bool                          `json:"conflict_flag"`
	NumEvidence  int                           `json:"num_evidence"`
	Params       *governanceGoldenCreditParams `json:"params,omitempty"`
}

type governanceGoldenAuthInput struct {
	SourceType string `json:"source_type"`
	Alias      bool   `json:"alias"`
}

type governanceGoldenScopeInput struct {
	EntryScope string   `json:"entry_scope"`
	Projects   []string `json:"projects"`
}

type governanceGoldenSingleScopeInput struct {
	EntryScope   string `json:"entry_scope"`
	QueryProject string `json:"query_project"`
}

type governanceGoldenQualifiedInput struct {
	Sim       float64          `json:"sim"`
	MinSim    float64          `json:"min_sim"`
	MatchedBy []string         `json:"matched_by"`
	Qualified bool             `json:"qualified"`
	Mode      signals.QualMode `json:"mode"`
}

type governanceGoldenQualModeResult struct {
	Mode  signals.QualMode `json:"mode"`
	Error string           `json:"error"`
}

type governanceGoldenEntryStateInput struct {
	DocLivenessState string `json:"doc_liveness_state"`
	EntryStatus      string `json:"entry_status"`
}

type governanceGoldenLivenessValidationInput struct {
	State             string   `json:"state"`
	MachineState      string   `json:"machine_state,omitempty"`
	Confidence        float64  `json:"confidence"`
	ConfidenceSpecial string   `json:"confidence_special,omitempty"`
	Source            string   `json:"source"`
	EvidenceRefs      []string `json:"evidence_refs"`
	HumanLabel        string   `json:"human_label,omitempty"`
	LabeledBy         string   `json:"labeled_by,omitempty"`
	LabeledAt         string   `json:"labeled_at,omitempty"`
	ValidatedAtCommit string   `json:"validated_at_commit,omitempty"`
	SupersededBy      string   `json:"superseded_by,omitempty"`
}

type governanceGoldenTransitionInput struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func TestExportGovernanceGolden(t *testing.T) {
	output := os.Getenv("QAQ_GOVERNANCE_GOLDEN_OUT")
	if output == "" {
		t.Fatal("QAQ_GOVERNANCE_GOLDEN_OUT is required")
	}
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		t.Fatal(err)
	}

	exporter := &governanceGoldenExporter{t: t}
	exporter.addCreditCases()
	exporter.addSignalCases()
	exporter.addLivenessCases()
	document := governanceGoldenDocument{
		SchemaVersion: 1,
		Source:        "qaq-agent",
		Cases:         exporter.cases,
	}
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(output, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("governance golden written: %s (%d cases)", output, len(document.Cases))
}

func (e *governanceGoldenExporter) add(name, op string, input, want any) {
	e.t.Helper()
	inputJSON, err := json.Marshal(input)
	if err != nil {
		e.t.Fatalf("marshal input %s: %v", name, err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		e.t.Fatalf("marshal want %s: %v", name, err)
	}
	e.cases = append(e.cases, governanceGoldenCase{Name: name, Op: op, Input: inputJSON, Want: wantJSON})
}

func governanceGoldenError(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func governanceGoldenCalculator(params *governanceGoldenCreditParams) *credit.Calculator {
	cfg := &config.Config{}
	if params != nil {
		cfg.Credit.Weights.Fresh = params.WFresh
		cfg.Credit.Weights.Auth = params.WAuth
		cfg.Credit.Weights.Scope = params.WScope
		cfg.Credit.Weights.Anchor = params.WAnchor
		cfg.Credit.Penalty.Conflict = params.PenaltyConflict
		cfg.Credit.Fusion.AlphaSim = params.AlphaSim
		cfg.Credit.Fusion.BetaCredit = params.BetaCredit
		cfg.Credit.Bands.Answer = params.BandAnswer
		cfg.Credit.Bands.Caveat = params.BandCaveat
		cfg.Credit.Bands.Clarify = params.BandClarify
		cfg.Credit.Answer.WMax = params.AnswerWMax
		cfg.Credit.Answer.WMean = params.AnswerWMean
		cfg.Credit.Answer.WCount = params.AnswerWCount
		cfg.Credit.Penalty.AnswerConflict = params.AnswerPenaltyConflict
	}
	return credit.NewCalculator(cfg)
}

func governanceGoldenParamsOf(c *credit.Calculator) governanceGoldenCreditParams {
	return governanceGoldenCreditParams{
		WFresh: c.WFresh, WAuth: c.WAuth, WScope: c.WScope, WAnchor: c.WAnchor,
		PenaltyConflict: c.PenaltyConflict, AlphaSim: c.AlphaSim, BetaCredit: c.BetaCredit,
		BandAnswer: c.BandAnswer, BandCaveat: c.BandCaveat, BandClarify: c.BandClarify,
		AnswerWMax: c.AnswerWMax, AnswerWMean: c.AnswerWMean, AnswerWCount: c.AnswerWCount,
		AnswerPenaltyConflict: c.AnswerPenaltyConflict,
	}
}

func (e *governanceGoldenExporter) addCreditCases() {
	e.add("credit_default_params", "credit.default_params", struct{}{}, governanceGoldenParamsOf(credit.NewCalculator(nil)))

	evidenceCases := []struct {
		name   string
		signal credit.Signal
		params *governanceGoldenCreditParams
	}{
		{name: "all_signals", signal: credit.Signal{Fresh: 1, Auth: 1, ScopeFit: 1, Anchor: 1}},
		{name: "conflict", signal: credit.Signal{Fresh: 1, Auth: 1, ScopeFit: 1, Anchor: 1, Conflict: 1}},
		{name: "mixed", signal: credit.Signal{Fresh: 0.6, Auth: 0.9, ScopeFit: 1, Anchor: 1}},
		{name: "historical_chat_neighbor_drifted", signal: credit.Signal{Fresh: 0.25, Auth: 0.5, ScopeFit: 0.4, Anchor: 0.6}},
		{name: "lower_clip", signal: credit.Signal{Conflict: 1}},
		{name: "upper_clip", signal: credit.Signal{Fresh: 2, Auth: 2, ScopeFit: 2, Anchor: 2}},
		{name: "partial_params_defaults", signal: credit.Signal{Fresh: 1, Auth: 1, ScopeFit: 1, Anchor: 1}, params: &governanceGoldenCreditParams{WFresh: 0.10}},
		{name: "custom_params", signal: credit.Signal{Fresh: 0.5, Auth: 0.25, ScopeFit: 0.75, Anchor: 1, Conflict: 1}, params: &governanceGoldenCreditParams{
			WFresh: 0.20, WAuth: 0.10, WScope: 0.40, WAnchor: 0.30, PenaltyConflict: 0.50,
		}},
	}
	for _, tc := range evidenceCases {
		e.add("credit_evidence_"+tc.name, "credit.evidence", governanceGoldenCreditSignalInput{Signal: tc.signal, Params: tc.params}, governanceGoldenCalculator(tc.params).Evidence(tc.signal))
	}

	answerCases := []struct {
		name  string
		input governanceGoldenCreditAnswerInput
	}{
		{name: "three", input: governanceGoldenCreditAnswerInput{Gate: 1, Credits: []float64{1, 1, 1}}},
		{name: "gate_zero", input: governanceGoldenCreditAnswerInput{Gate: 0, Credits: []float64{1, 1, 1}}},
		{name: "single", input: governanceGoldenCreditAnswerInput{Gate: 1, Credits: []float64{0.5}}},
		{name: "conflict", input: governanceGoldenCreditAnswerInput{Gate: 1, Credits: []float64{1, 1, 1}, ConflictFlag: true}},
		{name: "empty", input: governanceGoldenCreditAnswerInput{Gate: 1}},
		{name: "empty_conflict", input: governanceGoldenCreditAnswerInput{Gate: 1, ConflictFlag: true}},
		{name: "gate_zero_conflict", input: governanceGoldenCreditAnswerInput{Gate: 0, ConflictFlag: true}},
		{name: "custom_params", input: governanceGoldenCreditAnswerInput{
			Gate: 1, Credits: []float64{1, 0.5, 0}, ConflictFlag: true,
			Params: &governanceGoldenCreditParams{AnswerWMax: 0.50, AnswerWMean: 0.30, AnswerWCount: 0.10, AnswerPenaltyConflict: 0.20},
		}},
	}
	for _, tc := range answerCases {
		e.add("credit_answer_"+tc.name, "credit.answer", tc.input, governanceGoldenCalculator(tc.input.Params).Answer(tc.input.Gate, tc.input.Credits, tc.input.ConflictFlag))
	}

	for _, tc := range []struct {
		name string
		sims []float64
	}{
		{name: "empty", sims: []float64{}},
		{name: "normal", sims: []float64{0.2, 0.5, 0.8}},
		{name: "equal", sims: []float64{0.7, 0.7, 0.7}},
		{name: "near_equal", sims: []float64{0.5, 0.5 + 5e-13}},
		{name: "negative", sims: []float64{-2, -1, 0}},
		{name: "unsorted", sims: []float64{0.8, 0.2, 0.5}},
	} {
		e.add("credit_normalize_"+tc.name, "credit.normalize_sims", tc.sims, credit.NormalizeSims(tc.sims))
	}

	for _, tc := range []struct {
		name  string
		input governanceGoldenCreditFuseInput
	}{
		{name: "default", input: governanceGoldenCreditFuseInput{NormSim: 0.5, Credit: 0.8}},
		{name: "custom", input: governanceGoldenCreditFuseInput{NormSim: 0.25, Credit: 0.75, Params: &governanceGoldenCreditParams{AlphaSim: 0.70, BetaCredit: 0.20}}},
	} {
		e.add("credit_fuse_"+tc.name, "credit.fuse", tc.input, governanceGoldenCalculator(tc.input.Params).Fuse(tc.input.NormSim, tc.input.Credit))
	}

	for _, tc := range []struct {
		name  string
		input governanceGoldenCreditTriggerInput
	}{
		{name: "gate_first", input: governanceGoldenCreditTriggerInput{Gate: 0, AnswerCredit: 0.9, ConflictFlag: true}},
		{name: "conflict", input: governanceGoldenCreditTriggerInput{Gate: 1, AnswerCredit: 0.9, ConflictFlag: true, NumEvidence: 3}},
		{name: "zero_evidence", input: governanceGoldenCreditTriggerInput{Gate: 1, AnswerCredit: 0.9, NumEvidence: 0}},
		{name: "below_clarify", input: governanceGoldenCreditTriggerInput{Gate: 1, AnswerCredit: 0.2, NumEvidence: 3}},
		{name: "clarify_boundary", input: governanceGoldenCreditTriggerInput{Gate: 1, AnswerCredit: 0.3, NumEvidence: 3}},
		{name: "clarify", input: governanceGoldenCreditTriggerInput{Gate: 1, AnswerCredit: 0.4, NumEvidence: 3}},
		{name: "caveat_boundary", input: governanceGoldenCreditTriggerInput{Gate: 1, AnswerCredit: 0.5, NumEvidence: 3}},
		{name: "caveat", input: governanceGoldenCreditTriggerInput{Gate: 1, AnswerCredit: 0.6, NumEvidence: 3}},
		{name: "answer_boundary", input: governanceGoldenCreditTriggerInput{Gate: 1, AnswerCredit: 0.75, NumEvidence: 3}},
		{name: "answer", input: governanceGoldenCreditTriggerInput{Gate: 1, AnswerCredit: 0.8, NumEvidence: 3}},
		{name: "custom_bands", input: governanceGoldenCreditTriggerInput{Gate: 1, AnswerCredit: 0.8, NumEvidence: 3, Params: &governanceGoldenCreditParams{BandAnswer: 0.9, BandCaveat: 0.7, BandClarify: 0.4}}},
	} {
		e.add("credit_trigger_"+tc.name, "credit.trigger", tc.input, governanceGoldenCalculator(tc.input.Params).Trigger(tc.input.Gate, tc.input.AnswerCredit, tc.input.ConflictFlag, tc.input.NumEvidence))
	}

	for _, tc := range []struct {
		name string
		sigs []credit.Signal
	}{
		{name: "empty"},
		{name: "anchor", sigs: []credit.Signal{{Fresh: 1, Auth: 1, ScopeFit: 1, Anchor: 1}, {Fresh: 1, Auth: 1, ScopeFit: 1, Anchor: 0.2}}},
		{name: "fresh", sigs: []credit.Signal{{Fresh: 0.1, Auth: 0.2, ScopeFit: 0.3, Anchor: 0.4}}},
		{name: "tie_order", sigs: []credit.Signal{{Fresh: 0.1, Auth: 0.1, ScopeFit: 0.1, Anchor: 0.1}}},
		{name: "above_initial_threshold", sigs: []credit.Signal{{Fresh: 3, Auth: 3, ScopeFit: 3, Anchor: 3}}},
	} {
		e.add("credit_lowest_"+tc.name, "credit.lowest_signal", tc.sigs, credit.LowestSignal(tc.sigs))
	}
}

func (e *governanceGoldenExporter) addSignalCases() {
	for _, tc := range []struct {
		name  string
		input governanceGoldenAuthInput
	}{
		{name: "formal", input: governanceGoldenAuthInput{SourceType: model.SourceFormal}},
		{name: "project_doc", input: governanceGoldenAuthInput{SourceType: model.SourceProjectDoc}},
		{name: "meeting", input: governanceGoldenAuthInput{SourceType: model.SourceMeeting}},
		{name: "chat", input: governanceGoldenAuthInput{SourceType: model.SourceChat}},
		{name: "alias", input: governanceGoldenAuthInput{SourceType: model.SourceMeeting, Alias: true}},
		{name: "unknown", input: governanceGoldenAuthInput{SourceType: "unknown"}},
		{name: "case_sensitive", input: governanceGoldenAuthInput{SourceType: "FORMAL"}},
	} {
		e.add("signals_auth_"+tc.name, "signals.auth", tc.input, signals.AuthFor(tc.input.SourceType, tc.input.Alias))
	}

	for _, status := range []string{model.StatusActive, model.StatusPending, model.StatusHistorical, model.StatusDeprecated, "unknown", "ACTIVE"} {
		e.add("signals_fresh_"+status, "signals.fresh", status, signals.FreshFor(status))
	}
	for _, state := range []string{model.AnchorResolved, model.AnchorDrifted, model.AnchorUnknown, model.AnchorUnresolved, "invalid"} {
		e.add("signals_anchor_"+state, "signals.anchor", state, signals.AnchorFor(state))
	}

	for _, tc := range []struct {
		name  string
		input governanceGoldenScopeInput
	}{
		{name: "exact", input: governanceGoldenScopeInput{EntryScope: "project:jira", Projects: []string{"github", "jira"}}},
		{name: "other_project", input: governanceGoldenScopeInput{EntryScope: "project:linear", Projects: []string{"github", "jira"}}},
		{name: "global", input: governanceGoldenScopeInput{EntryScope: model.ScopeGlobal, Projects: []string{"github"}}},
		{name: "empty_projects", input: governanceGoldenScopeInput{EntryScope: "project:jira"}},
		{name: "org", input: governanceGoldenScopeInput{EntryScope: "org:platform", Projects: []string{"platform"}}},
	} {
		e.add("signals_scope_projects_"+tc.name, "signals.scope_projects", tc.input, signals.ScopeFitForProjects(tc.input.EntryScope, tc.input.Projects))
	}
	for _, tc := range []struct {
		name  string
		input governanceGoldenSingleScopeInput
	}{
		{name: "exact", input: governanceGoldenSingleScopeInput{EntryScope: "project:alpha", QueryProject: "alpha"}},
		{name: "global", input: governanceGoldenSingleScopeInput{EntryScope: model.ScopeGlobal, QueryProject: "alpha"}},
		{name: "empty_query", input: governanceGoldenSingleScopeInput{EntryScope: "project:", QueryProject: ""}},
	} {
		e.add("signals_scope_"+tc.name, "signals.scope", tc.input, signals.ScopeFitFor(tc.input.EntryScope, tc.input.QueryProject))
	}

	for _, mode := range []string{"", "legacy", " BETA ", "weird"} {
		parsed, err := signals.ParseQualMode(mode)
		e.add("signals_parse_qual_mode_"+mode, "signals.parse_qual_mode", mode, governanceGoldenQualModeResult{Mode: parsed, Error: governanceGoldenError(err)})
	}
	for _, tc := range []struct {
		name  string
		input governanceGoldenQualifiedInput
	}{
		{name: "beta_service_true", input: governanceGoldenQualifiedInput{Sim: 0.4, MinSim: 0.55, MatchedBy: []string{"entity"}, Qualified: true, Mode: signals.QualModeBeta}},
		{name: "beta_service_false", input: governanceGoldenQualifiedInput{Sim: 0.9, MinSim: 0.55, MatchedBy: []string{"dense"}, Qualified: false, Mode: signals.QualModeBeta}},
		{name: "beta_fallback_below", input: governanceGoldenQualifiedInput{Sim: 0.4, MinSim: 0.55, Mode: signals.QualModeBeta}},
		{name: "beta_fallback_boundary", input: governanceGoldenQualifiedInput{Sim: 0.55, MinSim: 0.55, Mode: signals.QualModeBeta}},
		{name: "legacy_raw", input: governanceGoldenQualifiedInput{Sim: 0.9, MinSim: 0.55, MatchedBy: []string{"dense"}, Qualified: false, Mode: signals.QualModeLegacy}},
		{name: "unknown_mode_raw", input: governanceGoldenQualifiedInput{Sim: 0.9, MinSim: 0.55, MatchedBy: []string{"dense"}, Qualified: false, Mode: signals.QualMode("unknown")}},
	} {
		e.add("signals_qualified_"+tc.name, "signals.qualified", tc.input, signals.QualifiedFor(model.Hit{Sim: tc.input.Sim, Meta: model.HitMeta{MatchedBy: tc.input.MatchedBy, Qualified: tc.input.Qualified}}, tc.input.MinSim, tc.input.Mode))
	}
}

func governanceGoldenValidationInput(l Liveness, special string) governanceGoldenLivenessValidationInput {
	if special != "" {
		l.Confidence = 0
	}
	return governanceGoldenLivenessValidationInput{
		State: l.State, MachineState: l.MachineState, Confidence: l.Confidence, ConfidenceSpecial: special,
		Source: l.Source, EvidenceRefs: l.EvidenceRefs, HumanLabel: l.HumanLabel,
		LabeledBy: l.LabeledBy, LabeledAt: l.LabeledAt, ValidatedAtCommit: l.ValidatedAtCommit, SupersededBy: l.SupersededBy,
	}
}

func (in governanceGoldenLivenessValidationInput) legacyLiveness() Liveness {
	l := Liveness{
		State: in.State, MachineState: in.MachineState, Confidence: in.Confidence,
		Source: in.Source, EvidenceRefs: in.EvidenceRefs, HumanLabel: in.HumanLabel,
		LabeledBy: in.LabeledBy, LabeledAt: in.LabeledAt,
		ValidatedAtCommit: in.ValidatedAtCommit, SupersededBy: in.SupersededBy,
	}
	switch in.ConfidenceSpecial {
	case "nan":
		l.Confidence = math.NaN()
	case "+inf":
		l.Confidence = math.Inf(1)
	case "-inf":
		l.Confidence = math.Inf(-1)
	}
	return l
}

func (e *governanceGoldenExporter) addLivenessCases() {
	for _, question := range []string{
		"", "现在这个配置项是什么", "历史版本是怎么实现的", "旧版和新版有什么区别",
		"对比旧版本的发布流程", "旧版本相比现在有什么不同", "更新后旧版本的数据还在吗",
		"OLD VERSION VS NEW VERSION", "legacy behavior", "最新版的行为",
	} {
		e.add("liveness_intent_"+question, "liveness.is_current_intent", question, IsCurrentIntent(question))
	}

	zero := 0
	one := 1
	for _, tc := range []struct {
		name string
		in   LivenessInput
	}{
		{name: "not_covered"},
		{name: "not_covered_precedence", in: LivenessInput{Conflict: true, Deprecated: true, Historical: true, Active: true, AnchorState: model.AnchorResolved, CommitDistance: &zero}},
		{name: "conflict", in: LivenessInput{Covered: true, Conflict: true, Deprecated: true, Historical: true}},
		{name: "deprecated", in: LivenessInput{Covered: true, Deprecated: true, Historical: true}},
		{name: "historical", in: LivenessInput{Covered: true, Historical: true, AnchorState: model.AnchorUnresolved}},
		{name: "anchor_unresolved", in: LivenessInput{Covered: true, Active: true, AnchorState: model.AnchorUnresolved, CommitDistance: &zero}},
		{name: "anchor_drifted", in: LivenessInput{Covered: true, Active: true, AnchorState: model.AnchorDrifted, CommitDistance: &zero}},
		{name: "current", in: LivenessInput{Covered: true, Active: true, AnchorState: model.AnchorResolved, CommitDistance: &zero}},
		{name: "unknown_nil_distance", in: LivenessInput{Covered: true, Active: true, AnchorState: model.AnchorResolved}},
		{name: "unknown_distance_one", in: LivenessInput{Covered: true, Active: true, AnchorState: model.AnchorResolved, CommitDistance: &one}},
		{name: "unknown_inactive", in: LivenessInput{Covered: true, AnchorState: model.AnchorResolved, CommitDistance: &zero}},
		{name: "unknown_anchor", in: LivenessInput{Covered: true, Active: true, AnchorState: model.AnchorUnknown, CommitDistance: &zero}},
	} {
		e.add("liveness_machine_"+tc.name, "liveness.evaluate_machine", tc.in, EvaluateMachineLiveness(tc.in))
	}

	for _, status := range []string{"active", " ACTIVE ", "pending", "historical", "deprecated", "unknown", ""} {
		e.add("liveness_entry_status_"+status, "liveness.entry_status", status, EntryLivenessStatus(status))
	}
	for _, tc := range []struct {
		name  string
		input governanceGoldenEntryStateInput
	}{
		{name: "stable_preserved", input: governanceGoldenEntryStateInput{DocLivenessState: StateStable, EntryStatus: "unknown"}},
		{name: "stale_preserved", input: governanceGoldenEntryStateInput{DocLivenessState: StateStale, EntryStatus: model.StatusActive}},
		{name: "unknown_preserved", input: governanceGoldenEntryStateInput{DocLivenessState: StateUnknown, EntryStatus: model.StatusActive}},
		{name: "not_covered_preserved", input: governanceGoldenEntryStateInput{DocLivenessState: StateNotCovered, EntryStatus: model.StatusHistorical}},
		{name: "conflict_active", input: governanceGoldenEntryStateInput{DocLivenessState: StateConflict, EntryStatus: model.StatusActive}},
		{name: "conflict_pending", input: governanceGoldenEntryStateInput{DocLivenessState: StateConflict, EntryStatus: " PENDING "}},
		{name: "conflict_unknown", input: governanceGoldenEntryStateInput{DocLivenessState: StateConflict, EntryStatus: "other"}},
		{name: "current_active", input: governanceGoldenEntryStateInput{DocLivenessState: StateCurrent, EntryStatus: model.StatusActive}},
		{name: "current_unknown_fallback", input: governanceGoldenEntryStateInput{DocLivenessState: StateCurrent, EntryStatus: "other"}},
		{name: "suspect_pending", input: governanceGoldenEntryStateInput{DocLivenessState: StateSuspect, EntryStatus: model.StatusPending}},
		{name: "empty_unknown", input: governanceGoldenEntryStateInput{EntryStatus: "other"}},
		{name: "custom_known_entry", input: governanceGoldenEntryStateInput{DocLivenessState: "CUSTOM", EntryStatus: model.StatusActive}},
		{name: "custom_unknown_fallback", input: governanceGoldenEntryStateInput{DocLivenessState: "CUSTOM", EntryStatus: "other"}},
	} {
		e.add("liveness_entry_state_"+tc.name, "liveness.entry_state", tc.input, EntryLivenessStateForGolden(tc.input.DocLivenessState, tc.input.EntryStatus))
	}

	stable := Liveness{
		State: StateStable, Source: SourceHuman, Confidence: 1,
		LabeledBy: "alice", LabeledAt: "2026-12-01T00:00:00Z",
		ValidatedAtCommit: "abc123", EvidenceRefs: []string{"review:1"},
	}
	valid := []Liveness{
		{State: StateNotCovered, Source: SourceMachine, Confidence: 0},
		{State: StateUnknown, Source: SourceMachine, Confidence: 0.4},
		{State: StateCurrent, Source: SourceMachine, Confidence: 0.8},
		{State: StateCurrent, Source: SourceHuman, Confidence: 1},
		{State: StateSuspect, Source: SourceMachine, Confidence: 0.75},
		{State: StateConflict, Source: SourceMachine, Confidence: 0.99},
		stable,
		{State: StateStale, Source: SourceHuman, Confidence: 1, LabeledBy: "alice", LabeledAt: "now", ValidatedAtCommit: "abc", EvidenceRefs: []string{"review:1"}},
		{State: StateStale, Source: SourceMachine, Confidence: 0.9, EvidenceRefs: []string{"status:historical"}},
	}
	for i, l := range valid {
		input := governanceGoldenValidationInput(l, "")
		e.add("liveness_validate_valid_"+string(rune('a'+i)), "liveness.validate", input, governanceGoldenError(ValidateLiveness(input.legacyLiveness())))
	}

	invalid := []struct {
		name    string
		l       Liveness
		special string
	}{
		{name: "state", l: Liveness{State: "BAD", Source: SourceMachine}},
		{name: "source", l: Liveness{State: StateCurrent, Source: "bad"}},
		{name: "confidence_nan", l: Liveness{State: StateCurrent, Source: SourceMachine, Confidence: math.NaN()}, special: "nan"},
		{name: "confidence_pos_inf", l: Liveness{State: StateCurrent, Source: SourceMachine, Confidence: math.Inf(1)}, special: "+inf"},
		{name: "confidence_neg_inf", l: Liveness{State: StateCurrent, Source: SourceMachine, Confidence: math.Inf(-1)}, special: "-inf"},
		{name: "confidence_negative", l: Liveness{State: StateCurrent, Source: SourceMachine, Confidence: -0.01}},
		{name: "confidence_high", l: Liveness{State: StateCurrent, Source: SourceMachine, Confidence: 1.01}},
		{name: "stable_machine", l: Liveness{State: StateStable, Source: SourceMachine, Confidence: 1}},
		{name: "human_stale_missing_audit", l: Liveness{State: StateStale, Source: SourceHuman, Confidence: 1}},
		{name: "machine_stale_missing_refs", l: Liveness{State: StateStale, Source: SourceMachine, Confidence: 0.9}},
	}
	for _, mutate := range []struct {
		name string
		fn   func(*Liveness)
	}{
		{name: "labeled_by", fn: func(l *Liveness) { l.LabeledBy = "" }},
		{name: "labeled_at", fn: func(l *Liveness) { l.LabeledAt = "" }},
		{name: "commit", fn: func(l *Liveness) { l.ValidatedAtCommit = "" }},
		{name: "refs", fn: func(l *Liveness) { l.EvidenceRefs = nil }},
	} {
		l := stable
		mutate.fn(&l)
		invalid = append(invalid, struct {
			name    string
			l       Liveness
			special string
		}{name: "stable_missing_" + mutate.name, l: l})
	}
	for _, tc := range invalid {
		input := governanceGoldenValidationInput(tc.l, tc.special)
		e.add("liveness_validate_"+tc.name, "liveness.validate", input, governanceGoldenError(ValidateLiveness(input.legacyLiveness())))
	}

	states := []string{StateNotCovered, StateUnknown, StateCurrent, StateStable, StateSuspect, StateStale, StateConflict}
	for _, from := range states {
		for _, to := range states {
			input := governanceGoldenTransitionInput{From: from, To: to}
			e.add("liveness_transition_"+from+"_to_"+to, "liveness.validate_transition", input, governanceGoldenError(ValidateTransition(from, to)))
		}
	}
	for _, input := range []governanceGoldenTransitionInput{
		{From: "BOGUS", To: "BOGUS"},
		{From: "BOGUS", To: StateCurrent},
		{From: StateCurrent, To: "BOGUS"},
	} {
		e.add("liveness_transition_invalid_"+input.From+"_to_"+input.To, "liveness.validate_transition", input, governanceGoldenError(ValidateTransition(input.From, input.To)))
	}
}

// EntryLivenessStateForGolden adapts the old Manifest-based helper to the pure
// doc-state input while leaving the legacy implementation itself untouched.
func EntryLivenessStateForGolden(docLivenessState, entryStatus string) string {
	return EntryLivenessState(Manifest{Liveness: Liveness{State: docLivenessState}}, entryStatus)
}
