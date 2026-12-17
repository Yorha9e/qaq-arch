// Package contractaudit audits the repository's HTTP, JSON Schema, and
// Protobuf contracts against the frozen baseline.
package contractaudit

import (
	"errors"
	"fmt"
	"path/filepath"
)

const (
	checkJSONSchemas = "json_schemas"
	checkOpenAPI     = "openapi"

	checkNameIdempotencyScope    = "p0_idempotency_scope"
	checkNameSearchTextDefault   = "p0_search_inline_text_default"
	checkNameLegacyTimeoutJobID  = "p0_legacy_504_job_id"
	checkNameServiceAuth         = "p0_service_auth"
	checkNameUploadContract      = "m3_upload_contract"
	checkNamePolicySnapshot      = "m3_policy_snapshot_parity"
	checkNameGovernanceMetadata  = "m3_governance_metadata_parity"
	checkNameKnowledgeProfile    = "m3_knowledge_profile_parity"
	checkNameM4Observability     = "m4_observability_contract"
	checkNameM4AdminContract     = "m4_admin_contract"
	checkNameM4BackupContract    = "m4_backup_contract"
	checkNameProtobufGeneratedGo = "protobuf_generated_files"
)

// CheckResult reports the outcome of one contract audit check.
type CheckResult struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// AuditReport summarizes the contract artifacts inspected by Audit.
type AuditReport struct {
	Root                 string        `json:"root"`
	JSONSchemaFiles      []string      `json:"json_schema_files"`
	JSONSchemaCount      int           `json:"json_schema_count"`
	LocalRefCount        int           `json:"local_ref_count"`
	OpenAPIPathCount     int           `json:"openapi_path_count"`
	OperationCount       int           `json:"operation_count"`
	OpenAPILocalRefCount int           `json:"openapi_local_ref_count"`
	ProtobufFiles        []string      `json:"protobuf_files"`
	Checks               []CheckResult `json:"checks"`
}

func (r *AuditReport) record(name, detail string, err error) error {
	result := CheckResult{Name: name, Passed: err == nil, Detail: detail}
	if err != nil {
		result.Detail = err.Error()
	}
	r.Checks = append(r.Checks, result)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// Run audits the contract artifacts under root and returns the first aggregate
// error. Use Audit when the structured report is also needed.
func Run(root string) error {
	_, err := Audit(root)
	return err
}

// Audit compiles every JSON Schema, validates the OpenAPI document and its
// references, enforces the P0/M3/M4 baseline rules, and verifies that generated
// Protobuf Go files exist.
func Audit(root string) (AuditReport, error) {
	if root == "" {
		return AuditReport{}, errors.New("contract audit root is empty")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return AuditReport{}, fmt.Errorf("resolve audit root: %w", err)
	}
	report := AuditReport{Root: absRoot}
	resolver := newRefResolver(absRoot)

	var failures []error

	schemas, schemaFiles, schemaRefs, err := auditJSONSchemas(absRoot, resolver)
	report.JSONSchemaFiles = schemaFiles
	report.JSONSchemaCount = len(schemaFiles)
	report.LocalRefCount = schemaRefs
	if err := report.record(checkJSONSchemas, fmt.Sprintf("compiled %d schemas and resolved %d local refs", len(schemaFiles), schemaRefs), err); err != nil {
		failures = append(failures, err)
	}

	openapiFile := filepath.Join(absRoot, "api", "openapi", "openapi.json")
	openapi, err := loadJSONObject(openapiFile)
	if err != nil {
		err = fmt.Errorf("load OpenAPI document: %w", err)
	} else {
		var paths, operations, refs int
		paths, operations, refs, err = auditOpenAPI(openapi, openapiFile, resolver)
		report.OpenAPIPathCount = paths
		report.OperationCount = operations
		report.OpenAPILocalRefCount = refs
	}
	if err := report.record(checkOpenAPI, fmt.Sprintf("validated %d paths, %d operations, and %d local refs", report.OpenAPIPathCount, report.OperationCount, report.OpenAPILocalRefCount), err); err != nil {
		failures = append(failures, err)
	}

	p0Checks := []struct {
		name string
		fn   func() error
	}{
		{checkNameIdempotencyScope, func() error { return checkIdempotencyScope(openapi, schemas) }},
		{checkNameSearchTextDefault, func() error { return checkSearchInlineTextDefault(openapi, schemas) }},
		{checkNameLegacyTimeoutJobID, func() error { return checkLegacy504JobID(openapi, schemas) }},
		{checkNameServiceAuth, func() error { return checkServiceAuth(openapi, schemas) }},
		{checkNameUploadContract, func() error { return checkUploadContract(openapi, schemas) }},
		{checkNamePolicySnapshot, func() error { return checkPolicySnapshotParity(openapi, schemas) }},
		{checkNameGovernanceMetadata, func() error { return checkGovernanceMetadataParity(absRoot, schemas) }},
		{checkNameKnowledgeProfile, func() error { return checkKnowledgeProfileParity(absRoot, schemas) }},
		{checkNameM4Observability, func() error { return checkM4ObservabilityContract(schemas) }},
		{checkNameM4AdminContract, func() error { return checkM4AdminContract(openapi) }},
		{checkNameM4BackupContract, func() error { return checkBackupManifestContract(schemas) }},
	}
	for _, check := range p0Checks {
		if err := report.record(check.name, "passed", check.fn()); err != nil {
			failures = append(failures, err)
		}
	}

	protoFiles, err := auditProtobufGeneratedFiles(absRoot)
	report.ProtobufFiles = protoFiles
	if err := report.record(checkNameProtobufGeneratedGo, fmt.Sprintf("found %d generated Go files", len(protoFiles)), err); err != nil {
		failures = append(failures, err)
	}

	if len(failures) != 0 {
		return report, fmt.Errorf("contract audit failed: %w", errors.Join(failures...))
	}
	return report, nil
}
