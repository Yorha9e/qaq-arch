package contractaudit

import (
	"errors"
	"fmt"
	"strings"
)

var m4JobStages = []string{
	"created",
	"uploading",
	"uploaded",
	"committed",
	"validating",
	"ingesting",
	"indexing",
	"succeeded",
	"failed",
	"partial",
	"cancelled",
	"dead_letter",
	"running",
}

func checkM4ObservabilityContract(schemas map[string]map[string]any) error {
	traceSchema := schemas["trace.schema.json"]
	kind, ok := lookupValue(traceSchema, "properties", "kind")
	if !ok {
		return errors.New("trace.schema.json kind is missing")
	}
	kindObject, ok := kind.(map[string]any)
	if !ok {
		return errors.New("trace.schema.json kind must be a schema object")
	}
	if !hasStrings(kindObject["enum"],
		"job_stage", "search", "job_lookup", "job_get", "upload_get",
		"migration_reload", "config_reload", "knowledge_profile.reload_requested",
		"knowledge_profile.reload_applied", "knowledge_profile.reload_failed",
	) {
		return errors.New("trace.schema.json kind enum must include emitted M4-1 kinds")
	}

	fields, ok := lookupValue(traceSchema, "properties", "fields", "properties")
	if !ok {
		return errors.New("trace.schema.json fields.properties is missing")
	}
	fieldsObject, ok := fields.(map[string]any)
	if !ok {
		return errors.New("trace.schema.json fields.properties must be an object")
	}
	for _, name := range []string{"stage", "duration_ms", "client_trace_id"} {
		if _, ok := fieldsObject[name]; !ok {
			return fmt.Errorf("trace.schema.json fields.%s is missing", name)
		}
	}
	stage, ok := fieldsObject["stage"].(map[string]any)
	if !ok || stage["type"] != "string" {
		return errors.New("trace.schema.json fields.stage must be a string schema")
	}
	if !hasStrings(stage["enum"], m4JobStages...) {
		return fmt.Errorf("trace.schema.json fields.stage enum must include %v", m4JobStages)
	}

	deployment := schemas["deployment.schema.json"]
	for _, path := range [][]string{
		{"$defs", "ServiceEndpoint", "properties", "admin_listen_addr"},
		{"properties", "observability", "properties", "otel_timeout_ms"},
		{"properties", "observability", "properties", "pprof_enabled"},
	} {
		if _, ok := lookupValue(deployment, path...); !ok {
			return fmt.Errorf("deployment.schema.json %s is missing", strings.Join(path, "."))
		}
	}
	pprofDefault, ok := lookupValue(deployment, "properties", "observability", "properties", "pprof_enabled", "default")
	if !ok || pprofDefault != false {
		return errors.New("deployment.schema.json observability.pprof_enabled default must be false")
	}
	timeoutMinimum, ok := lookupValue(deployment, "properties", "observability", "properties", "otel_timeout_ms", "minimum")
	if !ok || !numberEqual(timeoutMinimum, 1) {
		return errors.New("deployment.schema.json observability.otel_timeout_ms minimum must be 1")
	}
	return nil
}
