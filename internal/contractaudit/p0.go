package contractaudit

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var idempotencyScope = []string{
	"tenant_id",
	"actor_or_service_identity",
	"job_type",
	"idempotency_key",
}

var legacySyncWritePaths = []string{
	"/v1/ingest",
	"/v1/feedback",
	"/v1/feedback/regression",
	"/v1/feedback/rollback",
	"/v1/entries",
}

func checkIdempotencyScope(openapi map[string]any, schemas map[string]map[string]any) error {
	rawScope, found := lookupValue(openapi, "x-idempotency-key-scope")
	scope, ok := stringList(rawScope)
	if !found {
		return errors.New("x-idempotency-key-scope is missing")
	}
	if !ok || !slices.Equal(scope, idempotencyScope) {
		return fmt.Errorf("x-idempotency-key-scope must be %v", idempotencyScope)
	}

	openAPIRequest, ok := lookupValue(openapi, "components", "schemas", "CreateJobRequest", "required")
	if !ok || !hasStrings(openAPIRequest, "context", "job_type", "idempotency_key") {
		return errors.New("OpenAPI CreateJobRequest must require context, job_type, and idempotency_key")
	}
	jobSchema := schemas["job.schema.json"]
	jsonRequest, ok := lookupValue(jobSchema, "$defs", "CreateJobRequest", "required")
	if !ok || !hasStrings(jsonRequest, "context", "job_type", "idempotency_key") {
		return errors.New("job.schema.json CreateJobRequest must require context, job_type, and idempotency_key")
	}
	contextRequired, ok := lookupValue(schemas["request-context.schema.json"], "required")
	if !ok || !hasStrings(contextRequired, "tenant_id", "actor_or_service_identity") {
		return errors.New("request-context.schema.json must require tenant_id and actor_or_service_identity")
	}

	parameters, ok := lookupValue(openapi, "paths", "/v1/jobs/lookup", "get", "parameters")
	if !ok {
		return errors.New("GET /v1/jobs/lookup is missing")
	}
	parameterRefs := make(map[string]bool)
	for _, rawParameter := range objectSlice(parameters) {
		if reference, ok := rawParameter["$ref"].(string); ok {
			parameterRefs[reference] = true
		}
	}
	if !parameterRefs["#/components/parameters/JobTypeQuery"] || !parameterRefs["#/components/parameters/IdempotencyKeyQuery"] {
		return errors.New("GET /v1/jobs/lookup must accept job_type and idempotency_key")
	}
	return nil
}

func checkSearchInlineTextDefault(openapi map[string]any, schemas map[string]map[string]any) error {
	policy := schemas["policy-snapshot.schema.json"]
	limit, ok := lookupValue(policy, "properties", "search_inline_text_max_chars")
	if !ok {
		return errors.New("PolicySnapshot search_inline_text_max_chars is missing")
	}
	limitObject, ok := limit.(map[string]any)
	if !ok {
		return errors.New("PolicySnapshot search_inline_text_max_chars must be a schema object")
	}
	if !numberEqual(limitObject["default"], 0) {
		return errors.New("PolicySnapshot search_inline_text_max_chars default must be 0")
	}
	if !numberEqual(limitObject["minimum"], 0) {
		return errors.New("PolicySnapshot search_inline_text_max_chars minimum must be 0")
	}
	policyRequired, ok := lookupValue(policy, "required")
	if !ok || !hasStrings(policyRequired, "search_inline_text_max_chars") {
		return errors.New("PolicySnapshot must require search_inline_text_max_chars")
	}

	for _, schemaName := range []string{"SearchRequest", "LegacyRetrieveRequest"} {
		properties, ok := lookupValue(openapi, "components", "schemas", schemaName, "properties")
		if !ok {
			return fmt.Errorf("OpenAPI %s properties are missing", schemaName)
		}
		propertyMap, ok := properties.(map[string]any)
		if !ok {
			return fmt.Errorf("OpenAPI %s properties must be an object", schemaName)
		}
		if _, exposed := propertyMap["search_inline_text_max_chars"]; exposed {
			return fmt.Errorf("OpenAPI %s must not expose search_inline_text_max_chars as a client override", schemaName)
		}
	}
	return nil
}

func checkLegacy504JobID(openapi map[string]any, schemas map[string]map[string]any) error {
	rawPaths, found := lookupValue(openapi, "x-legacy-sync-adapters", "paths")
	adapterPaths, ok := stringList(rawPaths)
	if !found {
		return errors.New("x-legacy-sync-adapters.paths is missing")
	}
	if !ok {
		return errors.New("x-legacy-sync-adapters.paths is missing")
	}
	for _, path := range legacySyncWritePaths {
		if !slices.Contains(adapterPaths, path) {
			return fmt.Errorf("x-legacy-sync-adapters.paths is missing %s", path)
		}
		responseRef, ok := lookupValue(openapi, "paths", path, "post", "responses", "504", "$ref")
		if !ok || responseRef != "#/components/responses/LegacySyncTimeout" {
			return fmt.Errorf("%s must use LegacySyncTimeout for HTTP 504", path)
		}
	}

	responseSchemaRef, ok := lookupValue(openapi, "components", "responses", "LegacySyncTimeout", "content", "application/json", "schema", "$ref")
	if !ok || responseSchemaRef != "#/components/schemas/LegacySyncTimeoutError" {
		return errors.New("LegacySyncTimeout must reference LegacySyncTimeoutError")
	}

	errorSchema := schemas["error-envelope.schema.json"]
	timeoutRequired, ok := lookupValue(errorSchema, "$defs", "LegacySyncTimeoutError", "required")
	if !ok || !hasStrings(timeoutRequired, "schema_version", "error") {
		return errors.New("LegacySyncTimeoutError must require schema_version and error")
	}
	errorRequired, ok := lookupValue(errorSchema, "$defs", "LegacySyncTimeoutError", "properties", "error", "required")
	if !ok || !hasStrings(errorRequired, "details") {
		return errors.New("LegacySyncTimeoutError.error must require details")
	}
	retryable, ok := lookupValue(errorSchema, "$defs", "LegacySyncTimeoutError", "properties", "error", "properties", "retryable", "const")
	if !ok || retryable != true {
		return errors.New("LegacySyncTimeoutError must be retryable")
	}
	detailsRequired, ok := lookupValue(errorSchema, "$defs", "LegacySyncTimeoutError", "properties", "error", "properties", "details", "required")
	if !ok || !hasStrings(detailsRequired, "job_id") {
		return errors.New("LegacySyncTimeoutError details must require job_id")
	}
	jobID, ok := lookupValue(errorSchema, "$defs", "LegacySyncTimeoutError", "properties", "error", "properties", "details", "properties", "job_id")
	if !ok {
		return errors.New("LegacySyncTimeoutError details.job_id is missing")
	}
	jobIDObject, ok := jobID.(map[string]any)
	if !ok || jobIDObject["type"] != "string" {
		return errors.New("LegacySyncTimeoutError details.job_id must be a string schema")
	}
	pattern, _ := jobIDObject["pattern"].(string)
	if pattern == "" {
		return errors.New("LegacySyncTimeoutError details.job_id must have a non-empty pattern")
	}
	adapter, ok := lookupValue(errorSchema, "$defs", "LegacySyncTimeoutError", "properties", "error", "properties", "details", "properties", "adapter", "const")
	if !ok || adapter != "legacy_sync" {
		return errors.New("LegacySyncTimeoutError details.adapter must be legacy_sync")
	}

	mappings, ok := lookupValue(openapi, "x-legacy-sync-adapters", "error_mapping")
	if !ok {
		return errors.New("x-legacy-sync-adapters.error_mapping is missing")
	}
	foundTimeoutMapping := false
	for _, rawMapping := range objectSlice(mappings) {
		if !numberEqual(rawMapping["http_status"], 504) {
			continue
		}
		required, ok := stringList(rawMapping["details_required"])
		if !ok || !slices.Contains(required, "job_id") {
			return errors.New("legacy 504 mapping must require details.job_id")
		}
		foundTimeoutMapping = true
	}
	if !foundTimeoutMapping {
		return errors.New("x-legacy-sync-adapters.error_mapping has no 504 mapping")
	}
	return nil
}

func checkServiceAuth(openapi map[string]any, schemas map[string]map[string]any) error {
	deployment := schemas["deployment.schema.json"]
	mode, ok := lookupValue(deployment, "properties", "service_auth", "properties", "mode")
	if !ok {
		return errors.New("deployment service_auth.mode is missing")
	}
	modeObject, ok := mode.(map[string]any)
	if !ok {
		return errors.New("deployment service_auth.mode must be a schema object")
	}
	modes, ok := stringList(modeObject["enum"])
	if !ok || !slices.Contains(modes, "mtls") || !slices.Contains(modes, "insecure_dev") {
		return errors.New("deployment service_auth.mode must allow mtls and explicit insecure_dev")
	}
	if modeObject["default"] != "mtls" {
		return errors.New("deployment service_auth.mode default must be mtls")
	}

	devMode, ok := lookupValue(deployment, "x-dev-mode", "insecure_dev")
	if !ok {
		return errors.New("deployment x-dev-mode.insecure_dev is missing")
	}
	devModeObject, ok := devMode.(map[string]any)
	if !ok || devModeObject["explicit"] != true || devModeObject["production_allowed"] != false || devModeObject["requires_warning_acknowledged"] != true {
		return errors.New("deployment insecure_dev must be explicit, non-production, and warning-acknowledged")
	}

	allOf, ok := deployment["allOf"].([]any)
	if !ok {
		return errors.New("deployment allOf rules are missing")
	}
	productionMTLS := false
	for _, rawRule := range allOf {
		rule, ok := rawRule.(map[string]any)
		if !ok {
			continue
		}
		environment, _ := lookupValue(rule, "if", "properties", "environment", "const")
		productionMode, _ := lookupValue(rule, "then", "properties", "service_auth", "properties", "mode", "const")
		if environment == "production" && productionMode == "mtls" {
			productionMTLS = true
		}
	}
	if !productionMTLS {
		return errors.New("deployment schema does not force mtls in production")
	}

	serviceAuth, ok := lookupValue(deployment, "properties", "service_auth")
	if !ok {
		return errors.New("deployment service_auth schema is missing")
	}
	serviceAuthObject, ok := serviceAuth.(map[string]any)
	if !ok {
		return errors.New("deployment service_auth must be an object schema")
	}
	authAllOf, ok := serviceAuthObject["allOf"].([]any)
	if !ok {
		return errors.New("deployment service_auth allOf rules are missing")
	}
	insecureRequiresAcknowledgement := false
	for _, rawRule := range authAllOf {
		rule, ok := rawRule.(map[string]any)
		if !ok {
			continue
		}
		conditionMode, _ := lookupValue(rule, "if", "properties", "mode", "const")
		acknowledged, _ := lookupValue(rule, "then", "properties", "warning_acknowledged", "const")
		if conditionMode == "insecure_dev" && acknowledged == true {
			insecureRequiresAcknowledgement = true
		}
	}
	if !insecureRequiresAcknowledgement {
		return errors.New("deployment schema does not require warning acknowledgement for insecure_dev")
	}

	openAPIDevMode, ok := lookupValue(openapi, "x-dev-mode", "service_auth.mode")
	if !ok {
		return errors.New("OpenAPI x-dev-mode service_auth.mode is missing")
	}
	openAPIDevObject, ok := openAPIDevMode.(map[string]any)
	if !ok {
		return errors.New("OpenAPI x-dev-mode service_auth.mode must be an object")
	}
	allowed, ok := stringList(openAPIDevObject["allowed"])
	if !ok || !slices.Contains(allowed, "mtls") || !slices.Contains(allowed, "insecure_dev") {
		return errors.New("OpenAPI service_auth.mode.allowed must contain mtls and insecure_dev")
	}
	rawProductionAllowed, found := lookupValue(openAPIDevObject, "production", "allowed")
	productionAllowed, ok := stringList(rawProductionAllowed)
	if !found {
		return errors.New("OpenAPI production service_auth.mode.allowed is missing")
	}
	if !ok || !slices.Equal(productionAllowed, []string{"mtls"}) {
		return errors.New("OpenAPI production service_auth.mode.allowed must be exactly [mtls]")
	}
	openAPIInsecure, ok := lookupValue(openAPIDevObject, "insecure_dev")
	if !ok {
		return errors.New("OpenAPI x-dev-mode.insecure_dev is missing")
	}
	openAPIInsecureObject, ok := openAPIInsecure.(map[string]any)
	if !ok || openAPIInsecureObject["explicit"] != true || openAPIInsecureObject["requires_warning_acknowledged"] != true {
		return errors.New("OpenAPI insecure_dev must be explicit and warning-acknowledged")
	}
	mtlsType, ok := lookupValue(openapi, "components", "securitySchemes", "mutualTLS", "type")
	if !ok || mtlsType != "mutualTLS" {
		return errors.New("OpenAPI mutualTLS security scheme is missing")
	}
	return nil
}

func checkUploadContract(openapi map[string]any, schemas map[string]map[string]any) error {
	for _, route := range []struct {
		path   string
		method string
	}{
		{path: "/v1/uploads", method: "post"},
		{path: "/v1/uploads/{upload_id}/files/{file_id}", method: "put"},
		{path: "/v1/uploads/{upload_id}/commit", method: "post"},
		{path: "/v1/uploads/{upload_id}", method: "get"},
	} {
		if _, ok := lookupValue(openapi, "paths", route.path, route.method); !ok {
			return fmt.Errorf("OpenAPI upload route %s %s is missing", strings.ToUpper(route.method), route.path)
		}
	}
	uploadSchema := schemas["upload.schema.json"]
	sessionRequired, ok := lookupValue(uploadSchema, "$defs", "UploadSession", "required")
	if !ok || !hasStrings(sessionRequired, "schema_version", "manifest_sha256", "job_id") {
		return errors.New("upload.schema.json UploadSession must require schema_version, manifest_sha256, and job_id")
	}
	formats, ok := lookupValue(uploadSchema, "$defs", "UploadFileManifest", "properties", "format", "enum")
	if !ok || !slices.Equal(stringListValue(formats), []string{"md", "text"}) {
		return errors.New("upload.schema.json M3-1 formats must be exactly md/text")
	}
	jobSchema := schemas["job.schema.json"]
	payloadRequired, ok := lookupValue(jobSchema, "$defs", "UploadCommitJobPayload", "required")
	if !ok || !hasStrings(payloadRequired, "upload_id", "manifest_sha256") {
		return errors.New("job.schema.json UploadCommitJobPayload must require upload_id and manifest_sha256")
	}
	return nil
}

func stringListValue(value any) []string {
	list, _ := stringList(value)
	return list
}

func lookupValue(document any, path ...string) (any, bool) {
	current := document
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = object[key]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func stringList(value any) ([]string, bool) {
	switch list := value.(type) {
	case []string:
		return slices.Clone(list), true
	case []any:
		result := make([]string, len(list))
		for index, item := range list {
			text, ok := item.(string)
			if !ok {
				return nil, false
			}
			result[index] = text
		}
		return result, true
	default:
		return nil, false
	}
}

func hasStrings(value any, wanted ...string) bool {
	list, ok := stringList(value)
	if !ok {
		return false
	}
	for _, candidate := range wanted {
		if !slices.Contains(list, candidate) {
			return false
		}
	}
	return true
}

func objectSlice(value any) []map[string]any {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	result := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if object, ok := item.(map[string]any); ok {
			result = append(result, object)
		}
	}
	return result
}

func numberEqual(value any, wanted float64) bool {
	var number float64
	var err error
	switch value := value.(type) {
	case json.Number:
		number, err = value.Float64()
	case float64:
		number = value
	case float32:
		number = float64(value)
	case int:
		number = float64(value)
	case int64:
		number = float64(value)
	default:
		return false
	}
	if err != nil {
		return false
	}
	return number == wanted
}
