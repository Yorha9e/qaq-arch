package policy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConvertLegacyConfigGolden(t *testing.T) {
	input, err := os.ReadFile(filepath.Join("testdata", "legacy-config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "legacy-profile.toml"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ConvertLegacyConfig(input, "legacy-default", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("legacy profile mismatch\n--- got ---\n%s--- want ---\n%s", got, want)
	}
}

func TestLegacyConfigToProfileLoads(t *testing.T) {
	input, err := os.ReadFile(filepath.Join("testdata", "legacy-config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	converted, err := ConvertLegacyConfig(input, "legacy-default", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "legacy-default.toml"), converted, 0o600); err != nil {
		t.Fatal(err)
	}
	loader, err := NewLoader(LoaderConfig{Dir: dir, DefaultProfile: "legacy-default"})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := loader.Resolve(context.Background(), "t1", "p1", "")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.TopK != 20 || snapshot.ContextBudget != 9 || snapshot.MinSim != 0.55 {
		t.Fatalf("unexpected retrieval profile: %+v", snapshot.Profile)
	}
	if snapshot.Recall.Dense != true || snapshot.Recall.BM25 || snapshot.Recall.Entity != true || snapshot.Recall.Title {
		t.Fatalf("unexpected recall switches: %+v", snapshot.Recall)
	}
	if snapshot.Recall.PerChannelK != 12 || snapshot.Recall.BM25K != 0 || snapshot.Recall.RRFK != 30 || snapshot.Recall.PoolCap != 25 || snapshot.Recall.BM25QualifiedRank != 4 {
		t.Fatalf("unexpected recall limits: %+v", snapshot.Recall)
	}
}

func TestLegacyConfigToProfileDefaults(t *testing.T) {
	profile, err := LegacyConfigToProfile([]byte("[llm]\nmodel = \"test\"\n"), "legacy-default")
	if err != nil {
		t.Fatal(err)
	}
	defaults := DefaultProfile()
	if profile.TopK != defaults.TopK || profile.ContextBudget != defaults.ContextBudget || profile.MinSim != defaults.MinSim || profile.Recall != defaults.Recall {
		t.Fatalf("legacy defaults = %+v, want %+v", profile, defaults)
	}
}

func TestLegacyContextBudgetUsesCreditPrecedence(t *testing.T) {
	tests := []struct {
		name   string
		config string
		want   int
	}{
		{name: "credit wins", config: "[retrieval]\ncontext_budget = 12\n[credit]\ncontext_budget = 9\n", want: 9},
		{name: "retrieval value is legacy dead code", config: "[retrieval]\ncontext_budget = 12\n", want: 6},
		{name: "default", config: "[retrieval]\n", want: 6},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			profile, err := LegacyConfigToProfile([]byte(test.config), "legacy-default")
			if err != nil {
				t.Fatal(err)
			}
			if profile.ContextBudget != test.want {
				t.Fatalf("context_budget = %d, want %d", profile.ContextBudget, test.want)
			}
		})
	}
}

func TestLegacyConfigRejectsInvalidPolicyFields(t *testing.T) {
	tests := []struct {
		name   string
		config string
		want   string
	}{
		{name: "unknown retrieval key", config: "[retrieval]\nunknown = 1\n", want: "unknown retrieval key"},
		{name: "unknown recall key", config: "[recall]\nunknown = 1\n", want: "unknown recall key"},
		{name: "unknown credit key", config: "[credit]\ncontext_budjet = 9\n", want: "unknown credit key"},
		{name: "duplicate key", config: "[retrieval]\ntop_k = 1\ntop_k = 2\n", want: "duplicate key"},
		{name: "wrong type", config: "[retrieval]\ntop_k = true\n", want: "top_k"},
		{name: "negative bm25 depth", config: "[recall]\nbm25_k = -1\n", want: "bm25_k must be non-negative"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := LegacyConfigToProfile([]byte(test.config), "legacy-default")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestConvertLegacyConfigRejectsInvalidIdentity(t *testing.T) {
	if _, err := ConvertLegacyConfig(nil, "bad id", "1.0.0"); err == nil {
		t.Fatal("invalid policy_id was accepted")
	}
	if _, err := ConvertLegacyConfig(nil, "legacy-default", "bad version"); err == nil {
		t.Fatal("invalid policy_version was accepted")
	}
}
