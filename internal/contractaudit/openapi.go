package contractaudit

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

var openAPIMethods = map[string]bool{
	"get":     true,
	"put":     true,
	"post":    true,
	"delete":  true,
	"options": true,
	"head":    true,
	"patch":   true,
	"trace":   true,
}

func auditOpenAPI(document map[string]any, file string, resolver *refResolver) (int, int, int, error) {
	var failures []error

	version, _ := document["openapi"].(string)
	if !strings.HasPrefix(version, "3.1.") {
		failures = append(failures, fmt.Errorf("openapi version %q is not 3.1.x", version))
	}

	pathsObject, ok := document["paths"].(map[string]any)
	if !ok || len(pathsObject) == 0 {
		failures = append(failures, errors.New("paths must be a non-empty object"))
		pathsObject = nil
	}

	pathNames := sortedKeys(pathsObject)
	operationIDs := make(map[string]string)
	operationCount := 0
	for _, pathName := range pathNames {
		if !strings.HasPrefix(pathName, "/") {
			failures = append(failures, fmt.Errorf("path %q does not start with '/'", pathName))
		}
		pathItem, ok := pathsObject[pathName].(map[string]any)
		if !ok {
			failures = append(failures, fmt.Errorf("path %q must be an object", pathName))
			continue
		}
		if reference, ok := pathItem["$ref"].(string); ok {
			resolved, _, err := resolver.resolve(fileURL(file), reference)
			if err != nil {
				failures = append(failures, fmt.Errorf("resolve path item %q: %w", pathName, err))
				continue
			}
			pathItem, ok = resolved.(map[string]any)
			if !ok {
				failures = append(failures, fmt.Errorf("path item %q reference must resolve to an object", pathName))
				continue
			}
		}

		for _, method := range sortedKeys(pathItem) {
			if !openAPIMethods[strings.ToLower(method)] {
				continue
			}
			operationCount++
			operation, ok := pathItem[method].(map[string]any)
			if !ok {
				failures = append(failures, fmt.Errorf("operation %s %s must be an object", strings.ToUpper(method), pathName))
				continue
			}
			operationID, _ := operation["operationId"].(string)
			if operationID == "" {
				failures = append(failures, fmt.Errorf("operation %s %s has no operationId", strings.ToUpper(method), pathName))
			} else if previous, exists := operationIDs[operationID]; exists {
				failures = append(failures, fmt.Errorf("duplicate operationId %q on %s and %s", operationID, previous, strings.ToUpper(method)+" "+pathName))
			} else {
				operationIDs[operationID] = strings.ToUpper(method) + " " + pathName
			}
			responses, ok := operation["responses"].(map[string]any)
			if !ok || len(responses) == 0 {
				failures = append(failures, fmt.Errorf("operation %s %s has no responses", strings.ToUpper(method), pathName))
			}
			if security, exists := operation["security"]; exists {
				if err := checkSecurityRequirements(security, document, fmt.Sprintf("operation %s %s", strings.ToUpper(method), pathName)); err != nil {
					failures = append(failures, err)
				}
			}
		}
	}

	refCount, err := checkLocalRefs(resolver, file, document)
	if err != nil {
		failures = append(failures, fmt.Errorf("resolve OpenAPI references: %w", err))
	}

	if security, exists := document["security"]; exists {
		if err := checkSecurityRequirements(security, document, "root security"); err != nil {
			failures = append(failures, err)
		}
	} else {
		failures = append(failures, errors.New("root security requirement is missing"))
	}

	if len(failures) != 0 {
		return len(pathsObject), operationCount, refCount, errors.Join(failures...)
	}
	return len(pathsObject), operationCount, refCount, nil
}

func checkSecurityRequirements(value any, document map[string]any, location string) error {
	requirements, ok := value.([]any)
	if !ok {
		return fmt.Errorf("%s must be an array", location)
	}
	if location == "root security" && len(requirements) == 0 {
		return errors.New("root security must contain at least one requirement")
	}

	components, _ := document["components"].(map[string]any)
	schemes, ok := components["securitySchemes"].(map[string]any)
	if !ok || len(schemes) == 0 {
		return fmt.Errorf("%s references security schemes, but components.securitySchemes is missing or empty", location)
	}
	for name, rawScheme := range schemes {
		scheme, ok := rawScheme.(map[string]any)
		if !ok {
			return fmt.Errorf("security scheme %q must be an object", name)
		}
		if schemeType, _ := scheme["type"].(string); schemeType == "" {
			return fmt.Errorf("security scheme %q has no type", name)
		}
	}
	for _, rawRequirement := range requirements {
		requirement, ok := rawRequirement.(map[string]any)
		if !ok {
			return fmt.Errorf("%s requirement must be an object", location)
		}
		for name := range requirement {
			if _, exists := schemes[name]; !exists {
				return fmt.Errorf("%s references undefined security scheme %q", location, name)
			}
		}
	}
	return nil
}

func sortedKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
