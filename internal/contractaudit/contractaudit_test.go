package contractaudit

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAuditAcceptsRepositoryContracts(t *testing.T) {
	root := repositoryRoot(t)
	report, err := Audit(root)
	if err != nil {
		t.Fatalf("Audit() failed: %v", err)
	}
	if report.JSONSchemaCount < 14 {
		t.Fatalf("JSONSchemaCount = %d, want at least 14", report.JSONSchemaCount)
	}
	if report.LocalRefCount == 0 {
		t.Fatal("LocalRefCount = 0, want schema references to be checked")
	}
	if report.OpenAPIPathCount == 0 || report.OperationCount == 0 {
		t.Fatalf("OpenAPI counts = %d paths, %d operations; want non-zero", report.OpenAPIPathCount, report.OperationCount)
	}
	if report.OpenAPILocalRefCount == 0 {
		t.Fatal("OpenAPILocalRefCount = 0, want OpenAPI references to be checked")
	}
	if len(report.ProtobufFiles) < 5 {
		t.Fatalf("ProtobufFiles = %v, want at least 5 generated files", report.ProtobufFiles)
	}

	requiredChecks := []string{
		checkJSONSchemas,
		checkOpenAPI,
		checkNameIdempotencyScope,
		checkNameSearchTextDefault,
		checkNameLegacyTimeoutJobID,
		checkNameServiceAuth,
		checkNameUploadContract,
		checkNamePolicySnapshot,
		checkNameGovernanceMetadata,
		checkNameKnowledgeProfile,
		checkNameM4Observability,
		checkNameM4AdminContract,
		checkNameProtobufGeneratedGo,
	}
	for _, name := range requiredChecks {
		found := false
		for _, check := range report.Checks {
			if check.Name == name {
				found = true
				if !check.Passed {
					t.Fatalf("check %s failed: %s", name, check.Detail)
				}
				break
			}
		}
		if !found {
			t.Fatalf("report is missing check %s", name)
		}
	}

	if err := Run(root); err != nil {
		t.Fatalf("Run() failed: %v", err)
	}
}

func TestAuditRejectsBrokenFixtures(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*testing.T, string)
		want   string
	}{
		{
			name: "broken local schema ref",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/claims.schema.json", func(document map[string]any) {
					properties := testObject(t, testValue(t, document, "properties"))
					subject := testObject(t, properties["subject"])
					subject["$ref"] = "missing.schema.json#/$defs/Identity"
				})
			},
			want: "missing.schema.json",
		},
		{
			name: "duplicate operationId",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					post := testObject(t, testValue(t, document, "paths", "/v1/search", "post"))
					post["operationId"] = "getHealth"
				})
			},
			want: "duplicate operationId",
		},
		{
			name: "changed idempotency scope",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					scope, ok := document["x-idempotency-key-scope"].([]any)
					if !ok || len(scope) != 4 {
						t.Fatal("fixture idempotency scope is not a four-element array")
					}
					scope[3] = "request_id"
				})
			},
			want: checkNameIdempotencyScope,
		},
		{
			name: "changed inline text default",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/policy-snapshot.schema.json", func(document map[string]any) {
					limit := testObject(t, testValue(t, document, "properties", "search_inline_text_max_chars"))
					limit["default"] = json.Number("1")
				})
			},
			want: checkNameSearchTextDefault,
		},
		{
			name: "policy snapshot missing required field",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/policy-snapshot.schema.json", func(document map[string]any) {
					required := testValue(t, document, "required").([]any)
					filtered := required[:0]
					for _, item := range required {
						if item != "context_budget" {
							filtered = append(filtered, item)
						}
					}
					document["required"] = filtered
				})
			},
			want: checkNamePolicySnapshot,
		},
		{
			name: "policy snapshot default mismatch",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/policy-snapshot.schema.json", func(document map[string]any) {
					contextBudget := testObject(t, testValue(t, document, "properties", "context_budget"))
					contextBudget["default"] = json.Number("7")
				})
			},
			want: checkNamePolicySnapshot,
		},
		{
			name: "openapi schema version default mismatch",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					schemaVersion := testObject(t, testValue(t, document, "components", "schemas", "SchemaVersion"))
					schemaVersion["default"] = "1.0"
				})
			},
			want: checkNamePolicySnapshot,
		},
		{
			name: "legacy timeout without job id",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/error-envelope.schema.json", func(document map[string]any) {
					details := testObject(t, testValue(t, document, "$defs", "LegacySyncTimeoutError", "properties", "error", "properties", "details"))
					details["required"] = []any{"adapter"}
				})
			},
			want: checkNameLegacyTimeoutJobID,
		},
		{
			name: "insecure dev allowed in production",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/openapi/openapi.json", func(document map[string]any) {
					production := testObject(t, testValue(t, document, "x-dev-mode", "service_auth.mode", "production"))
					production["allowed"] = []any{"mtls", "insecure_dev"}
				})
			},
			want: checkNameServiceAuth,
		},
		{
			name: "upload session missing schema version",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/upload.schema.json", func(document map[string]any) {
					required := testValue(t, document, "$defs", "UploadSession", "required").([]any)
					filtered := required[:0]
					for _, item := range required {
						if item != "schema_version" {
							filtered = append(filtered, item)
						}
					}
					testObject(t, testValue(t, document, "$defs", "UploadSession"))["required"] = filtered
				})
			},
			want: checkNameUploadContract,
		},
		{
			name: "governance metadata missing required field",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/evidence-bundle.schema.json", func(document map[string]any) {
					required := testValue(t, document, "$defs", "RawCandidate", "required").([]any)
					filtered := required[:0]
					for _, item := range required {
						if item != "canonical_id" {
							filtered = append(filtered, item)
						}
					}
					testObject(t, testValue(t, document, "$defs", "RawCandidate"))["required"] = filtered
				})
			},
			want: checkNameGovernanceMetadata,
		},
		{
			name: "governance source type enum drift",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/evidence-bundle.schema.json", func(document map[string]any) {
					property := testObject(t, testValue(t, document, "$defs", "Representative", "properties", "source_type"))
					property["enum"] = []any{"formal", "meeting"}
				})
			},
			want: checkNameGovernanceMetadata,
		},
		{
			name: "governance status default drift",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/evidence-bundle.schema.json", func(document map[string]any) {
					property := testObject(t, testValue(t, document, "$defs", "RawCandidate", "properties", "status"))
					property["default"] = "pending"
				})
			},
			want: checkNameGovernanceMetadata,
		},
		{
			name: "entry write governance field drift",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/job.schema.json", func(document map[string]any) {
					properties := testObject(t, testValue(t, document, "$defs", "EntryWrite", "properties"))
					delete(properties, "alias_of")
				})
			},
			want: checkNameGovernanceMetadata,
		},
		{
			name: "knowledge profile snapshot missing schema property",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/knowledge-profile-snapshot.schema.json", func(document map[string]any) {
					properties := testObject(t, testValue(t, document, "properties"))
					delete(properties, "field_mappings")
				})
			},
			want: checkNameKnowledgeProfile,
		},
		{
			name: "knowledge profile nested field type drift",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/knowledge-profile-snapshot.schema.json", func(document map[string]any) {
					property := testObject(t, testValue(t, document, "$defs", "DistanceBand", "properties", "multiplier"))
					property["type"] = "string"
				})
			},
			want: checkNameKnowledgeProfile,
		},
		{
			name: "request context knowledge profile field type drift",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/request-context.schema.json", func(document map[string]any) {
					property := testObject(t, testValue(t, document, "properties", "knowledge_profile_id"))
					delete(property, "$ref")
					property["type"] = "integer"
				})
			},
			want: checkNameKnowledgeProfile,
		},
		{
			name: "request context knowledge profile field made required",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/request-context.schema.json", func(document map[string]any) {
					required := testValue(t, document, "required").([]any)
					document["required"] = append(required, "knowledge_config_hash")
				})
			},
			want: checkNameKnowledgeProfile,
		},
		{
			name: "trace knowledge profile field missing",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/trace.schema.json", func(document map[string]any) {
					properties := testObject(t, testValue(t, document, "properties", "fields", "properties"))
					delete(properties, "knowledge_profile_version")
				})
			},
			want: checkNameKnowledgeProfile,
		},
		{
			name: "trace job stage kind missing",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/trace.schema.json", func(document map[string]any) {
					kind := testObject(t, testValue(t, document, "properties", "kind"))
					values := testValue(t, kind, "enum").([]any)
					filtered := values[:0]
					for _, value := range values {
						if value != "job_stage" {
							filtered = append(filtered, value)
						}
					}
					kind["enum"] = filtered
				})
			},
			want: checkNameM4Observability,
		},
		{
			name: "trace stage field missing",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/trace.schema.json", func(document map[string]any) {
					properties := testObject(t, testValue(t, document, "properties", "fields", "properties"))
					delete(properties, "stage")
				})
			},
			want: checkNameM4Observability,
		},
		{
			name: "trace stage enum drift",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/trace.schema.json", func(document map[string]any) {
					stage := testObject(t, testValue(t, document, "properties", "fields", "properties", "stage"))
					values := testValue(t, stage, "enum").([]any)
					filtered := values[:0]
					for _, value := range values {
						if value != "dead_letter" {
							filtered = append(filtered, value)
						}
					}
					stage["enum"] = filtered
				})
			},
			want: checkNameM4Observability,
		},
		{
			name: "trace duration field missing",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/trace.schema.json", func(document map[string]any) {
					properties := testObject(t, testValue(t, document, "properties", "fields", "properties"))
					delete(properties, "duration_ms")
				})
			},
			want: checkNameM4Observability,
		},
		{
			name: "deployment admin listen field missing",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/deployment.schema.json", func(document map[string]any) {
					properties := testObject(t, testValue(t, document, "$defs", "ServiceEndpoint", "properties"))
					delete(properties, "admin_listen_addr")
				})
			},
			want: checkNameM4Observability,
		},
		{
			name: "deployment otel timeout field missing",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/deployment.schema.json", func(document map[string]any) {
					properties := testObject(t, testValue(t, document, "properties", "observability", "properties"))
					delete(properties, "otel_timeout_ms")
				})
			},
			want: checkNameM4Observability,
		},
		{
			name: "deployment pprof enabled by default",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/deployment.schema.json", func(document map[string]any) {
					pprof := testObject(t, testValue(t, document, "properties", "observability", "properties", "pprof_enabled"))
					pprof["default"] = true
				})
			},
			want: checkNameM4Observability,
		},
		{
			name: "deployment otel timeout minimum drift",
			mutate: func(t *testing.T, root string) {
				mutateJSON(t, root, "api/schemas/deployment.schema.json", func(document map[string]any) {
					timeout := testObject(t, testValue(t, document, "properties", "observability", "properties", "otel_timeout_ms"))
					timeout["minimum"] = json.Number("0")
				})
			},
			want: checkNameM4Observability,
		},
		{
			name: "missing generated protobuf file",
			mutate: func(t *testing.T, root string) {
				if err := os.Remove(filepath.Join(root, "api", "gen", "go", "qaq", "index", "v1", "index.pb.go")); err != nil {
					t.Fatalf("remove generated fixture file: %v", err)
				}
			},
			want: checkNameProtobufGeneratedGo,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := copyContractFixture(t)
			test.mutate(t, root)
			_, err := Audit(root)
			if err == nil {
				t.Fatal("Audit() succeeded for a broken fixture")
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Audit() error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test source")
	}
	root, err := filepath.Abs(filepath.Join(filepath.Dir(file), "..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	return root
}

func copyContractFixture(t *testing.T) string {
	t.Helper()
	sourceRoot := repositoryRoot(t)
	destination := t.TempDir()
	if err := copyTree(filepath.Join(sourceRoot, "api"), filepath.Join(destination, "api")); err != nil {
		t.Fatalf("copy contract fixture: %v", err)
	}
	if err := copyTree(filepath.Join(sourceRoot, "deploy", "knowledge-profiles"), filepath.Join(destination, "deploy", "knowledge-profiles")); err != nil {
		t.Fatalf("copy knowledge profile fixture: %v", err)
	}
	viewsPath := filepath.Join(sourceRoot, "internal", "qaqd", "views.go")
	viewsDestination := filepath.Join(destination, "internal", "qaqd", "views.go")
	if err := os.MkdirAll(filepath.Dir(viewsDestination), 0o755); err != nil {
		t.Fatalf("create qaqd fixture directory: %v", err)
	}
	content, err := os.ReadFile(viewsPath)
	if err != nil {
		t.Fatalf("read qaqd views fixture: %v", err)
	}
	if err := os.WriteFile(viewsDestination, content, 0o644); err != nil {
		t.Fatalf("write qaqd views fixture: %v", err)
	}
	return destination
}

func copyTree(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, content, 0o644)
	})
}

func mutateJSON(t *testing.T, root, relative string, mutate func(map[string]any)) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture JSON %s: %v", relative, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decode fixture JSON %s: %v", relative, err)
	}
	mutate(document)
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatalf("encode fixture JSON %s: %v", relative, err)
	}
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		t.Fatalf("write fixture JSON %s: %v", relative, err)
	}
}

func testValue(t *testing.T, document any, path ...string) any {
	t.Helper()
	current := document
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			t.Fatalf("fixture path %v traverses a non-object at %q", path, key)
		}
		current, ok = object[key]
		if !ok {
			t.Fatalf("fixture path %v is missing %q", path, key)
		}
	}
	return current
}

func testObject(t *testing.T, value any) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("fixture value has type %T, want object", value)
	}
	return object
}
