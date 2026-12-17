package plugin

import "sort"

// ToolDefinition is the transport-neutral definition exposed to plugin hosts.
// InputSchema is JSON Schema Draft 2020-12.
type ToolDefinition struct {
	Name           string         `json:"name"`
	Description    string         `json:"description"`
	InputSchema    map[string]any `json:"input_schema"`
	RequiredScopes []string       `json:"required_scopes"`
}

var businessToolOrder = []Capability{
	CapabilitySearchKnowledge,
	CapabilityResolveSource,
	CapabilityFeedback,
	CapabilityUploadKnowledgePackage,
}

var businessTools = map[Capability]ToolDefinition{
	CapabilitySearchKnowledge: {
		Name:        string(CapabilitySearchKnowledge),
		Description: "Search governed knowledge and return an evidence bundle with citations.",
		RequiredScopes: []string{
			"knowledge:read",
		},
		InputSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []any{"query_text"},
			"properties": map[string]any{
				"query_text": map[string]any{
					"type":      "string",
					"minLength": 1,
					"maxLength": 8192,
				},
				"k": map[string]any{
					"type":    "integer",
					"minimum": 1,
					"maximum": 100,
					"default": 20,
				},
				"include_raw_candidates": map[string]any{
					"type":    "boolean",
					"default": false,
				},
				"index_version": map[string]any{
					"type":    "string",
					"pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$",
				},
				"project_id": map[string]any{
					"type":    "string",
					"pattern": "^(?:|[A-Za-z0-9][A-Za-z0-9._:-]{0,127})$",
				},
				"org_id": map[string]any{
					"type":    "string",
					"pattern": "^(?:|[A-Za-z0-9][A-Za-z0-9._:-]{0,127})$",
				},
				"visibility": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"properties": map[string]any{
						"include_global": map[string]any{"type": "boolean", "default": true},
						"project_ids": map[string]any{
							"type":  "array",
							"items": map[string]any{"type": "string"},
						},
						"org_ids": map[string]any{
							"type":  "array",
							"items": map[string]any{"type": "string"},
						},
					},
				},
			},
		},
	},
	CapabilityResolveSource: {
		Name:        string(CapabilityResolveSource),
		Description: "Resolve a stable evidence reference into a full citation envelope.",
		RequiredScopes: []string{
			"knowledge:read",
		},
		InputSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"evidence_id": map[string]any{
					"type":    "string",
					"pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$",
				},
				"fetch_handle": map[string]any{
					"type":    "string",
					"pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$",
				},
				"entry_id": map[string]any{
					"type":    "string",
					"pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$",
				},
				"version": map[string]any{
					"type":    "integer",
					"minimum": 1,
				},
				"source_ref": map[string]any{
					"type":    "string",
					"pattern": "^[^#]+#[^#]*~[0-9]+$",
				},
				"project_id": map[string]any{
					"type":    "string",
					"pattern": "^(?:|[A-Za-z0-9][A-Za-z0-9._:-]{0,127})$",
				},
				"org_id": map[string]any{
					"type":    "string",
					"pattern": "^(?:|[A-Za-z0-9][A-Za-z0-9._:-]{0,127})$",
				},
			},
			"oneOf": []any{
				map[string]any{"required": []any{"evidence_id"}},
				map[string]any{"required": []any{"fetch_handle"}},
				map[string]any{"required": []any{"entry_id", "version"}},
				map[string]any{"required": []any{"source_ref"}},
			},
		},
	},
	CapabilityFeedback: {
		Name:        string(CapabilityFeedback),
		Description: "Submit governed feedback for an answer, citation, or knowledge gap.",
		RequiredScopes: []string{
			"feedback:write",
		},
		InputSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []any{"type", "content"},
			"properties": map[string]any{
				"trace_id": map[string]any{
					"type":    "string",
					"pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$",
				},
				"type": map[string]any{
					"type": "string",
					"enum": []any{"up", "down", "correction", "gap", "confirm"},
				},
				"content": map[string]any{
					"type":      "string",
					"minLength": 1,
					"maxLength": 8192,
				},
				"correlation_id": map[string]any{"type": "string"},
				"target_refs": map[string]any{
					"type":  "array",
					"items": feedbackTargetRefSchema(),
				},
				"feedback_scope": map[string]any{
					"type":    "string",
					"pattern": "^(?:global|org:[A-Za-z0-9][A-Za-z0-9._:-]{0,127}|project:[A-Za-z0-9][A-Za-z0-9._:-]{0,127})$",
				},
				"expected_action":    map[string]any{"type": "string"},
				"correction_content": map[string]any{"type": "string"},
				"correction_kind": map[string]any{
					"type": "string",
					"enum": []any{"supersede", "conflict"},
				},
				"reason": map[string]any{"type": "string"},
			},
		},
	},
	CapabilityUploadKnowledgePackage: {
		Name:        string(CapabilityUploadKnowledgePackage),
		Description: "Create a governed knowledge-package upload session and async commit job.",
		RequiredScopes: []string{
			"upload:write",
		},
		InputSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []any{"idempotency_key", "package_format", "files"},
			"properties": map[string]any{
				"idempotency_key": map[string]any{
					"type":    "string",
					"pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$",
				},
				"package_format": map[string]any{
					"type": "string",
					"enum": []any{"markdown_metadata_v1"},
				},
				"files": map[string]any{
					"type":     "array",
					"minItems": 1,
					"maxItems": 100,
					"items":    uploadFileManifestSchema(),
				},
				"metadata": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"properties": map[string]any{
						"title":       map[string]any{"type": "string", "minLength": 1},
						"source_uri":  map[string]any{"type": "string", "format": "uri"},
						"source_type": map[string]any{"type": "string", "enum": []any{"formal", "project_doc", "meeting", "chat"}},
					},
				},
				"project_id": map[string]any{
					"type":    "string",
					"pattern": "^(?:|[A-Za-z0-9][A-Za-z0-9._:-]{0,127})$",
				},
			},
		},
	},
}

// BusinessToolDefinitions returns the complete ordinary-plugin tool set in a
// stable order. No admin tool is present in this registry.
func BusinessToolDefinitions() []ToolDefinition {
	definitions := make([]ToolDefinition, 0, len(businessToolOrder))
	for _, capability := range businessToolOrder {
		definitions = append(definitions, cloneToolDefinition(businessTools[capability]))
	}
	return definitions
}

// BusinessCapabilities returns the complete ordinary-plugin capability set.
func BusinessCapabilities() []Capability {
	capabilities := make([]Capability, len(businessToolOrder))
	copy(capabilities, businessToolOrder)
	return capabilities
}

func feedbackTargetRefSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"ref":           map[string]any{"type": "string"},
			"entry_id":      map[string]any{"type": "string"},
			"content_hash":  map[string]any{"type": "string", "pattern": "^[a-f0-9]{64}$"},
			"entry_version": map[string]any{"type": "integer", "minimum": 1},
			"scope":         map[string]any{"type": "string"},
			"project_id":    map[string]any{"type": "string"},
			"doc":           map[string]any{"type": "string"},
		},
	}
}

func uploadFileManifestSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []any{"file_id", "path", "format", "size_bytes", "sha256"},
		"properties": map[string]any{
			"file_id": map[string]any{
				"type":    "string",
				"pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$",
			},
			"path": map[string]any{
				"type":    "string",
				"pattern": "^(?!/)(?!.*\\.\\.)[A-Za-z0-9._/-]+$",
			},
			"format": map[string]any{
				"type": "string",
				"enum": []any{"md", "text"},
			},
			"size_bytes": map[string]any{
				"type":    "integer",
				"minimum": 0,
			},
			"sha256": map[string]any{
				"type":    "string",
				"pattern": "^[a-f0-9]{64}$",
			},
		},
	}
}

func cloneToolDefinition(definition ToolDefinition) ToolDefinition {
	definition.InputSchema = cloneJSONValue(definition.InputSchema).(map[string]any)
	definition.RequiredScopes = append([]string(nil), definition.RequiredScopes...)
	return definition
}

func cloneJSONValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		clone := make(map[string]any, len(typed))
		for key, item := range typed {
			clone[key] = cloneJSONValue(item)
		}
		return clone
	case []any:
		clone := make([]any, len(typed))
		for index, item := range typed {
			clone[index] = cloneJSONValue(item)
		}
		return clone
	case []string:
		return append([]string(nil), typed...)
	default:
		return value
	}
}

// SortedToolNames is useful for hosts that need deterministic diagnostics.
func SortedToolNames(definitions []ToolDefinition) []string {
	names := make([]string, len(definitions))
	for index, definition := range definitions {
		names[index] = definition.Name
	}
	sort.Strings(names)
	return names
}
