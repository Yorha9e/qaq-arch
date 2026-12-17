package kprofile

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func minimalProfile(id, version string) string {
	return "schema_version = \"1\"\n" +
		"profile_id = \"" + id + "\"\n" +
		"profile_version = \"" + version + "\"\n" +
		"profile_kind = \"governance\"\n" +
		"description = \"test profile\"\n"
}

func writeProfile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name+".toml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func compileContent(t *testing.T, content string) (*Snapshot, error) {
	t.Helper()
	return Compile([]byte(content))
}

func TestDeliveryTemplatesCompile(t *testing.T) {
	tests := []struct {
		path string
		id   string
	}{
		{path: filepath.Join("..", "..", "deploy", "knowledge-profiles", "engineering_v1.toml"), id: "engineering_v1"},
		{path: filepath.Join("..", "..", "deploy", "knowledge-profiles", "product_ops_v1.toml"), id: "product_ops_v1"},
		{path: filepath.Join("testdata", "knowledge-profile.template.toml"), id: "example_v1"},
	}
	hashPattern := regexp.MustCompile(`^[a-f0-9]{64}$`)
	for _, test := range tests {
		t.Run(test.id, func(t *testing.T) {
			snapshot, err := CompileFile(test.path)
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.ProfileID != test.id || snapshot.SchemaVersion != "1" {
				t.Fatalf("unexpected identity: %+v", snapshot)
			}
			if !hashPattern.MatchString(snapshot.ConfigHash) {
				t.Fatalf("invalid config hash %q", snapshot.ConfigHash)
			}
			t.Logf("config_hash=%s", snapshot.ConfigHash)
			if len(snapshot.Timeline.DistanceBands) != 4 {
				t.Fatalf("distance bands = %+v", snapshot.Timeline.DistanceBands)
			}
		})
	}
}

func TestCompileRejectsUnknownAndMissingFields(t *testing.T) {
	tests := map[string]string{
		"unknown root":        minimalProfile("valid_v1", "1.0.0") + "mystery = true\n",
		"unknown table field": minimalProfile("valid_v1", "1.0.0") + "[visibility]\nhide = []\nunknown = []\n",
		"unknown band field":  minimalProfile("valid_v1", "1.0.0") + "[[timeline.distance_bands]]\nmax = 0\nmultiplier = 1.0\nunknown = true\n",
		"wrong root type":     strings.Replace(minimalProfile("valid_v1", "1.0.0"), `schema_version = "1"`, "schema_version = 1", 1),
		"wrong table type":    minimalProfile("valid_v1", "1.0.0") + "visibility = []\n",
	}
	for _, field := range []string{"schema_version", "profile_id", "profile_version", "profile_kind", "description"} {
		var content strings.Builder
		for _, line := range strings.Split(minimalProfile("valid_v1", "1.0.0"), "\n") {
			if strings.HasPrefix(line, field+" =") {
				continue
			}
			content.WriteString(line)
			content.WriteByte('\n')
		}
		tests["missing "+field] = content.String()
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := compileContent(t, content); err == nil {
				t.Fatal("invalid profile was accepted")
			}
		})
	}
}

func TestCompileRejectsInvalidIdentity(t *testing.T) {
	for _, test := range []struct {
		name    string
		id      string
		version string
	}{
		{name: "uppercase id", id: "Engineering_v1", version: "1.0.0"},
		{name: "slash id", id: "engineering/v1", version: "1.0.0"},
		{name: "leading punctuation id", id: "_engineering", version: "1.0.0"},
		{name: "empty version", id: "engineering_v1", version: ""},
		{name: "space version", id: "engineering_v1", version: "1.0.0 beta"},
		{name: "slash version", id: "engineering_v1", version: "1/0/0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := compileContent(t, minimalProfile(test.id, test.version)); err == nil {
				t.Fatal("invalid identity was accepted")
			}
		})
	}
}

func TestCompileRejectsUnsupportedSchemaAndKind(t *testing.T) {
	for name, content := range map[string]string{
		"schema": strings.Replace(minimalProfile("valid_v1", "1.0.0"), `schema_version = "1"`, `schema_version = "2"`, 1),
		"kind":   strings.Replace(minimalProfile("valid_v1", "1.0.0"), `profile_kind = "governance"`, `profile_kind = "retrieval"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := compileContent(t, content); err == nil {
				t.Fatal("unsupported schema or kind was accepted")
			}
		})
	}
}

func TestCompileAllowsOmittedOptionalTables(t *testing.T) {
	snapshot, err := compileContent(t, minimalProfile("minimal_v1", "1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ProfileID != "minimal_v1" || snapshot.ConfigHash == "" {
		t.Fatalf("unexpected minimal snapshot: %+v", snapshot)
	}
}

func TestCompileRejectsVisibilityAndMappingViolations(t *testing.T) {
	tests := map[string]string{
		"hide protect intersection": minimalProfile("valid_v1", "1.0.0") + "[visibility]\nhide = [\"status\"]\nprotect = [\"status\"]\n",
		"unknown hidden field":      minimalProfile("valid_v1", "1.0.0") + "[visibility]\nhide = [\"not_a_field\"]\n",
		"unknown mapping target":    minimalProfile("valid_v1", "1.0.0") + "[mapping]\nsource = \"not_a_field\"\n",
		"duplicate mapping target":  minimalProfile("valid_v1", "1.0.0") + "[mapping]\nsource_type = \"authority\"\nalias = \"authority\"\n",
		"credit target":             minimalProfile("valid_v1", "1.0.0") + "[mapping]\nsource = \"credit\"\n",
		"trust target":              minimalProfile("valid_v1", "1.0.0") + "[mapping]\nsource = \"trust_score\"\n",
		"freshness target":          minimalProfile("valid_v1", "1.0.0") + "[mapping]\nsource = \"freshness_score\"\n",
		"recorded effective":        minimalProfile("valid_v1", "1.0.0") + "[mapping]\nrecorded_at = \"effective_at\"\n",
		"meeting confirmed":         minimalProfile("valid_v1", "1.0.0") + "[mapping]\nmeeting_date = \"confirmed_at\"\n",
		"invalid status":            minimalProfile("valid_v1", "1.0.0") + "[status_mapping]\nsource = \"current\"\n",
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := compileContent(t, content); err == nil {
				t.Fatal("invalid profile was accepted")
			}
		})
	}
}

func TestCompileRejectsInvalidTimelineBands(t *testing.T) {
	tests := map[string]struct {
		bands string
	}{
		"out of order":          {bands: "[[timeline.distance_bands]]\nmax = 2\nmultiplier = 1.0\n[[timeline.distance_bands]]\nmax = 0\nmultiplier = 0.9\n"},
		"overlap":               {bands: "[[timeline.distance_bands]]\nmax = 2\nmultiplier = 1.0\n[[timeline.distance_bands]]\nmax = 2\nmultiplier = 0.9\n"},
		"unbounded early":       {bands: "[[timeline.distance_bands]]\nmax = -1\nmultiplier = 0.9\n[[timeline.distance_bands]]\nmax = 5\nmultiplier = 0.6\n"},
		"negative max":          {bands: "[[timeline.distance_bands]]\nmax = -2\nmultiplier = 0.9\n"},
		"int32 overflow":        {bands: "[[timeline.distance_bands]]\nmax = 2147483648\nmultiplier = 0.9\n"},
		"multiplier high":       {bands: "[[timeline.distance_bands]]\nmax = 0\nmultiplier = 1.1\n"},
		"multiplier low":        {bands: "[[timeline.distance_bands]]\nmax = 0\nmultiplier = -0.1\n"},
		"multiplier increasing": {bands: "[[timeline.distance_bands]]\nmax = 0\nmultiplier = 0.8\n[[timeline.distance_bands]]\nmax = 2\nmultiplier = 0.9\n"},
		"multiplier nan":        {bands: "[[timeline.distance_bands]]\nmax = 0\nmultiplier = nan\n"},
		"multiplier inf":        {bands: "[[timeline.distance_bands]]\nmax = 0\nmultiplier = inf\n"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			content := minimalProfile("valid_v1", "1.0.0") + "[timeline]\nenabled = true\n" + test.bands
			if _, err := compileContent(t, content); err == nil {
				t.Fatal("invalid timeline was accepted")
			}
		})
	}
}

func TestCompileAllowsMaxInt32DistanceBand(t *testing.T) {
	snapshot, err := compileContent(t, minimalProfile("valid_v1", "1.0.0")+
		"[timeline]\nenabled = true\n[[timeline.distance_bands]]\nmax = 2147483647\nmultiplier = 1.0\n")
	if err != nil {
		t.Fatal(err)
	}
	got := snapshot.ToProto().Timeline.DistanceBands[0].Max
	if got != 2147483647 {
		t.Fatalf("distance band max = %d, want MaxInt32", got)
	}
}

func validLivenessTable() string {
	return `[liveness]
rule_version = "liveness-v1"
priority = ["not_covered", "conflict", "stale", "suspect", "current", "stable", "unknown"]
stable_requires_human = true
[liveness.rules]
not_covered = "no_timeline_or_governance_signal"
conflict = "unresolved_current_candidates"
stale = "superseded_or_deprecated_or_historical"
suspect = "proposed_or_pending_or_overdue"
current = "confirmed_and_effective"
stable = "human_confirmed_with_review_evidence"
unknown = "insufficient_evidence"
`
}

func TestCompileRejectsInvalidLiveness(t *testing.T) {
	valid := validLivenessTable()
	tests := map[string]string{
		"rule version":       strings.Replace(valid, "liveness-v1", "liveness-v2", 1),
		"priority missing":   strings.Replace(valid, `"conflict", `, "", 1),
		"priority duplicate": strings.Replace(valid, `"conflict"`, `"stale"`, 1),
		"priority order":     strings.Replace(valid, `"conflict", "stale"`, `"stale", "conflict"`, 1),
		"human stable":       strings.Replace(valid, "stable_requires_human = true", "stable_requires_human = false", 1),
		"rule missing":       strings.Replace(valid, "unknown = \"insufficient_evidence\"\n", "", 1),
		"rule value":         strings.Replace(valid, "insufficient_evidence", "anything_else", 1),
		"rule unknown":       valid + "extra = \"unknown_rule\"\n",
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := compileContent(t, minimalProfile("valid_v1", "1.0.0")+content); err == nil {
				t.Fatal("invalid liveness was accepted")
			}
		})
	}
}

func validCreditAndDefaults() string {
	return `[credit]
formula = "credit-v1"
fresh_source = "entry_status"
auth_source = "source_type"
scope_source = "project_scope"
anchor_source = "anchor_state"
conflict_source = "relation"
[defaults]
missing_coverage = "NOT_COVERED"
unknown_fresh = 0.6
`
}

func TestCompileRejectsInvalidCreditAndDefaults(t *testing.T) {
	valid := validCreditAndDefaults()
	tests := map[string]string{
		"formula":          strings.Replace(valid, "credit-v1", "credit-v2", 1),
		"fresh source":     strings.Replace(valid, `fresh_source = "entry_status"`, `fresh_source = "git"`, 1),
		"auth source":      strings.Replace(valid, `auth_source = "source_type"`, `auth_source = "owner"`, 1),
		"scope source":     strings.Replace(valid, `scope_source = "project_scope"`, `scope_source = "tenant"`, 1),
		"anchor source":    strings.Replace(valid, `anchor_source = "anchor_state"`, `anchor_source = "commit"`, 1),
		"conflict source":  strings.Replace(valid, `conflict_source = "relation"`, `conflict_source = "status"`, 1),
		"missing coverage": strings.Replace(valid, `missing_coverage = "NOT_COVERED"`, `missing_coverage = "UNKNOWN"`, 1),
		"unknown low":      strings.Replace(valid, "unknown_fresh = 0.6", "unknown_fresh = -0.1", 1),
		"unknown high":     strings.Replace(valid, "unknown_fresh = 0.6", "unknown_fresh = 1.1", 1),
		"unknown nan":      strings.Replace(valid, "unknown_fresh = 0.6", "unknown_fresh = nan", 1),
		"unknown inf":      strings.Replace(valid, "unknown_fresh = 0.6", "unknown_fresh = inf", 1),
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := compileContent(t, minimalProfile("valid_v1", "1.0.0")+content); err == nil {
				t.Fatal("invalid credit/defaults config was accepted")
			}
		})
	}
}
