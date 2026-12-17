// Package plugin implements the QAQ plugin manifest and capability handshake.
package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// SupportedManifestSchemaVersion is the only manifest schema understood by
	// this core. Incompatible versions fail the handshake.
	SupportedManifestSchemaVersion = "1.0"
	// SupportedToolSchemaVersion is the only tool schema understood by this core.
	SupportedToolSchemaVersion = "1.0"
)

// Capability is a versioned plugin business capability. Admin capabilities are
// deliberately not part of this enum.
type Capability string

const (
	CapabilitySearchKnowledge        Capability = "search_knowledge"
	CapabilityResolveSource          Capability = "resolve_source"
	CapabilityFeedback               Capability = "feedback"
	CapabilityUploadKnowledgePackage Capability = "upload_knowledge_package"
)

var (
	manifestNamePattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	manifestVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-[0-9A-Za-z.-]+)?$`)
	schemaVersionPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// Manifest is the wire representation defined by
// api/schemas/plugin-manifest.schema.json.
type Manifest struct {
	SchemaVersion     string       `json:"schema_version"`
	Name              string       `json:"name"`
	Version           string       `json:"version"`
	Description       string       `json:"description"`
	Transports        []string     `json:"transports"`
	ToolSchemaVersion string       `json:"tool_schema_version"`
	Capabilities      []Capability `json:"capabilities"`
	RequiredScopes    []string     `json:"required_scopes"`
	Homepage          string       `json:"homepage,omitempty"`
	Repository        string       `json:"repository,omitempty"`
}

// ParseManifest decodes a manifest with unknown fields rejected.
func ParseManifest(data []byte) (Manifest, error) {
	var manifest Manifest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return Manifest{}, fmt.Errorf("plugin: decode manifest: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Manifest{}, fmt.Errorf("plugin: manifest contains multiple JSON values")
		}
		return Manifest{}, fmt.Errorf("plugin: decode manifest trailer: %w", err)
	}
	if err := ValidateManifest(manifest); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

// ValidateManifest validates the manifest and capability handshake rules.
func ValidateManifest(manifest Manifest) error {
	if manifest.SchemaVersion != SupportedManifestSchemaVersion {
		return fmt.Errorf("plugin: unsupported manifest schema_version %q", manifest.SchemaVersion)
	}
	if !manifestNamePattern.MatchString(manifest.Name) {
		return fmt.Errorf("plugin: invalid manifest name %q", manifest.Name)
	}
	if !manifestVersionPattern.MatchString(manifest.Version) {
		return fmt.Errorf("plugin: invalid semantic version %q", manifest.Version)
	}
	if utf8.RuneCountInString(manifest.Description) == 0 || utf8.RuneCountInString(manifest.Description) > 1024 {
		return fmt.Errorf("plugin: description must contain 1 to 1024 characters")
	}
	if !schemaVersionPattern.MatchString(manifest.ToolSchemaVersion) {
		return fmt.Errorf("plugin: invalid tool_schema_version %q", manifest.ToolSchemaVersion)
	}
	if manifest.ToolSchemaVersion != SupportedToolSchemaVersion {
		return fmt.Errorf("plugin: unsupported tool_schema_version %q", manifest.ToolSchemaVersion)
	}
	if err := validateUniqueStrings("transport", manifest.Transports, allowedTransports); err != nil {
		return err
	}
	if len(manifest.Transports) == 0 {
		return fmt.Errorf("plugin: at least one transport is required")
	}

	capabilities := make([]string, len(manifest.Capabilities))
	for index, capability := range manifest.Capabilities {
		capabilities[index] = string(capability)
	}
	if err := validateUniqueStrings("capability", capabilities, allowedCapabilities); err != nil {
		return err
	}
	if len(manifest.Capabilities) == 0 {
		return fmt.Errorf("plugin: at least one capability is required")
	}
	for _, scope := range manifest.RequiredScopes {
		if strings.HasPrefix(scope, "admin:") {
			return fmt.Errorf("plugin: ordinary plugins cannot request admin scope %q", scope)
		}
	}
	if err := validateUniqueStrings("required scope", manifest.RequiredScopes, allowedScopes); err != nil {
		return err
	}
	for _, capability := range manifest.Capabilities {
		for _, requiredScope := range capabilityScopes[capability] {
			if !containsString(manifest.RequiredScopes, requiredScope) {
				return fmt.Errorf("plugin: capability %q requires scope %q", capability, requiredScope)
			}
		}
	}
	if manifest.Homepage != "" {
		if err := validateAbsoluteHTTPURL("homepage", manifest.Homepage); err != nil {
			return err
		}
	}
	if manifest.Repository != "" {
		if err := validateAbsoluteHTTPURL("repository", manifest.Repository); err != nil {
			return err
		}
	}
	return nil
}

var allowedTransports = stringSet{
	"trae":       {},
	"mcp":        {},
	"http":       {},
	"openai_sdk": {},
}

var allowedCapabilities = stringSet{
	string(CapabilitySearchKnowledge):        {},
	string(CapabilityResolveSource):          {},
	string(CapabilityFeedback):               {},
	string(CapabilityUploadKnowledgePackage): {},
}

var allowedScopes = stringSet{
	"knowledge:read":  {},
	"knowledge:write": {},
	"feedback:read":   {},
	"feedback:write":  {},
	"upload:write":    {},
	"jobs:read":       {},
	"jobs:cancel":     {},
}

var capabilityScopes = map[Capability][]string{
	CapabilitySearchKnowledge:        {"knowledge:read"},
	CapabilityResolveSource:          {"knowledge:read"},
	CapabilityFeedback:               {"feedback:write"},
	CapabilityUploadKnowledgePackage: {"upload:write"},
}

type stringSet map[string]struct{}

func validateUniqueStrings(kind string, values []string, allowed stringSet) error {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if _, ok := allowed[value]; !ok {
			return fmt.Errorf("plugin: unsupported %s %q", kind, value)
		}
		if _, duplicate := seen[value]; duplicate {
			return fmt.Errorf("plugin: duplicate %s %q", kind, value)
		}
		seen[value] = struct{}{}
	}
	return nil
}

func validateAbsoluteHTTPURL(field, raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil {
		return fmt.Errorf("plugin: %s must be an absolute http(s) URL without user info", field)
	}
	return nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func cloneManifest(manifest Manifest) Manifest {
	manifest.Transports = append([]string(nil), manifest.Transports...)
	manifest.Capabilities = append([]Capability(nil), manifest.Capabilities...)
	manifest.RequiredScopes = append([]string(nil), manifest.RequiredScopes...)
	return manifest
}
