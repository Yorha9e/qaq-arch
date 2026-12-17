package contractaudit

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestM4AdminContractAcceptsRepositoryOpenAPI(t *testing.T) {
	document, err := loadJSONObject(filepath.Join(repositoryRoot(t), "api", "openapi", "openapi.json"))
	if err != nil {
		t.Fatalf("load OpenAPI document: %v", err)
	}
	if err := checkM4AdminContract(document); err != nil {
		t.Fatalf("checkM4AdminContract() failed: %v", err)
	}
}

func TestM4AdminContractRejectsRegressions(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*testing.T, string)
		want   string
	}{
		{
			name: "knowledge profile status route missing",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					paths := testObject(t, testValue(t, document, "paths"))
					delete(paths, "/v1/admin/knowledge-profile/status")
				})
			},
			want: "GET /v1/admin/knowledge-profile/status is missing",
		},
		{
			name: "knowledge profile validate method missing",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					pathItem := testObject(t, testValue(t, document, "paths", "/v1/admin/knowledge-profile/validate"))
					delete(pathItem, "post")
				})
			},
			want: "POST /v1/admin/knowledge-profile/validate is missing",
		},
		{
			name: "admin operation id duplicated",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					list := testObject(t, testValue(t, document, "paths", "/v1/admin/knowledge-profile", "get"))
					validate := testObject(t, testValue(t, document, "paths", "/v1/admin/knowledge-profile/validate", "post"))
					validate["operationId"] = list["operationId"]
				})
			},
			want: "duplicate operationId",
		},
		{
			name: "admin read scope missing from description",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					operation := testObject(t, testValue(t, document, "paths", "/v1/admin/knowledge-profile", "get"))
					operation["description"] = "List compiled knowledge profiles."
				})
			},
			want: "description must require admin:read",
		},
		{
			name: "status tenant parameter required",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					parameter := testObject(t, testValue(t, document, "components", "parameters", "KnowledgeProfileTenantQuery"))
					parameter["required"] = true
				})
			},
			want: "query parameter tenant required = true, want false",
		},
		{
			name: "status project parameter required",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					parameter := testObject(t, testValue(t, document, "components", "parameters", "KnowledgeProfileProjectQuery"))
					parameter["required"] = true
				})
			},
			want: "query parameter project required = true, want false",
		},
		{
			name: "validate content type drift",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					contentType := testObject(t, testValue(t, document, "components", "schemas", "KnowledgeProfileValidateRequest", "properties", "content_type"))
					contentType["const"] = "text/plain"
				})
			},
			want: "content_type must be application/toml",
		},
		{
			name: "validation config hash not nullable",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					configHash := testObject(t, testValue(t, document, "components", "schemas", "KnowledgeProfileValidationResult", "properties", "config_hash"))
					configHash["type"] = "string"
				})
			},
			want: "config_hash must be nullable",
		},
		{
			name: "reload expected hash drift",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					expectedHash := testObject(t, testValue(t, document, "components", "schemas", "KnowledgeProfileReloadRequest", "properties", "expected_config_hash"))
					expectedHash["pattern"] = "^[A-Fa-f0-9]{64}$"
				})
			},
			want: "expected_config_hash must be a lower-case SHA-256",
		},
		{
			name: "reload conflict response missing",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					responses := testObject(t, testValue(t, document, "paths", "/v1/admin/knowledge-profile/reload", "post", "responses"))
					delete(responses, "409")
				})
			},
			want: "must reference Conflict for HTTP 409",
		},
		{
			name: "validate request schema reference drift",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					schema := testObject(t, testValue(t, document, "paths", "/v1/admin/knowledge-profile/validate", "post", "requestBody", "content", "application/json", "schema"))
					schema["$ref"] = "#/components/schemas/ConfigValidateRequest"
				})
			},
			want: "must reference #/components/schemas/KnowledgeProfileValidateRequest",
		},
		{
			name: "knowledge profile response schema reference drift",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					schema := testObject(t, testValue(t, document, "paths", "/v1/admin/knowledge-profile/status", "get", "responses", "200", "content", "application/json", "schema"))
					schema["$ref"] = "#/components/schemas/PolicySnapshot"
				})
			},
			want: "must reference #/components/schemas/KnowledgeProfileSnapshot",
		},
		{
			name: "admin retry route missing",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					paths := testObject(t, testValue(t, document, "paths"))
					delete(paths, "/v1/admin/jobs/{job_id}/retry")
				})
			},
			want: "POST /v1/admin/jobs/{job_id}/retry is missing",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := copyContractFixture(t)
			test.mutate(t, root)
			_, err := Audit(root)
			if err == nil {
				t.Fatal("Audit() succeeded for a broken admin contract fixture")
			}
			if !strings.Contains(err.Error(), checkNameM4AdminContract) {
				t.Fatalf("Audit() error = %v, want check %q", err, checkNameM4AdminContract)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Audit() error = %v, want substring %q", err, test.want)
			}
		})
	}
}
