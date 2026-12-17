package governance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

const governanceGoldenSchemaVersion = 1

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

type goldenCreditSignalInput struct {
	Signal Signal  `json:"signal"`
	Params *Params `json:"params,omitempty"`
}

type goldenCreditAnswerInput struct {
	Gate         int       `json:"gate"`
	Credits      []float64 `json:"credits"`
	ConflictFlag bool      `json:"conflict_flag"`
	Params       *Params   `json:"params,omitempty"`
}

type goldenCreditFuseInput struct {
	NormSim float64 `json:"norm_sim"`
	Credit  float64 `json:"credit"`
	Params  *Params `json:"params,omitempty"`
}

type goldenCreditTriggerInput struct {
	Gate         int     `json:"gate"`
	AnswerCredit float64 `json:"answer_credit"`
	ConflictFlag bool    `json:"conflict_flag"`
	NumEvidence  int     `json:"num_evidence"`
	Params       *Params `json:"params,omitempty"`
}

type goldenAuthInput struct {
	SourceType string `json:"source_type"`
	Alias      bool   `json:"alias"`
}

type goldenScopeInput struct {
	EntryScope string   `json:"entry_scope"`
	Projects   []string `json:"projects"`
}

type goldenSingleScopeInput struct {
	EntryScope   string `json:"entry_scope"`
	QueryProject string `json:"query_project"`
}

type goldenQualifiedInput struct {
	Sim       float64  `json:"sim"`
	MinSim    float64  `json:"min_sim"`
	MatchedBy []string `json:"matched_by"`
	Qualified bool     `json:"qualified"`
	Mode      QualMode `json:"mode"`
}

type goldenQualModeResult struct {
	Mode  QualMode `json:"mode"`
	Error string   `json:"error"`
}

type goldenEntryStateInput struct {
	DocLivenessState string `json:"doc_liveness_state"`
	EntryStatus      string `json:"entry_status"`
}

type goldenLivenessValidationInput struct {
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

func (in goldenLivenessValidationInput) liveness() Liveness {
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

type goldenTransitionInput struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func TestLegacyGovernanceGolden(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "tests", "parity", "golden", "governance-golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document governanceGoldenDocument
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document.SchemaVersion != governanceGoldenSchemaVersion {
		t.Fatalf("golden schema_version = %d, want %d", document.SchemaVersion, governanceGoldenSchemaVersion)
	}
	if document.Source != "qaq-agent" {
		t.Fatalf("golden source = %q, want qaq-agent", document.Source)
	}
	if len(document.Cases) == 0 {
		t.Fatal("governance golden has no cases")
	}

	for _, tc := range document.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			got, err := runGovernanceGoldenCase(tc.Op, tc.Input)
			if err != nil {
				t.Fatal(err)
			}
			gotValue := canonicalGoldenValue(t, got)
			wantValue := decodeGoldenValue(t, tc.Want)
			compareGoldenValue(t, tc.Name, gotValue, wantValue)
		})
	}
}

func runGovernanceGoldenCase(op string, input json.RawMessage) (any, error) {
	switch op {
	case "credit.default_params":
		return DefaultParams(), nil
	case "credit.evidence":
		var in goldenCreditSignalInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		calc := NewCalculator(Params{})
		if in.Params != nil {
			calc = NewCalculator(*in.Params)
		}
		return calc.Evidence(in.Signal), nil
	case "credit.answer":
		var in goldenCreditAnswerInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		calc := NewCalculator(Params{})
		if in.Params != nil {
			calc = NewCalculator(*in.Params)
		}
		return calc.Answer(in.Gate, in.Credits, in.ConflictFlag), nil
	case "credit.normalize_sims":
		var in []float64
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return NormalizeSims(in), nil
	case "credit.fuse":
		var in goldenCreditFuseInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		calc := NewCalculator(Params{})
		if in.Params != nil {
			calc = NewCalculator(*in.Params)
		}
		return calc.Fuse(in.NormSim, in.Credit), nil
	case "credit.trigger":
		var in goldenCreditTriggerInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		calc := NewCalculator(Params{})
		if in.Params != nil {
			calc = NewCalculator(*in.Params)
		}
		return calc.Trigger(in.Gate, in.AnswerCredit, in.ConflictFlag, in.NumEvidence), nil
	case "credit.lowest_signal":
		var in []Signal
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return LowestSignal(in), nil
	case "signals.auth":
		var in goldenAuthInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return AuthFor(in.SourceType, in.Alias), nil
	case "signals.fresh":
		var in string
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return FreshFor(in), nil
	case "signals.anchor":
		var in string
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return AnchorFor(in), nil
	case "signals.scope_projects":
		var in goldenScopeInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return ScopeFitForProjects(in.EntryScope, in.Projects), nil
	case "signals.scope":
		var in goldenSingleScopeInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return ScopeFitFor(in.EntryScope, in.QueryProject), nil
	case "signals.parse_qual_mode":
		var in string
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		mode, err := ParseQualMode(in)
		return goldenQualModeResult{Mode: mode, Error: errorString(err)}, nil
	case "signals.qualified":
		var in goldenQualifiedInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return QualifiedFor(QualifiedInput{Sim: in.Sim, MatchedBy: in.MatchedBy, Qualified: in.Qualified}, in.MinSim, QualMode(in.Mode)), nil
	case "liveness.is_current_intent":
		var in string
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return IsCurrentIntent(in), nil
	case "liveness.evaluate_machine":
		var in LivenessInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return EvaluateMachineLiveness(in), nil
	case "liveness.entry_status":
		var in string
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return EntryLivenessStatus(in), nil
	case "liveness.entry_state":
		var in goldenEntryStateInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return EntryLivenessState(in.DocLivenessState, in.EntryStatus), nil
	case "liveness.validate":
		var in goldenLivenessValidationInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return errorString(ValidateLiveness(in.liveness())), nil
	case "liveness.validate_transition":
		var in goldenTransitionInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return errorString(ValidateTransition(in.From, in.To)), nil
	default:
		return nil, fmt.Errorf("unknown governance golden op %q", op)
	}
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func canonicalGoldenValue(t *testing.T, value any) any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return decodeGoldenValue(t, data)
}

func decodeGoldenValue(t *testing.T, data []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func compareGoldenValue(t *testing.T, path string, got, want any) {
	t.Helper()
	switch expected := want.(type) {
	case nil:
		if got != nil {
			t.Fatalf("%s = %#v, want nil", path, got)
		}
	case string:
		actual, ok := got.(string)
		if !ok || actual != expected {
			t.Fatalf("%s = %#v, want %q", path, got, expected)
		}
	case bool:
		actual, ok := got.(bool)
		if !ok || actual != expected {
			t.Fatalf("%s = %#v, want %t", path, got, expected)
		}
	case json.Number:
		actual, ok := got.(json.Number)
		if !ok {
			t.Fatalf("%s = %#v, want number %s", path, got, expected)
		}
		gotFloat, err := strconv.ParseFloat(actual.String(), 64)
		if err != nil {
			t.Fatalf("%s: parse actual number %q: %v", path, actual, err)
		}
		wantFloat, err := strconv.ParseFloat(expected.String(), 64)
		if err != nil {
			t.Fatalf("%s: parse expected number %q: %v", path, expected, err)
		}
		if math.IsNaN(gotFloat) || math.IsNaN(wantFloat) || math.Abs(gotFloat-wantFloat) > 1e-12 {
			t.Fatalf("%s = %.17g, want %.17g (tolerance 1e-12)", path, gotFloat, wantFloat)
		}
	case []any:
		actual, ok := got.([]any)
		if !ok {
			t.Fatalf("%s = %#v, want array", path, got)
		}
		if len(actual) != len(expected) {
			t.Fatalf("%s length = %d, want %d", path, len(actual), len(expected))
		}
		for i := range expected {
			compareGoldenValue(t, fmt.Sprintf("%s[%d]", path, i), actual[i], expected[i])
		}
	case map[string]any:
		actual, ok := got.(map[string]any)
		if !ok {
			t.Fatalf("%s = %#v, want object", path, got)
		}
		if len(actual) != len(expected) {
			t.Fatalf("%s keys = %v, want %v", path, sortedMapKeys(actual), sortedMapKeys(expected))
		}
		for key, expectedValue := range expected {
			actualValue, exists := actual[key]
			if !exists {
				t.Fatalf("%s missing key %q", path, key)
			}
			compareGoldenValue(t, path+"."+key, actualValue, expectedValue)
		}
	default:
		t.Fatalf("%s has unsupported golden type %T", path, want)
	}
}

func sortedMapKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}
