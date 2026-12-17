package governance

import (
	"fmt"
	"math"
)

// Signal is one evidence item's normalized credit signal.
type Signal struct {
	Fresh    float64
	Auth     float64
	ScopeFit float64
	Anchor   float64
	Conflict float64
}

// Params holds every coefficient used by credit-v1. A zero field means "use
// the legacy default", matching qaq-agent's NewCalculator behavior.
type Params struct {
	WFresh, WAuth, WScope, WAnchor        float64
	PenaltyConflict                       float64
	AlphaSim, BetaCredit                  float64
	BandAnswer, BandCaveat, BandClarify   float64
	AnswerWMax, AnswerWMean, AnswerWCount float64
	AnswerPenaltyConflict                 float64
}

// DefaultParams returns the frozen credit-v1 coefficients.
func DefaultParams() Params {
	return Params{
		WFresh:                0.30,
		WAuth:                 0.30,
		WScope:                0.25,
		WAnchor:               0.15,
		PenaltyConflict:       0.30,
		AlphaSim:              0.60,
		BetaCredit:            0.40,
		BandAnswer:            0.75,
		BandCaveat:            0.50,
		BandClarify:           0.30,
		AnswerWMax:            0.40,
		AnswerWMean:           0.40,
		AnswerWCount:          0.20,
		AnswerPenaltyConflict: 0.30,
	}
}

func (p *Params) withDefaults() {
	if p.WFresh == 0 {
		p.WFresh = 0.30
	}
	if p.WAuth == 0 {
		p.WAuth = 0.30
	}
	if p.WScope == 0 {
		p.WScope = 0.25
	}
	if p.WAnchor == 0 {
		p.WAnchor = 0.15
	}
	if p.PenaltyConflict == 0 {
		p.PenaltyConflict = 0.30
	}
	if p.AlphaSim == 0 {
		p.AlphaSim = 0.60
	}
	if p.BetaCredit == 0 {
		p.BetaCredit = 0.40
	}
	if p.BandAnswer == 0 {
		p.BandAnswer = 0.75
	}
	if p.BandCaveat == 0 {
		p.BandCaveat = 0.50
	}
	if p.BandClarify == 0 {
		p.BandClarify = 0.30
	}
	if p.AnswerWMax == 0 {
		p.AnswerWMax = 0.40
	}
	if p.AnswerWMean == 0 {
		p.AnswerWMean = 0.40
	}
	if p.AnswerWCount == 0 {
		p.AnswerWCount = 0.20
	}
	if p.AnswerPenaltyConflict == 0 {
		p.AnswerPenaltyConflict = 0.30
	}
}

// Calculator is the stateful compatibility wrapper around Params. Its zero
// value is usable and applies the same per-field defaults as NewCalculator.
type Calculator struct {
	Params
}

// NewCalculator copies params and fills every zero field with its legacy
// default. Later mutations of params do not affect the calculator.
func NewCalculator(params Params) *Calculator {
	params.withDefaults()
	return &Calculator{Params: params}
}

func (c *Calculator) effectiveParams() Params {
	params := c.Params
	params.withDefaults()
	return params
}

func clip(x, lo, hi float64) float64 {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}

// Evidence computes clip(sum(weight*signal) - conflict_penalty*conflict, 0, 1).
// The expression intentionally preserves the legacy accumulation order.
func (c *Calculator) Evidence(s Signal) float64 {
	p := c.effectiveParams()
	raw := p.WFresh*s.Fresh + p.WAuth*s.Auth + p.WScope*s.ScopeFit + p.WAnchor*s.Anchor -
		p.PenaltyConflict*s.Conflict
	return clip(raw, 0, 1)
}

// Answer computes answer credit. It deliberately does not clip the result.
func (c *Calculator) Answer(gate int, credits []float64, conflictFlag bool) float64 {
	p := c.effectiveParams()
	n := len(credits)
	if n == 0 {
		if conflictFlag {
			return -p.AnswerPenaltyConflict
		}
		return 0
	}
	maxC := credits[0]
	sum := 0.0
	for _, x := range credits {
		if x > maxC {
			maxC = x
		}
		sum += x
	}
	mean := sum / float64(n)
	countTerm := math.Min(1.0, float64(n)/3.0)
	agg := p.AnswerWMax*maxC + p.AnswerWMean*mean + p.AnswerWCount*countTerm
	out := float64(gate) * agg
	if conflictFlag {
		out -= p.AnswerPenaltyConflict
	}
	return out
}

// NormalizeSims applies legacy min-max normalization. Empty input returns nil;
// an empty or degenerate range returns 0.5 for every item.
func NormalizeSims(sims []float64) []float64 {
	if len(sims) == 0 {
		return nil
	}
	min, max := sims[0], sims[0]
	for _, s := range sims[1:] {
		if s < min {
			min = s
		}
		if s > max {
			max = s
		}
	}
	out := make([]float64, len(sims))
	if max-min < 1e-12 {
		for i := range out {
			out[i] = 0.5
		}
		return out
	}
	for i, s := range sims {
		out[i] = (s - min) / (max - min)
	}
	return out
}

// Fuse combines normalized similarity and evidence credit.
func (c *Calculator) Fuse(normSim, evCredit float64) float64 {
	p := c.effectiveParams()
	return p.AlphaSim*normSim + p.BetaCredit*evCredit
}

// Decision is a credit trigger result.
type Decision struct {
	Action       string
	Reason       string
	LowestSignal string
}

// Trigger applies hard triggers first and then the answer-credit bands.
func (c *Calculator) Trigger(gate int, answerCredit float64, conflictFlag bool, numEvidence int) Decision {
	p := c.effectiveParams()
	if gate == 0 {
		return Decision{Action: ActionA2, Reason: "attribution_gate=0：归属未确认，先澄清项目"}
	}
	if conflictFlag {
		return Decision{Action: ActionA3, Reason: "引用证据间存在未消解冲突：双面呈现求确认"}
	}
	if numEvidence == 0 || answerCredit < p.BandClarify {
		return Decision{Action: ActionA4, Reason: fmt.Sprintf("零合格证据或 answer_credit=%.3f<%.2f：fail-closed", answerCredit, p.BandClarify)}
	}
	switch {
	case answerCredit >= p.BandAnswer:
		return Decision{Action: ActionA0, Reason: fmt.Sprintf("answer_credit=%.3f≥%.2f：直接作答", answerCredit, p.BandAnswer)}
	case answerCredit >= p.BandCaveat:
		return Decision{Action: ActionA1, Reason: fmt.Sprintf("answer_credit=%.3f∈[%.2f,%.2f)：带保留+补检索", answerCredit, p.BandCaveat, p.BandAnswer)}
	default:
		return Decision{Action: ActionA2, Reason: fmt.Sprintf("answer_credit=%.3f∈[%.2f,%.2f)：目标式澄清", answerCredit, p.BandClarify, p.BandCaveat)}
	}
}

// LowestSignal returns the dimension with the lowest pool mean. Ties retain
// the legacy dimension order: fresh, auth, scope, anchor.
func LowestSignal(sigs []Signal) string {
	if len(sigs) == 0 {
		return "evidence"
	}
	dims := []struct {
		name string
		get  func(Signal) float64
	}{
		{"fresh", func(s Signal) float64 { return s.Fresh }},
		{"auth", func(s Signal) float64 { return s.Auth }},
		{"scope", func(s Signal) float64 { return s.ScopeFit }},
		{"anchor", func(s Signal) float64 { return s.Anchor }},
	}
	lowest := ""
	lowestVal := 2.0
	for _, d := range dims {
		sum := 0.0
		for _, s := range sigs {
			sum += d.get(s)
		}
		avg := sum / float64(len(sigs))
		if avg < lowestVal {
			lowestVal = avg
			lowest = d.name
		}
	}
	return lowest
}

// Params methods make the immutable parameter value directly usable while
// Calculator remains the compatibility wrapper for the old API shape.
func (p Params) Evidence(s Signal) float64 {
	c := Calculator{Params: p}
	return c.Evidence(s)
}

func (p Params) Answer(gate int, credits []float64, conflictFlag bool) float64 {
	c := Calculator{Params: p}
	return c.Answer(gate, credits, conflictFlag)
}

func (p Params) Fuse(normSim, evCredit float64) float64 {
	c := Calculator{Params: p}
	return c.Fuse(normSim, evCredit)
}

func (p Params) Trigger(gate int, answerCredit float64, conflictFlag bool, numEvidence int) Decision {
	c := Calculator{Params: p}
	return c.Trigger(gate, answerCredit, conflictFlag, numEvidence)
}
