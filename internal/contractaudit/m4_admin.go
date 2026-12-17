package contractaudit

import (
	"fmt"
	"slices"
	"strings"
)

const m4AdminSHA256Pattern = "^[a-f0-9]{64}$"

var m4AdminContractOperations = []struct {
	path           string
	method         string
	scope          string
	responseStatus string
	responseSchema string
}{
	{path: "/v1/admin/config", method: "get", scope: "admin:read", responseStatus: "200", responseSchema: "ConfigDocument"},
	{path: "/v1/admin/config/validate", method: "post", scope: "admin:write", responseStatus: "200", responseSchema: "ConfigValidationResult"},
	{path: "/v1/admin/config/reload", method: "post", scope: "admin:write", responseStatus: "200", responseSchema: "ConfigReloadResult"},
	{path: "/v1/admin/snapshot", method: "get", scope: "admin:read", responseStatus: "200", responseSchema: "SnapshotStatus"},
	{path: "/v1/admin/snapshot/rollback", method: "post", scope: "admin:write", responseStatus: "202", responseSchema: "JobStatus"},
	{path: "/v1/admin/knowledge-profile", method: "get", scope: "admin:read", responseStatus: "200", responseSchema: "KnowledgeProfileListResponse"},
	{path: "/v1/admin/knowledge-profile/validate", method: "post", scope: "admin:write", responseStatus: "200", responseSchema: "KnowledgeProfileValidationResult"},
	{path: "/v1/admin/knowledge-profile/status", method: "get", scope: "admin:read", responseStatus: "200", responseSchema: "KnowledgeProfileSnapshot"},
	{path: "/v1/admin/knowledge-profile/reload", method: "post", scope: "admin:write", responseStatus: "200", responseSchema: "KnowledgeProfileSnapshot"},
	{path: "/v1/admin/jobs/{job_id}", method: "get", scope: "admin:read", responseStatus: "200", responseSchema: "JobStatus"},
	{path: "/v1/admin/jobs/{job_id}/retry", method: "post", scope: "admin:write", responseStatus: "202", responseSchema: "JobStatus"},
}

func checkM4AdminContract(openapi map[string]any) error {
	if err := checkAdminOperationIDsUnique(openapi); err != nil {
		return err
	}

	for _, expected := range m4AdminContractOperations {
		operation, found := lookupValue(openapi, "paths", expected.path, expected.method)
		if !found {
			return fmt.Errorf("admin route %s %s is missing", strings.ToUpper(expected.method), expected.path)
		}
		operationObject, ok := operation.(map[string]any)
		if !ok {
			return fmt.Errorf("admin operation %s %s must be an object", strings.ToUpper(expected.method), expected.path)
		}
		description, _ := operationObject["description"].(string)
		if !strings.Contains(description, expected.scope) {
			return fmt.Errorf("admin operation %s %s description must require %s", strings.ToUpper(expected.method), expected.path, expected.scope)
		}
		if strings.HasPrefix(expected.path, "/v1/admin/config") && !strings.Contains(description, "AllAccess") {
			return fmt.Errorf("admin operation %s %s description must require AllAccess", strings.ToUpper(expected.method), expected.path)
		}

		responseRef, found := lookupValue(operationObject, "responses", expected.responseStatus, "content", "application/json", "schema", "$ref")
		wantResponseRef := "#/components/schemas/" + expected.responseSchema
		if !found || responseRef != wantResponseRef {
			return fmt.Errorf("admin operation %s %s must reference %s for its %s response", strings.ToUpper(expected.method), expected.path, wantResponseRef, expected.responseStatus)
		}
		if _, found := lookupValue(openapi, "components", "schemas", expected.responseSchema); !found {
			return fmt.Errorf("admin response schema %s is missing", expected.responseSchema)
		}
	}

	if err := checkKnowledgeProfileStatusParameters(openapi); err != nil {
		return err
	}
	if err := checkKnowledgeProfileValidateRequest(openapi); err != nil {
		return err
	}
	if err := checkKnowledgeProfileValidationResult(openapi); err != nil {
		return err
	}
	if err := checkKnowledgeProfileReloadRequest(openapi); err != nil {
		return err
	}
	if err := checkSnapshotStatusTenantParameter(openapi); err != nil {
		return err
	}
	if err := checkAdminJobTenantParameter(openapi); err != nil {
		return err
	}
	if err := checkSnapshotRollbackRequest(openapi); err != nil {
		return err
	}
	if err := checkConfigValidateRequest(openapi); err != nil {
		return err
	}
	return checkConfigReloadRequest(openapi)
}

func checkAdminOperationIDsUnique(openapi map[string]any) error {
	paths, ok := openapi["paths"].(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI paths must be an object")
	}
	operationIDs := make(map[string]string)
	for _, pathName := range sortedKeys(paths) {
		pathItem, ok := paths[pathName].(map[string]any)
		if !ok {
			continue
		}
		for _, method := range sortedKeys(pathItem) {
			if !openAPIMethods[strings.ToLower(method)] {
				continue
			}
			operation, ok := pathItem[method].(map[string]any)
			if !ok {
				continue
			}
			operationID, _ := operation["operationId"].(string)
			location := strings.ToUpper(method) + " " + pathName
			if operationID == "" {
				return fmt.Errorf("operation %s has no operationId", location)
			}
			if previous, exists := operationIDs[operationID]; exists {
				return fmt.Errorf("duplicate operationId %q on %s and %s", operationID, previous, location)
			}
			operationIDs[operationID] = location
		}
	}
	return nil
}

func checkKnowledgeProfileStatusParameters(openapi map[string]any) error {
	rawParameters, found := lookupValue(openapi, "paths", "/v1/admin/knowledge-profile/status", "get", "parameters")
	if !found {
		return fmt.Errorf("GET /v1/admin/knowledge-profile/status parameters are missing")
	}
	parameters := make(map[string]map[string]any)
	for _, rawParameter := range objectSlice(rawParameters) {
		parameter := rawParameter
		if reference, ok := rawParameter["$ref"].(string); ok {
			const prefix = "#/components/parameters/"
			if !strings.HasPrefix(reference, prefix) {
				return fmt.Errorf("knowledge-profile status parameter reference %q is unsupported", reference)
			}
			value, found := lookupValue(openapi, "components", "parameters", strings.TrimPrefix(reference, prefix))
			if !found {
				return fmt.Errorf("knowledge-profile status parameter reference %q cannot be resolved", reference)
			}
			parameter, ok = value.(map[string]any)
			if !ok {
				return fmt.Errorf("knowledge-profile status parameter reference %q must resolve to an object", reference)
			}
		}
		name, _ := parameter["name"].(string)
		if parameter["in"] == "query" && name != "" {
			parameters[name] = parameter
		}
	}

	for _, expected := range []struct {
		name     string
		required bool
	}{
		{name: "tenant", required: false},
		{name: "project", required: false},
		{name: "profile", required: true},
	} {
		parameter, found := parameters[expected.name]
		if !found {
			return fmt.Errorf("GET /v1/admin/knowledge-profile/status query parameter %s is missing", expected.name)
		}
		required, _ := parameter["required"].(bool)
		if required != expected.required {
			return fmt.Errorf("GET /v1/admin/knowledge-profile/status query parameter %s required = %v, want %v", expected.name, required, expected.required)
		}
	}
	return nil
}

func checkKnowledgeProfileValidateRequest(openapi map[string]any) error {
	const schemaName = "KnowledgeProfileValidateRequest"
	if err := checkAdminRequestSchema(openapi, "/v1/admin/knowledge-profile/validate", schemaName); err != nil {
		return err
	}
	schema, found := lookupValue(openapi, "components", "schemas", schemaName)
	if !found {
		return fmt.Errorf("OpenAPI %s is missing", schemaName)
	}
	schemaObject, ok := schema.(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s must be an object", schemaName)
	}
	required, ok := stringList(schemaObject["required"])
	if !ok || !hasStrings(required, "schema_version", "content_type", "content") {
		return fmt.Errorf("OpenAPI %s must require schema_version, content_type, and content", schemaName)
	}
	properties, ok := schemaObject["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s properties are missing", schemaName)
	}
	contentType, ok := properties["content_type"].(map[string]any)
	if !ok || contentType["const"] != "application/toml" {
		return fmt.Errorf("OpenAPI %s content_type must be application/toml", schemaName)
	}
	content, ok := properties["content"].(map[string]any)
	if !ok || content["type"] != "string" {
		return fmt.Errorf("OpenAPI %s content must be a string", schemaName)
	}
	return nil
}

func checkKnowledgeProfileValidationResult(openapi map[string]any) error {
	const schemaName = "KnowledgeProfileValidationResult"
	schema, found := lookupValue(openapi, "components", "schemas", schemaName)
	if !found {
		return fmt.Errorf("OpenAPI %s is missing", schemaName)
	}
	schemaObject, ok := schema.(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s must be an object", schemaName)
	}
	required, ok := stringList(schemaObject["required"])
	if !ok || !hasStrings(required, "valid", "errors", "config_hash") {
		return fmt.Errorf("OpenAPI %s must require valid, errors, and config_hash", schemaName)
	}
	properties, ok := schemaObject["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s properties are missing", schemaName)
	}
	valid, ok := properties["valid"].(map[string]any)
	if !ok || valid["type"] != "boolean" {
		return fmt.Errorf("OpenAPI %s valid must be a boolean", schemaName)
	}
	errorsProperty, ok := properties["errors"].(map[string]any)
	if !ok || errorsProperty["type"] != "array" {
		return fmt.Errorf("OpenAPI %s errors must be an array", schemaName)
	}
	items, ok := errorsProperty["items"].(map[string]any)
	if !ok || items["$ref"] != "#/components/schemas/KnowledgeProfileValidationError" {
		return fmt.Errorf("OpenAPI %s errors must reference KnowledgeProfileValidationError", schemaName)
	}
	configHash, ok := properties["config_hash"].(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s config_hash is missing", schemaName)
	}
	types, ok := stringList(configHash["type"])
	if !ok || !slices.Contains(types, "string") || !slices.Contains(types, "null") {
		return fmt.Errorf("OpenAPI %s config_hash must be nullable", schemaName)
	}
	if configHash["pattern"] != m4AdminSHA256Pattern {
		return fmt.Errorf("OpenAPI %s config_hash must be a lower-case SHA-256", schemaName)
	}

	errorSchema, found := lookupValue(openapi, "components", "schemas", "KnowledgeProfileValidationError")
	if !found {
		return fmt.Errorf("OpenAPI KnowledgeProfileValidationError is missing")
	}
	errorObject, ok := errorSchema.(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI KnowledgeProfileValidationError must be an object")
	}
	errorRequired, ok := stringList(errorObject["required"])
	if !ok || !hasStrings(errorRequired, "code", "message") || slices.Contains(errorRequired, "line") {
		return fmt.Errorf("OpenAPI KnowledgeProfileValidationError must require code and message with optional line")
	}
	errorProperties, ok := errorObject["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI KnowledgeProfileValidationError properties are missing")
	}
	for _, name := range []string{"code", "message"} {
		property, ok := errorProperties[name].(map[string]any)
		if !ok || property["type"] != "string" {
			return fmt.Errorf("OpenAPI KnowledgeProfileValidationError %s must be a string", name)
		}
	}
	line, ok := errorProperties["line"].(map[string]any)
	if !ok || line["type"] != "integer" {
		return fmt.Errorf("OpenAPI KnowledgeProfileValidationError line must be an integer")
	}
	return nil
}

func checkKnowledgeProfileReloadRequest(openapi map[string]any) error {
	const schemaName = "KnowledgeProfileReloadRequest"
	if err := checkAdminRequestSchema(openapi, "/v1/admin/knowledge-profile/reload", schemaName); err != nil {
		return err
	}
	schema, found := lookupValue(openapi, "components", "schemas", schemaName)
	if !found {
		return fmt.Errorf("OpenAPI %s is missing", schemaName)
	}
	schemaObject, ok := schema.(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s must be an object", schemaName)
	}
	required, ok := stringList(schemaObject["required"])
	if !ok || !hasStrings(required, "schema_version", "expected_config_hash") {
		return fmt.Errorf("OpenAPI %s must require schema_version and expected_config_hash", schemaName)
	}
	properties, ok := schemaObject["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s properties are missing", schemaName)
	}
	expectedHash, ok := properties["expected_config_hash"].(map[string]any)
	if !ok || expectedHash["type"] != "string" || expectedHash["pattern"] != m4AdminSHA256Pattern {
		return fmt.Errorf("OpenAPI %s expected_config_hash must be a lower-case SHA-256", schemaName)
	}
	conflictRef, found := lookupValue(openapi, "paths", "/v1/admin/knowledge-profile/reload", "post", "responses", "409", "$ref")
	if !found || conflictRef != "#/components/responses/Conflict" {
		return fmt.Errorf("POST /v1/admin/knowledge-profile/reload must reference Conflict for HTTP 409")
	}
	return nil
}

func checkSnapshotStatusTenantParameter(openapi map[string]any) error {
	rawParameters, found := lookupValue(openapi, "paths", "/v1/admin/snapshot", "get", "parameters")
	if !found {
		return fmt.Errorf("GET /v1/admin/snapshot parameters are missing")
	}
	for _, rawParameter := range objectSlice(rawParameters) {
		parameter := rawParameter
		if parameter["name"] == "tenant" && parameter["in"] == "query" {
			required, _ := parameter["required"].(bool)
			if required {
				return fmt.Errorf("GET /v1/admin/snapshot tenant parameter must be optional")
			}
			return nil
		}
	}
	return fmt.Errorf("GET /v1/admin/snapshot tenant query parameter is missing")
}

func checkAdminJobTenantParameter(openapi map[string]any) error {
	rawParameters, found := lookupValue(openapi, "paths", "/v1/admin/jobs/{job_id}", "parameters")
	if !found {
		return fmt.Errorf("GET /v1/admin/jobs/{job_id} parameters are missing")
	}
	for _, rawParameter := range objectSlice(rawParameters) {
		parameter := rawParameter
		if parameter["name"] == "tenant" && parameter["in"] == "query" {
			required, _ := parameter["required"].(bool)
			if required {
				return fmt.Errorf("GET /v1/admin/jobs/{job_id} tenant parameter must be optional")
			}
			return nil
		}
	}
	return fmt.Errorf("GET /v1/admin/jobs/{job_id} tenant query parameter is missing")
}

func checkSnapshotRollbackRequest(openapi map[string]any) error {
	const schemaName = "SnapshotRollbackRequest"
	if err := checkAdminRequestSchema(openapi, "/v1/admin/snapshot/rollback", schemaName); err != nil {
		return err
	}
	schema, found := lookupValue(openapi, "components", "schemas", schemaName)
	if !found {
		return fmt.Errorf("OpenAPI %s is missing", schemaName)
	}
	schemaObject, ok := schema.(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s must be an object", schemaName)
	}
	required, ok := stringList(schemaObject["required"])
	if !ok || !hasStrings(required, "schema_version", "context", "target_index_version") {
		return fmt.Errorf("OpenAPI %s must require schema_version, context, and target_index_version", schemaName)
	}
	properties, ok := schemaObject["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s properties are missing", schemaName)
	}
	for _, name := range []string{"target_index_version", "expected_active_index_version"} {
		property, ok := properties[name].(map[string]any)
		if !ok || property["type"] != "string" || property["pattern"] == "" {
			return fmt.Errorf("OpenAPI %s %s must be a patterned string", schemaName, name)
		}
	}
	return nil
}

func checkConfigValidateRequest(openapi map[string]any) error {
	const schemaName = "ConfigValidateRequest"
	if err := checkAdminRequestSchema(openapi, "/v1/admin/config/validate", schemaName); err != nil {
		return err
	}
	schema, found := lookupValue(openapi, "components", "schemas", schemaName)
	if !found {
		return fmt.Errorf("OpenAPI %s is missing", schemaName)
	}
	schemaObject, ok := schema.(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s must be an object", schemaName)
	}
	required, ok := stringList(schemaObject["required"])
	if !ok || !hasStrings(required, "schema_version", "content_type", "content") {
		return fmt.Errorf("OpenAPI %s must require schema_version, content_type, and content", schemaName)
	}
	properties, ok := schemaObject["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s properties are missing", schemaName)
	}
	contentType, ok := properties["content_type"].(map[string]any)
	if !ok || contentType["const"] != "application/toml" {
		return fmt.Errorf("OpenAPI %s content_type must be application/toml", schemaName)
	}
	content, ok := properties["content"].(map[string]any)
	if !ok || content["type"] != "string" {
		return fmt.Errorf("OpenAPI %s content must be a string", schemaName)
	}
	return nil
}

func checkConfigReloadRequest(openapi map[string]any) error {
	const schemaName = "ConfigReloadRequest"
	if err := checkAdminRequestSchema(openapi, "/v1/admin/config/reload", schemaName); err != nil {
		return err
	}
	schema, found := lookupValue(openapi, "components", "schemas", schemaName)
	if !found {
		return fmt.Errorf("OpenAPI %s is missing", schemaName)
	}
	schemaObject, ok := schema.(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s must be an object", schemaName)
	}
	required, ok := stringList(schemaObject["required"])
	if !ok || !hasStrings(required, "schema_version", "expected_config_hash", "content_type", "content") {
		return fmt.Errorf("OpenAPI %s must require schema_version, expected_config_hash, content_type, and content", schemaName)
	}
	properties, ok := schemaObject["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("OpenAPI %s properties are missing", schemaName)
	}
	expectedHash, ok := properties["expected_config_hash"].(map[string]any)
	if !ok || expectedHash["type"] != "string" || expectedHash["pattern"] != m4AdminSHA256Pattern {
		return fmt.Errorf("OpenAPI %s expected_config_hash must be a lower-case SHA-256", schemaName)
	}
	conflictRef, found := lookupValue(openapi, "paths", "/v1/admin/config/reload", "post", "responses", "409", "$ref")
	if !found || conflictRef != "#/components/responses/Conflict" {
		return fmt.Errorf("POST /v1/admin/config/reload must reference Conflict for HTTP 409")
	}
	return nil
}

func checkAdminRequestSchema(openapi map[string]any, path, schemaName string) error {
	requestBody, found := lookupValue(openapi, "paths", path, "post", "requestBody")
	if !found {
		return fmt.Errorf("POST %s requestBody is missing", path)
	}
	requestBodyObject, ok := requestBody.(map[string]any)
	if !ok || requestBodyObject["required"] != true {
		return fmt.Errorf("POST %s requestBody must be required", path)
	}
	schemaRef, found := lookupValue(requestBodyObject, "content", "application/json", "schema", "$ref")
	wantRef := "#/components/schemas/" + schemaName
	if !found || schemaRef != wantRef {
		return fmt.Errorf("POST %s must reference %s for its request body", path, wantRef)
	}
	return nil
}
