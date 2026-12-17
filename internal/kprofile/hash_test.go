package kprofile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigHashGoldens(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{
			path: filepath.Join("..", "..", "deploy", "knowledge-profiles", "engineering_v1.toml"),
			want: "41105cee2e28176b99cab0d8bb57cb8be730acf96bd6fe4f38ce7259b3aa1a5e",
		},
		{
			path: filepath.Join("..", "..", "deploy", "knowledge-profiles", "product_ops_v1.toml"),
			want: "213190b84f86b74310d9a1759533128989e9e7dc1ab1c8c845c83dcac8b1eaef",
		},
		{
			path: filepath.Join("testdata", "knowledge-profile.template.toml"),
			want: "0a8fde8011394c8911d1b43acafceb216a920e97c5d14d541b5cbe4b515fcd83",
		},
	}
	for _, test := range tests {
		snapshot, err := CompileFile(test.path)
		if err != nil {
			t.Fatal(err)
		}
		if snapshot.ConfigHash != test.want {
			t.Fatalf("%s config hash = %s, want %s", test.path, snapshot.ConfigHash, test.want)
		}
	}
}

func TestConfigHashIsStableAndExcludesAuditIdentity(t *testing.T) {
	path := filepath.Join("..", "..", "deploy", "knowledge-profiles", "engineering_v1.toml")
	first, err := CompileFile(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := CompileFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if first.ConfigHash != second.ConfigHash {
		t.Fatalf("unstable hash: %s != %s", first.ConfigHash, second.ConfigHash)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changedDescription, err := Compile([]byte(strings.Replace(
		string(data),
		`description = "Legacy-compatible engineering document governance profile."`,
		`description = "description is audit-only"`,
		1,
	)))
	if err != nil {
		t.Fatal(err)
	}
	if changedDescription.ConfigHash != first.ConfigHash {
		t.Fatalf("description changed hash: %s != %s", changedDescription.ConfigHash, first.ConfigHash)
	}

	changed := cloneSnapshot(first)
	changed.ProfileVersion = "9.9.9"
	changed.TenantID = "tenant-a"
	changed.ProjectID = "project-a"
	hash, err := ConfigHash(changed)
	if err != nil {
		t.Fatal(err)
	}
	if hash != first.ConfigHash {
		t.Fatalf("excluded fields changed hash: %s != %s", hash, first.ConfigHash)
	}
}

func TestConfigHashCoversEveryConfigurationGroup(t *testing.T) {
	path := filepath.Join("..", "..", "deploy", "knowledge-profiles", "engineering_v1.toml")
	base, err := CompileFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]func(*Snapshot){
		"schema version": func(s *Snapshot) { s.SchemaVersion = "2" },
		"profile id":     func(s *Snapshot) { s.ProfileID = "other_v1" },
		"visibility":     func(s *Snapshot) { s.HiddenFields = append(s.HiddenFields, "repo") },
		"mapping":        func(s *Snapshot) { s.FieldMappings["extra"] = "status" },
		"status mapping": func(s *Snapshot) { s.StatusMapping["extra"] = "active" },
		"timeline":       func(s *Snapshot) { s.Timeline.DistanceBands[0].Multiplier = 0.5 },
		"liveness":       func(s *Snapshot) { s.Liveness.RuleVersion = "business-liveness-v1" },
		"credit":         func(s *Snapshot) { s.Credit.AnchorSource = "source_precision" },
		"defaults":       func(s *Snapshot) { s.Defaults.UnknownFresh = 0.7 },
		"compatibility":  func(s *Snapshot) { s.Compatibility.LegacySync = false },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			changed := cloneSnapshot(base)
			mutate(changed)
			hash, err := ConfigHash(changed)
			if err != nil {
				t.Fatal(err)
			}
			if hash == base.ConfigHash {
				t.Fatal("covered configuration group did not change hash")
			}
		})
	}
}

func TestConfigHashNormalizesNilAndEmptyCollections(t *testing.T) {
	left := &Snapshot{SchemaVersion: "1", ProfileID: "hash_v1"}
	right := &Snapshot{
		SchemaVersion:   "1",
		ProfileID:       "hash_v1",
		VisibleFields:   []string{},
		HiddenFields:    []string{},
		ProtectedFields: []string{},
		FieldMappings:   map[string]string{},
		StatusMapping:   map[string]string{},
		Timeline: TimelineConfig{
			EntityKey:     []string{},
			EventTypes:    []string{},
			DistanceBands: []DistanceBand{},
		},
		Liveness: LivenessConfig{Priority: []string{}, Rules: map[string]string{}},
	}
	leftHash, err := ConfigHash(left)
	if err != nil {
		t.Fatal(err)
	}
	rightHash, err := ConfigHash(right)
	if err != nil {
		t.Fatal(err)
	}
	if leftHash != rightHash {
		t.Fatalf("nil/empty normalization differs: %s != %s", leftHash, rightHash)
	}
}

func TestConfigHashIsIndependentOfMapInsertionOrder(t *testing.T) {
	left := &Snapshot{
		SchemaVersion: "1",
		ProfileID:     "hash_v1",
		FieldMappings: map[string]string{"a": "status", "b": "source_type"},
	}
	right := &Snapshot{
		SchemaVersion: "1",
		ProfileID:     "hash_v1",
		FieldMappings: map[string]string{},
	}
	right.FieldMappings["b"] = "source_type"
	right.FieldMappings["a"] = "status"
	leftHash, err := ConfigHash(left)
	if err != nil {
		t.Fatal(err)
	}
	rightHash, err := ConfigHash(right)
	if err != nil {
		t.Fatal(err)
	}
	if leftHash != rightHash {
		t.Fatalf("map order changed hash: %s != %s", leftHash, rightHash)
	}
}
