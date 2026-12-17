package governance

import (
	"math"
	"testing"
)

func stdCalc() *Calculator {
	return NewCalculator(DefaultParams())
}

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

func TestDefaultParamsAndZeroValueCalculator(t *testing.T) {
	want := Params{
		WFresh: 0.30, WAuth: 0.30, WScope: 0.25, WAnchor: 0.15,
		PenaltyConflict: 0.30, AlphaSim: 0.60, BetaCredit: 0.40,
		BandAnswer: 0.75, BandCaveat: 0.50, BandClarify: 0.30,
		AnswerWMax: 0.40, AnswerWMean: 0.40, AnswerWCount: 0.20,
		AnswerPenaltyConflict: 0.30,
	}
	if got := DefaultParams(); got != want {
		t.Fatalf("DefaultParams() = %+v, want %+v", got, want)
	}

	var zero Calculator
	if got := zero.Evidence(Signal{Fresh: 1, Auth: 1, ScopeFit: 1, Anchor: 1}); !approx(got, 1) {
		t.Fatalf("zero Calculator evidence = %.17g, want 1", got)
	}

	partial := NewCalculator(Params{WFresh: 0.10})
	if got := partial.Evidence(Signal{Fresh: 1, Auth: 1, ScopeFit: 1, Anchor: 1}); !approx(got, 0.80) {
		t.Fatalf("partial defaults evidence = %.17g, want 0.80", got)
	}
	if partial.WAuth != 0.30 || partial.BandAnswer != 0.75 {
		t.Fatalf("zero fields were not defaulted: %+v", partial.Params)
	}

	input := Params{WFresh: 0.20}
	calc := NewCalculator(input)
	input.WFresh = 0.90
	if calc.WFresh != 0.20 {
		t.Fatal("NewCalculator must copy its input")
	}
	if got := (Params{WFresh: 0.10}).Evidence(Signal{Fresh: 1, Auth: 1, ScopeFit: 1, Anchor: 1}); !approx(got, 0.80) {
		t.Fatalf("Params.Evidence = %.17g, want 0.80", got)
	}
}

func TestEvidenceFormula(t *testing.T) {
	c := stdCalc()
	if got := c.Evidence(Signal{Fresh: 1, Auth: 1, ScopeFit: 1, Anchor: 1}); !approx(got, 1.0) {
		t.Fatalf("全优 credit 期望 1.0，得 %.4f", got)
	}
	if got := c.Evidence(Signal{Fresh: 1, Auth: 1, ScopeFit: 1, Anchor: 1, Conflict: 1}); !approx(got, 0.70) {
		t.Fatalf("冲突 credit 期望 0.70，得 %.4f", got)
	}
	if got := c.Evidence(Signal{Fresh: 0.6, Auth: 0.9, ScopeFit: 1, Anchor: 1}); !approx(got, 0.85) {
		t.Fatalf("期望 0.85，得 %.4f", got)
	}
	if got := c.Evidence(Signal{Fresh: 0.25, Auth: 0.5, ScopeFit: 0.4, Anchor: 0.6}); !approx(got, 0.415) {
		t.Fatalf("期望 0.415，得 %.4f", got)
	}
	if got := c.Evidence(Signal{Conflict: 1}); got != 0 {
		t.Fatalf("期望 clip 到 0，得 %.4f", got)
	}
	if got := c.Evidence(Signal{Fresh: 2, Auth: 2, ScopeFit: 2, Anchor: 2}); got != 1 {
		t.Fatalf("期望 clip 到 1，得 %.4f", got)
	}
}

func TestAnswerFormula(t *testing.T) {
	c := stdCalc()
	if got := c.Answer(1, []float64{1, 1, 1}, false); !approx(got, 1.0) {
		t.Fatalf("期望 1.0，得 %.4f", got)
	}
	if got := c.Answer(0, []float64{1, 1, 1}, false); got != 0 {
		t.Fatalf("gate=0 期望 0，得 %.4f", got)
	}
	want := 0.4*0.5 + 0.4*0.5 + 0.2*(1.0/3.0)
	if got := c.Answer(1, []float64{0.5}, false); !approx(got, want) {
		t.Fatalf("期望 %.4f，得 %.4f", want, got)
	}
	if got := c.Answer(1, []float64{1, 1, 1}, true); !approx(got, 0.7) {
		t.Fatalf("冲突 flag 期望 0.7，得 %.4f", got)
	}
	if got := c.Answer(1, nil, false); got != 0 {
		t.Fatalf("零证据期望 0，得 %.4f", got)
	}
	if got := c.Answer(1, nil, true); got != -0.3 {
		t.Fatalf("零证据冲突期望 -0.3，得 %.4f", got)
	}
	if got := c.Answer(0, nil, true); got != -0.3 {
		t.Fatalf("gate=0 仍保留冲突惩罚，期望 -0.3，得 %.4f", got)
	}
}

func TestFuseAndNormalize(t *testing.T) {
	c := stdCalc()
	if got := c.Fuse(0.5, 0.8); !approx(got, 0.6*0.5+0.4*0.8) {
		t.Fatalf("fuse 错: %.4f", got)
	}
	n := NormalizeSims([]float64{0.2, 0.5, 0.8})
	if !approx(n[0], 0) || !approx(n[1], 0.5) || !approx(n[2], 1) {
		t.Fatalf("归一化错: %v", n)
	}
	d := NormalizeSims([]float64{0.7, 0.7, 0.7})
	for _, v := range d {
		if !approx(v, 0.5) {
			t.Fatalf("退化归一化应 0.5，得 %v", d)
		}
	}
	if got := NormalizeSims(nil); got != nil {
		t.Fatalf("空归一化应返回 nil，得 %#v", got)
	}
	near := NormalizeSims([]float64{0.5, 0.5 + 5e-13})
	if !approx(near[0], 0.5) || !approx(near[1], 0.5) {
		t.Fatalf("小于 1e-12 的区间应按退化处理: %v", near)
	}
}

func TestNormalizeSimsNaNSemantics(t *testing.T) {
	got := NormalizeSims([]float64{0, math.NaN(), 1})
	if got[0] != 0 || !math.IsNaN(got[1]) || got[2] != 1 {
		t.Fatalf("中间 NaN 必须保留为 NaN 且不污染 min/max: %v", got)
	}
	got = NormalizeSims([]float64{math.NaN(), 0, 1})
	for i, value := range got {
		if !math.IsNaN(value) {
			t.Fatalf("首个 NaN 应污染 min/max，index %d = %v", i, got)
		}
	}
}

func TestTriggerBandsAndReasons(t *testing.T) {
	c := stdCalc()
	cases := []struct {
		name     string
		gate     int
		ac       float64
		conflict bool
		n        int
		want     Decision
	}{
		{"gate_first", 0, 0.9, true, 0, Decision{Action: ActionA2, Reason: "attribution_gate=0：归属未确认，先澄清项目"}},
		{"conflict", 1, 0.9, true, 0, Decision{Action: ActionA3, Reason: "引用证据间存在未消解冲突：双面呈现求确认"}},
		{"zero_evidence", 1, 0.9, false, 0, Decision{Action: ActionA4, Reason: "零合格证据或 answer_credit=0.900<0.30：fail-closed"}},
		{"answer_boundary", 1, 0.75, false, 3, Decision{Action: ActionA0, Reason: "answer_credit=0.750≥0.75：直接作答"}},
		{"answer", 1, 0.80, false, 3, Decision{Action: ActionA0, Reason: "answer_credit=0.800≥0.75：直接作答"}},
		{"caveat_boundary", 1, 0.50, false, 3, Decision{Action: ActionA1, Reason: "answer_credit=0.500∈[0.50,0.75)：带保留+补检索"}},
		{"caveat", 1, 0.60, false, 3, Decision{Action: ActionA1, Reason: "answer_credit=0.600∈[0.50,0.75)：带保留+补检索"}},
		{"clarify_boundary", 1, 0.30, false, 2, Decision{Action: ActionA2, Reason: "answer_credit=0.300∈[0.30,0.50)：目标式澄清"}},
		{"clarify", 1, 0.40, false, 2, Decision{Action: ActionA2, Reason: "answer_credit=0.400∈[0.30,0.50)：目标式澄清"}},
		{"below_clarify", 1, 0.20, false, 2, Decision{Action: ActionA4, Reason: "零合格证据或 answer_credit=0.200<0.30：fail-closed"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.Trigger(tc.gate, tc.ac, tc.conflict, tc.n); got != tc.want {
				t.Fatalf("Trigger() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLowestSignal(t *testing.T) {
	if got := LowestSignal(nil); got != "evidence" {
		t.Fatalf("空池期望 evidence，得 %q", got)
	}
	sigs := []Signal{
		{Fresh: 1, Auth: 1, ScopeFit: 1, Anchor: 1},
		{Fresh: 1, Auth: 1, ScopeFit: 1, Anchor: 0.2},
	}
	if got := LowestSignal(sigs); got != "anchor" {
		t.Fatalf("期望 anchor，得 %q", got)
	}
	if got := LowestSignal([]Signal{{Fresh: 0.1, Auth: 0.2, ScopeFit: 0.3, Anchor: 0.4}}); got != "fresh" {
		t.Fatalf("期望 fresh，得 %q", got)
	}
	if got := LowestSignal([]Signal{{Fresh: 0.1, Auth: 0.1, ScopeFit: 0.1, Anchor: 0.1}}); got != "fresh" {
		t.Fatalf("同分应保留 fresh/auth/scope/anchor 顺序，得 %q", got)
	}
	if got := LowestSignal([]Signal{{Fresh: 3, Auth: 3, ScopeFit: 3, Anchor: 3}}); got != "" {
		t.Fatalf("均值不低于初始 2.0 时应返回空串，得 %q", got)
	}
}
