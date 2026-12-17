package plugin

import (
	"reflect"
	"strings"
	"testing"
)

func validManifest() Manifest {
	return Manifest{
		SchemaVersion:     SupportedManifestSchemaVersion,
		Name:              "knowledge-plugin",
		Version:           "1.2.3",
		Description:       "Governed knowledge tools",
		Transports:        []string{"mcp", "http"},
		ToolSchemaVersion: SupportedToolSchemaVersion,
		Capabilities: []Capability{
			CapabilitySearchKnowledge,
			CapabilityResolveSource,
			CapabilityFeedback,
			CapabilityUploadKnowledgePackage,
		},
		RequiredScopes: []string{
			"knowledge:read",
			"feedback:write",
			"upload:write",
			"jobs:read",
		},
	}
}

func TestHandshakeExposesOnlyFourBusinessTools(t *testing.T) {
	core, err := Handshake(validManifest())
	if err != nil {
		t.Fatal(err)
	}
	tools := core.Tools()
	got := make([]string, len(tools))
	for index, tool := range tools {
		got[index] = tool.Name
		if strings.Contains(tool.Name, "admin") {
			t.Fatalf("admin tool exposed: %+v", tool)
		}
		if tool.InputSchema == nil || tool.Description == "" || len(tool.RequiredScopes) == 0 {
			t.Fatalf("incomplete tool definition: %+v", tool)
		}
	}
	want := []string{
		"search_knowledge",
		"resolve_source",
		"feedback",
		"upload_knowledge_package",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tool set = %v, want %v", got, want)
	}
	if definitions := BusinessToolDefinitions(); len(definitions) != 4 {
		t.Fatalf("business registry contains %d tools, want 4", len(definitions))
	}
}

func TestHandshakeFiltersToolsByCapability(t *testing.T) {
	manifest := validManifest()
	manifest.Capabilities = []Capability{CapabilitySearchKnowledge, CapabilityFeedback}
	manifest.RequiredScopes = []string{"knowledge:read", "feedback:write"}
	core, err := Handshake(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if got := SortedToolNames(core.Tools()); !reflect.DeepEqual(got, []string{"feedback", "search_knowledge"}) {
		t.Fatalf("enabled tools = %v", got)
	}
	if _, ok := core.Tool("upload_knowledge_package"); ok {
		t.Fatal("undeclared upload tool was exposed")
	}
}

func TestHandshakeRejectsAdminAndIncompatibleManifests(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Manifest)
	}{
		{"manifest schema", func(manifest *Manifest) { manifest.SchemaVersion = "2.0" }},
		{"tool schema", func(manifest *Manifest) { manifest.ToolSchemaVersion = "2.0" }},
		{"admin scope", func(manifest *Manifest) { manifest.RequiredScopes = append(manifest.RequiredScopes, "admin:read") }},
		{"admin capability", func(manifest *Manifest) {
			manifest.Capabilities = append(manifest.Capabilities, Capability("admin_tools"))
		}},
		{"missing capability scope", func(manifest *Manifest) { manifest.RequiredScopes = []string{"knowledge:read"} }},
		{"duplicate capability", func(manifest *Manifest) {
			manifest.Capabilities = append(manifest.Capabilities, CapabilitySearchKnowledge)
		}},
		{"empty transports", func(manifest *Manifest) { manifest.Transports = nil }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			manifest := validManifest()
			test.mutate(&manifest)
			if _, err := Handshake(manifest); err == nil {
				t.Fatal("unsafe or incompatible manifest was accepted")
			}
		})
	}
}

func TestParseManifestRejectsUnknownFieldsAndTrailingJSON(t *testing.T) {
	valid := `{"schema_version":"1.0","name":"plugin","version":"1.0.0","description":"desc","transports":["http"],"tool_schema_version":"1.0","capabilities":["search_knowledge"],"required_scopes":["knowledge:read"]}`
	if _, err := ParseManifest([]byte(valid)); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	for _, input := range []string{
		strings.TrimSuffix(valid, "}") + `,"admin":true}`,
		valid + `{}`,
	} {
		if _, err := ParseManifest([]byte(input)); err == nil {
			t.Fatalf("invalid manifest accepted: %s", input)
		}
	}
}

func TestCoreReturnsDefensiveCopies(t *testing.T) {
	core, err := Handshake(validManifest())
	if err != nil {
		t.Fatal(err)
	}
	manifest := core.Manifest()
	manifest.Capabilities[0] = CapabilityFeedback
	manifest.RequiredScopes[0] = "mutated"
	tools := core.Tools()
	tools[0].Name = "mutated"
	tools[0].RequiredScopes[0] = "mutated"
	tools[0].InputSchema["type"] = "mutated"

	if got := core.Manifest(); got.Capabilities[0] != CapabilitySearchKnowledge || got.RequiredScopes[0] != "knowledge:read" {
		t.Fatalf("manifest copy leaked mutation: %+v", got)
	}
	if got := core.Tools()[0]; got.Name != "search_knowledge" || got.InputSchema["type"] != "object" || got.RequiredScopes[0] != "knowledge:read" {
		t.Fatalf("tool copy leaked mutation: %+v", got)
	}
}
