package governance

import "testing"

func TestAuthFor(t *testing.T) {
	cases := []struct {
		src   string
		alias bool
		want  float64
	}{
		{SourceFormal, false, 1.0},
		{SourceProjectDoc, false, 0.9},
		{SourceMeeting, false, 0.7},
		{SourceChat, false, 0.5},
		{SourceMeeting, true, 0.63},
		{SourceFormal, true, 0.9},
		{"unknown", false, 0.5},
		{"unknown", true, 0.45},
		{"FORMAL", false, 0.5},
	}
	for _, c := range cases {
		if got := AuthFor(c.src, c.alias); got != c.want {
			t.Errorf("AuthFor(%q,%v) 期望 %.2f，得 %.2f", c.src, c.alias, c.want, got)
		}
	}
}

func TestFreshFor(t *testing.T) {
	cases := map[string]float64{
		StatusActive: 1.0, StatusPending: 0.6, StatusHistorical: 0.25,
		StatusDeprecated: 0.0, "unknown": 0.6, "ACTIVE": 0.6, " active ": 0.6,
	}
	for status, want := range cases {
		if got := FreshFor(status); got != want {
			t.Errorf("FreshFor(%q) = %v, want %v", status, got, want)
		}
	}
}

func TestAnchorFor(t *testing.T) {
	cases := map[string]float64{
		AnchorResolved: 1.0, AnchorDrifted: 0.6, AnchorUnknown: 0.6,
		AnchorUnresolved: 0.0, "unknown-state": 0.0, "RESOLVED": 0.0,
	}
	for state, want := range cases {
		if got := AnchorFor(state); got != want {
			t.Errorf("AnchorFor(%q) = %v, want %v", state, got, want)
		}
	}
}

func TestQualifiedForSharedGate(t *testing.T) {
	newHit := QualifiedInput{Sim: 0.4, MatchedBy: []string{"entity"}, Qualified: true}
	if !QualifiedFor(newHit, 0.55, QualModeBeta) {
		t.Fatal("beta 模式：service Qualified 必须覆盖 raw sim")
	}
	if QualifiedFor(newHit, 0.55, QualModeLegacy) {
		t.Fatal("legacy 模式：必须逐字保持旧 benchmark 口径（raw sim>=min_sim）")
	}
	oldHit := QualifiedInput{Sim: 0.4}
	if QualifiedFor(oldHit, 0.55, QualModeBeta) || QualifiedFor(oldHit, 0.55, QualModeLegacy) {
		t.Fatal("legacy hit 必须回退 min_sim")
	}
	oldHit.Sim = 0.55
	if !QualifiedFor(oldHit, 0.55, QualModeLegacy) || !QualifiedFor(oldHit, 0.55, QualModeBeta) {
		t.Fatal("legacy 边界必须含等号")
	}
	rejected := QualifiedInput{Sim: 0.9, MatchedBy: []string{"dense"}, Qualified: false}
	if QualifiedFor(rejected, 0.55, QualModeBeta) {
		t.Fatal("beta 模式必须尊重服务端 Qualified=false")
	}
	if !QualifiedFor(rejected, 0.55, QualModeLegacy) {
		t.Fatal("legacy 模式只看 raw sim（保持旧口径）")
	}
	if QualifiedFor(newHit, 0.55, QualMode("unknown")) {
		t.Fatal("未知 mode 回退 raw sim 时不得采信 service Qualified")
	}
	if !QualifiedFor(rejected, 0.55, QualMode("unknown")) {
		t.Fatal("未知 mode 必须按 raw sim 放行")
	}
}

func TestParseQualMode(t *testing.T) {
	if m, err := ParseQualMode(""); err != nil || m != QualModeLegacy {
		t.Fatalf("缺省必须是 legacy（冻结面优先）：%v %v", m, err)
	}
	if m, err := ParseQualMode(" BETA "); err != nil || m != QualModeBeta {
		t.Fatalf("beta 解析失败：%v %v", m, err)
	}
	if m, err := ParseQualMode(" LEGACY "); err != nil || m != QualModeLegacy {
		t.Fatalf("legacy 解析失败：%v %v", m, err)
	}
	if _, err := ParseQualMode("weird"); err == nil || err.Error() != `signals: unknown qualification mode "weird" (want legacy|beta)` {
		t.Fatalf("未知模式错误不匹配: %v", err)
	}
}

func TestScopeFitFor(t *testing.T) {
	if ScopeFitFor("project:proj-alpha", "proj-alpha") != 1.0 {
		t.Error("精确项目域应 1.0")
	}
	if ScopeFitFor(ScopeGlobal, "proj-alpha") != 0.7 {
		t.Error("通用应 0.7")
	}
	if ScopeFitFor("org:platform", "proj-alpha") != 0.4 {
		t.Error("邻域应 0.4")
	}
}

func TestScopeFitForProjectsMultiDomain(t *testing.T) {
	if got := ScopeFitForProjects("project:jira", []string{"github", "jira"}); got != 1.0 {
		t.Errorf("命中任一域应 1.0，得 %.2f", got)
	}
	if got := ScopeFitForProjects("project:linear", []string{"github", "jira"}); got != 0.4 {
		t.Errorf("非同域应 0.4，得 %.2f", got)
	}
	if got := ScopeFitForProjects(ScopeGlobal, []string{"github"}); got != 0.7 {
		t.Errorf("global 应 0.7，得 %.2f", got)
	}
	if got := ScopeFitForProjects("project:jira", nil); got != 0.4 {
		t.Errorf("空对照项必须按邻域 0.4（不得判 1.0），得 %.2f", got)
	}
	for _, scope := range []string{ScopeGlobal, "project:alpha", "org:x", "project:"} {
		for _, q := range []string{"alpha", "", "beta"} {
			if ScopeFitFor(scope, q) != ScopeFitForProjects(scope, []string{q}) {
				t.Fatalf("ScopeFitFor 与 ScopeFitForProjects 口径不一致：scope=%q q=%q", scope, q)
			}
		}
	}
}
