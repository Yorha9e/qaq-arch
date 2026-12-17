package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func writeProfile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name+".toml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestResolveMergesAndHashes(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", `schema_version = "1"
policy_id = "default"
search_inline_text_max_chars = 0
top_k = 20
[recall]
dense = true
bm25 = true
per_channel_k = 20
`)
	writeProfile(t, dir, "tenant", `schema_version = "1"
policy_id = "tenant"
policy_version = "v2"
top_k = 15
[recall]
dense = false
bm25_k = 7
`)
	writeProfile(t, dir, "project", `schema_version = "1"
policy_id = "project"
search_inline_text_max_chars = 1200
top_k = 8
[feedback]
enabled = false
`)
	loader, err := NewLoader(LoaderConfig{
		Dir:             dir,
		DefaultProfile:  "default",
		TenantProfiles:  map[string]string{"t1": "tenant"},
		ProjectProfiles: map[string]string{"t1/p1": "project"},
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := loader.Resolve(context.Background(), "t1", "p1", "")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.TopK != 8 || snapshot.SearchInlineTextMaxChars != 1200 || snapshot.Recall.Dense || snapshot.Recall.BM25K != 7 || snapshot.FeedbackEnabled {
		t.Fatalf("unexpected merged profile: %+v", snapshot.Profile)
	}
	if snapshot.PolicyID != "default" || snapshot.PolicyVersion != "v2" {
		t.Fatalf("unexpected identity: %+v", snapshot)
	}
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(snapshot.ConfigHash) {
		t.Fatalf("invalid config hash %q", snapshot.ConfigHash)
	}
	again, err := loader.Resolve(context.Background(), "t1", "p1", "")
	if err != nil {
		t.Fatal(err)
	}
	if again.ConfigHash != snapshot.ConfigHash {
		t.Fatal("config hash is not deterministic")
	}

	proto := snapshot.ToProto()
	if proto.GetTopK() != 8 || proto.GetRecallPolicy().GetBm25K() != 7 || proto.GetConfigHash() != snapshot.ConfigHash {
		t.Fatalf("unexpected protobuf snapshot: %+v", proto)
	}
}

func TestDefaultDoesNotTruncateAndExplicitZeroOverrides(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", `schema_version = "1"
policy_id = "default"
search_inline_text_max_chars = 0
`)
	writeProfile(t, dir, "tenant", `schema_version = "1"
policy_id = "tenant"
search_inline_text_max_chars = 500
`)
	writeProfile(t, dir, "project", `schema_version = "1"
policy_id = "project"
search_inline_text_max_chars = 0
`)
	loader, err := NewLoader(LoaderConfig{
		Dir:             dir,
		DefaultProfile:  "default",
		TenantProfiles:  map[string]string{"t": "tenant"},
		ProjectProfiles: map[string]string{"t/p": "project"},
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := loader.Resolve(context.Background(), "t", "p", "")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.SearchInlineTextMaxChars != 0 {
		t.Fatalf("explicit zero did not override tenant value: %d", snapshot.SearchInlineTextMaxChars)
	}
}

func TestReloadIsAtomic(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", `schema_version = "1"
policy_id = "default"
top_k = 20
`)
	loader, err := NewLoader(LoaderConfig{Dir: dir, DefaultProfile: "default"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := loader.Resolve(context.Background(), "t", "", "")
	if err != nil {
		t.Fatal(err)
	}

	writeProfile(t, dir, "default", `schema_version = "1"
policy_id = "default"
top_k = -1
`)
	if err := loader.Reload(context.Background()); err == nil {
		t.Fatal("invalid reload succeeded")
	}
	after, err := loader.Resolve(context.Background(), "t", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if after.ConfigHash != before.ConfigHash || after.TopK != 20 {
		t.Fatal("failed reload replaced the active profile")
	}

	writeProfile(t, dir, "default", `schema_version = "1"
policy_id = "default"
top_k = 9
`)
	if err := loader.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	updated, err := loader.Resolve(context.Background(), "t", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if updated.TopK != 9 || updated.ConfigHash == before.ConfigHash {
		t.Fatalf("valid reload was not published: %+v", updated)
	}
}

func TestResolveRejectsUnknownPolicyAndMissingTenant(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", "schema_version = \"1\"\npolicy_id = \"default\"\n")
	loader, err := NewLoader(LoaderConfig{Dir: dir, DefaultProfile: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loader.Resolve(context.Background(), "t", "", "missing"); err == nil || !strings.Contains(err.Error(), "unknown policy_id") {
		t.Fatalf("unknown policy error = %v", err)
	}
	if _, err := loader.Resolve(context.Background(), "", "", ""); err == nil {
		t.Fatal("empty tenant was accepted")
	}
}

func TestDefaultProfileLegacyValues(t *testing.T) {
	profile := DefaultProfile()
	if profile.SearchInlineTextMaxChars != 0 || profile.TopK != 20 || !profile.Recall.Dense || profile.Recall.RRFK != 60 {
		t.Fatalf("unexpected defaults: %+v", profile)
	}
}

func TestSnapshotJSONMatchesSchema(t *testing.T) {
	schemaDir := filepath.Join("..", "..", "api", "schemas")
	compiler := jsonschema.NewCompiler()
	for _, name := range []string{"common.schema.json", "policy-snapshot.schema.json"} {
		data, err := os.ReadFile(filepath.Join(schemaDir, name))
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		var document any
		if err := decoder.Decode(&document); err != nil {
			t.Fatal(err)
		}
		if err := compiler.AddResource(name, document); err != nil {
			t.Fatal(err)
		}
	}
	schema, err := compiler.Compile("policy-snapshot.schema.json")
	if err != nil {
		t.Fatal(err)
	}

	snapshot := Snapshot{
		Profile:       DefaultProfile(),
		TenantID:      "tenant-a",
		ProjectID:     "project-a",
		PolicyVersion: "1.0.0",
		ConfigHash:    strings.Repeat("a", 64),
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(value); err != nil {
		t.Fatalf("snapshot JSON does not match schema: %v\n%s", err, encoded)
	}
}

func TestValidateProfileRejectsNonFiniteFloats(t *testing.T) {
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		profile := DefaultProfile()
		profile.MinSim = value
		if err := validateProfile(profile); err == nil {
			t.Fatalf("min_sim %v was accepted", value)
		}
		profile = DefaultProfile()
		profile.Recall.BM25Theta = value
		if err := validateProfile(profile); err == nil {
			t.Fatalf("bm25_theta %v was accepted", value)
		}
	}
}

func TestProfileAcceptsIntegerFloatKnobs(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", `schema_version = "1"
policy_id = "default"
min_sim = 0
[recall]
bm25_theta = 1
`)
	loader, err := NewLoader(LoaderConfig{Dir: dir, DefaultProfile: "default"})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := loader.Resolve(context.Background(), "t1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.MinSim != 0 || snapshot.Recall.BM25Theta != 1 {
		t.Fatalf("integer float knobs = min_sim:%v bm25_theta:%v", snapshot.MinSim, snapshot.Recall.BM25Theta)
	}
}

func TestResolvePreservesSelectedPolicyIDAndHashIdentity(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "default", "schema_version = \"1\"\npolicy_id = \"default\"\n")
	writeProfile(t, dir, "tenant-a", "schema_version = \"1\"\npolicy_id = \"tenant-a\"\n")
	writeProfile(t, dir, "tenant-b", "schema_version = \"1\"\npolicy_id = \"tenant-b\"\n")
	loader, err := NewLoader(LoaderConfig{Dir: dir, DefaultProfile: "default"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := loader.Resolve(context.Background(), "t1", "", "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := loader.Resolve(context.Background(), "t1", "", "tenant-b")
	if err != nil {
		t.Fatal(err)
	}
	if a.PolicyID != "tenant-a" || b.PolicyID != "tenant-b" {
		t.Fatalf("policy identities = %q/%q", a.PolicyID, b.PolicyID)
	}
	if a.ConfigHash == b.ConfigHash {
		t.Fatal("profiles differing only by policy_id share a config hash")
	}
}

func TestDefaultProfileConfigHashGolden(t *testing.T) {
	got, err := configHash(DefaultProfile())
	if err != nil {
		t.Fatal(err)
	}
	const want = "05812406a127f988d2ebb8eaa59c88bfa459a517b76cb1ca4f79cd27fce2a980"
	if got != want {
		t.Fatalf("config hash = %s, want %s", got, want)
	}
}
