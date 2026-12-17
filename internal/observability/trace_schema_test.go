package observability

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestTraceSchemaCoversEmitter(t *testing.T) {
	document := readTraceSchemaDocument(t)
	properties := document["properties"].(map[string]any)
	kind := properties["kind"].(map[string]any)
	kinds := stringSet(kind["enum"].([]any))
	for _, name := range []string{
		"search", "job_lookup", "job_get", "upload_get", "job_stage",
		"migration_reload", "knowledge_profile.reload_requested",
		"knowledge_profile.reload_applied", "knowledge_profile.reload_failed",
	} {
		if !kinds[name] {
			t.Fatalf("trace schema kind enum is missing %q", name)
		}
	}

	fields := properties["fields"].(map[string]any)["properties"].(map[string]any)
	for name := range allowedTraceFields {
		if _, ok := fields[name]; !ok {
			t.Fatalf("trace schema fields are missing %q", name)
		}
	}
}

func TestTraceRecordsConformToSchema(t *testing.T) {
	schema := compileTraceSchema(t)
	tests := []struct {
		name    string
		service string
		kind    string
		fields  map[string]any
	}{
		{
			name:    "qaqd request",
			service: "qaqd",
			kind:    "search",
			fields: map[string]any{
				"request_id": "req-schema", "trace_id": strings.Repeat("1", 32),
				"client_trace_id": "client-trace", "tenant_id": "internal",
				"project_id": "project-example", "actor_or_service_identity": "user-1",
				"operation": "search", "error_code": "", "http_status": 200,
				"policy_id": "default", "policy_version": "v1", "config_hash": strings.Repeat("a", 64),
				"knowledge_profile_id": "engineering_v1", "knowledge_profile_version": "1.0.0",
				"knowledge_config_hash": strings.Repeat("b", 64), "k": 3,
			},
		},
		{
			name:    "worker stage",
			service: "qaq-worker",
			kind:    "job_stage",
			fields: map[string]any{
				"request_id": "req-schema", "trace_id": strings.Repeat("2", 32),
				"tenant_id": "internal", "project_id": "project-example",
				"actor_or_service_identity": "user-1", "job_id": "job-1",
				"job_type": "ingest", "job_status": "succeeded", "stage": "ingesting",
				"fact_seq": 4, "index_version": "index-1", "duration_ms": 1.5,
			},
		},
		{
			name:    "index request without project",
			service: "qaq-index",
			kind:    "index_search",
			fields: map[string]any{
				"request_id": "req-schema", "trace_id": strings.Repeat("3", 32),
				"tenant_id": "internal", "actor_or_service_identity": "qaqd",
				"index_version": "index-1", "snapshot_fact_seq": 4,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "traces.jsonl")
			telemetry, err := New(Config{TraceJSONL: path, ServiceName: test.service})
			if err != nil {
				t.Fatal(err)
			}
			telemetry.Trace(context.Background(), test.kind, test.fields)
			if err := telemetry.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var record any
			if err := json.Unmarshal([]byte(strings.TrimSpace(string(content))), &record); err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(record); err != nil {
				t.Fatalf("trace record does not conform to schema: %v\n%s", err, content)
			}
		})
	}
}

func TestTraceIDCannotBeChangedAfterSpanStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "traces.jsonl")
	telemetry, err := New(Config{TraceJSONL: path, ServiceName: "qaqd"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	traceID := strings.Repeat("4", 32)
	_, span := telemetry.Start(context.Background(), "search", map[string]any{
		"trace_id": traceID, "request_id": "req-immutable", "operation": "search",
	})
	span.SetAttributes(TraceAttributes(map[string]any{"trace_id": strings.Repeat("5", 32)})...)
	span.End()
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record jsonlTraceRecord
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(content))), &record); err != nil {
		t.Fatal(err)
	}
	if record.TraceID != traceID {
		t.Fatalf("trace_id = %q, want immutable %q", record.TraceID, traceID)
	}
}

func readTraceSchemaDocument(t *testing.T) map[string]any {
	t.Helper()
	path := filepath.Join("..", "..", "api", "schemas", "trace.schema.json")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(content, &document); err != nil {
		t.Fatal(err)
	}
	return document
}

func compileTraceSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	dir := filepath.Join("..", "..", "api", "schemas")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	traceURL := ""
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var document any
		if err := json.Unmarshal(content, &document); err != nil {
			t.Fatal(err)
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			t.Fatal(err)
		}
		fileURL := (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(absolute), "/")}).String()
		if err := compiler.AddResource(fileURL, document); err != nil {
			t.Fatal(err)
		}
		if entry.Name() == "trace.schema.json" {
			traceURL = fileURL
		}
	}
	if traceURL == "" {
		t.Fatal("trace schema not found")
	}
	schema, err := compiler.Compile(traceURL)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func stringSet(values []any) map[string]bool {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		if text, ok := value.(string); ok {
			result[text] = true
		}
	}
	return result
}
