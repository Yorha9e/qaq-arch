package contractaudit

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	indexv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/index/v1"
	workerv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/worker/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type governanceDefinition struct {
	protoName      string
	goTypeName     string
	statusValues   []string
	anchorValues   []string
	optionalFields []string
}

func checkGovernanceMetadataParity(root string, schemas map[string]map[string]any) error {
	schema := schemas["evidence-bundle.schema.json"]
	if schema == nil {
		return fmt.Errorf("evidence-bundle.schema.json is missing")
	}
	definitions := []governanceDefinition{
		{
			protoName:    "RawCandidate",
			goTypeName:   "rawCandidateView",
			statusValues: []string{"active", "pending", "historical", "deprecated"},
			anchorValues: []string{"resolved", "drifted", "unresolved", "unknown"},
		},
		{
			protoName:      "Representative",
			goTypeName:     "representativeView",
			statusValues:   []string{"active", "pending", "historical"},
			anchorValues:   []string{"resolved", "drifted", "unknown"},
			optionalFields: []string{"document_id", "current_document_version"},
		},
	}
	for _, definition := range definitions {
		if err := checkGovernanceDefinition(root, schema, schemas, definition); err != nil {
			return err
		}
	}
	return checkEntryWriteGovernanceParity(schemas)
}

func checkEntryWriteGovernanceParity(schemas map[string]map[string]any) error {
	schema := schemas["job.schema.json"]
	if schema == nil {
		return fmt.Errorf("job.schema.json is missing")
	}
	definitionObject, ok := lookupValue(schema, "$defs", "EntryWrite")
	if !ok {
		return fmt.Errorf("job schema EntryWrite is missing")
	}
	definition, ok := definitionObject.(map[string]any)
	if !ok {
		return fmt.Errorf("job schema EntryWrite must be an object")
	}
	propertiesValue, ok := lookupValue(definition, "properties")
	if !ok {
		return fmt.Errorf("EntryWrite properties are missing")
	}
	properties, ok := propertiesValue.(map[string]any)
	if !ok {
		return fmt.Errorf("EntryWrite properties must be an object")
	}
	required, ok := stringList(definition["required"])
	if !ok {
		return fmt.Errorf("EntryWrite required must be a string array")
	}
	message := workerv1.File_qaq_worker_v1_worker_proto.Messages().ByName("Entry")
	if message == nil {
		return fmt.Errorf("compiled Protobuf Entry is missing")
	}
	protoNames := make([]string, 0, message.Fields().Len())
	for i := 0; i < message.Fields().Len(); i++ {
		field := message.Fields().Get(i)
		protoNames = append(protoNames, string(field.Name()))
		property, ok := properties[string(field.Name())].(map[string]any)
		if !ok {
			return fmt.Errorf("EntryWrite schema property %s is missing or not an object", field.Name())
		}
		if err := checkGovernanceFieldType("EntryWrite", field, property, schema, schemas); err != nil {
			return err
		}
	}
	schemaNames := sortedMapKeys(properties)
	slices.Sort(protoNames)
	if !slices.Equal(protoNames, schemaNames) {
		return fmt.Errorf("EntryWrite proto fields %v do not match schema properties %v", protoNames, schemaNames)
	}
	optional := map[string]bool{"id": true, "supersedes_id": true, "alias_of": true, "conflict_with": true, "source_ref": true}
	requiredProto := make([]string, 0, len(protoNames))
	for _, name := range protoNames {
		if !optional[name] {
			requiredProto = append(requiredProto, name)
		}
	}
	slices.Sort(required)
	if !slices.Equal(required, requiredProto) {
		return fmt.Errorf("EntryWrite required %v do not match required proto fields %v", required, requiredProto)
	}
	if err := checkGovernanceEnum("EntryWrite", "status", properties, []string{"active", "pending"}); err != nil {
		return err
	}
	return checkGovernanceEnum("EntryWrite", "source_type", properties, []string{"formal", "project_doc", "meeting", "chat"})
}

func checkGovernanceDefinition(root string, schema map[string]any, schemas map[string]map[string]any, definition governanceDefinition) error {
	definitionObject, ok := lookupValue(schema, "$defs", definition.protoName)
	if !ok {
		return fmt.Errorf("evidence schema definition %s is missing", definition.protoName)
	}
	definitionMap, ok := definitionObject.(map[string]any)
	if !ok {
		return fmt.Errorf("evidence schema definition %s must be an object", definition.protoName)
	}
	propertiesValue, ok := lookupValue(definitionMap, "properties")
	if !ok {
		return fmt.Errorf("%s properties are missing", definition.protoName)
	}
	properties, ok := propertiesValue.(map[string]any)
	if !ok {
		return fmt.Errorf("%s properties must be an object", definition.protoName)
	}
	required, ok := stringList(definitionMap["required"])
	if !ok {
		return fmt.Errorf("%s required must be a string array", definition.protoName)
	}

	message := indexv1.File_qaq_index_v1_index_proto.Messages().ByName(protoreflect.Name(definition.protoName))
	if message == nil {
		return fmt.Errorf("compiled Protobuf %s is missing", definition.protoName)
	}
	protoNames := make([]string, 0, message.Fields().Len())
	for i := 0; i < message.Fields().Len(); i++ {
		field := message.Fields().Get(i)
		protoNames = append(protoNames, string(field.Name()))
		property, ok := properties[string(field.Name())].(map[string]any)
		if !ok {
			return fmt.Errorf("%s schema property %s is missing or not an object", definition.protoName, field.Name())
		}
		if err := checkGovernanceFieldType(definition.protoName, field, property, schema, schemas); err != nil {
			return err
		}
	}
	schemaNames := sortedMapKeys(properties)
	slices.Sort(protoNames)
	if !slices.Equal(protoNames, schemaNames) {
		return fmt.Errorf("%s proto fields %v do not match schema properties %v", definition.protoName, protoNames, schemaNames)
	}
	requiredProtoNames := make([]string, 0, len(protoNames))
	for _, name := range protoNames {
		if !slices.Contains(definition.optionalFields, name) {
			requiredProtoNames = append(requiredProtoNames, name)
		}
	}
	slices.Sort(required)
	if !slices.Equal(required, requiredProtoNames) {
		return fmt.Errorf("%s required %v do not match required proto fields %v", definition.protoName, required, requiredProtoNames)
	}

	goProperties, goRequired, err := readGovernanceViewFields(root, definition.goTypeName)
	if err != nil {
		return err
	}
	if !slices.Equal(goProperties, schemaNames) {
		return fmt.Errorf("%s Go JSON fields %v do not match schema properties %v", definition.goTypeName, goProperties, schemaNames)
	}
	slices.Sort(goRequired)
	if !slices.Equal(goRequired, required) {
		return fmt.Errorf("%s Go required JSON fields %v do not match schema required %v", definition.goTypeName, goRequired, required)
	}

	if err := checkGovernanceEnum(definition.protoName, "status", properties, definition.statusValues); err != nil {
		return err
	}
	if err := checkGovernanceEnum(definition.protoName, "source_type", properties, []string{"formal", "project_doc", "meeting", "chat"}); err != nil {
		return err
	}
	if err := checkGovernanceEnum(definition.protoName, "anchor_state", properties, definition.anchorValues); err != nil {
		return err
	}
	defaults := map[string]any{
		"status":        "active",
		"version":       json.Number("1"),
		"source_type":   "formal",
		"alias":         false,
		"conflict":      false,
		"conflict_with": []any{},
	}
	for name, expected := range defaults {
		property, ok := properties[name].(map[string]any)
		if !ok {
			return fmt.Errorf("%s schema property %s is missing", definition.protoName, name)
		}
		actual, found := property["default"]
		if !found || !reflect.DeepEqual(actual, expected) {
			return fmt.Errorf("%s.%s default = %#v, want %#v", definition.protoName, name, actual, expected)
		}
	}
	if !governanceSchemaAllowsNull(properties, "folded_into") {
		return fmt.Errorf("%s.folded_into must remain nullable", definition.protoName)
	}
	return nil
}

func checkGovernanceFieldType(messageName string, field protoreflect.FieldDescriptor, property, schema map[string]any, schemas map[string]map[string]any) error {
	schemaType, err := governanceSchemaType(property, schema, schemas)
	if err != nil {
		return fmt.Errorf("%s.%s: %w", messageName, field.Name(), err)
	}
	if field.IsList() {
		if schemaType != "array" {
			return fmt.Errorf("%s.%s proto repeated field does not match schema type %s", messageName, field.Name(), schemaType)
		}
		items, ok := property["items"].(map[string]any)
		if !ok {
			return fmt.Errorf("%s.%s schema items are missing", messageName, field.Name())
		}
		itemType, err := governanceSchemaType(items, schema, schemas)
		if err != nil {
			return fmt.Errorf("%s.%s items: %w", messageName, field.Name(), err)
		}
		if itemType != protoJSONType(field.Kind()) {
			return fmt.Errorf("%s.%s proto item type %s does not match schema item type %s", messageName, field.Name(), field.Kind(), itemType)
		}
		return nil
	}
	if schemaType != protoJSONType(field.Kind()) {
		return fmt.Errorf("%s.%s proto type %s does not match schema type %s", messageName, field.Name(), field.Kind(), schemaType)
	}
	return nil
}

func governanceSchemaType(property, schema map[string]any, schemas map[string]map[string]any) (string, error) {
	if value, ok := property["const"]; ok {
		switch value.(type) {
		case bool:
			return "boolean", nil
		case string:
			return "string", nil
		case json.Number:
			return "integer", nil
		}
	}
	if value, ok := property["type"].(string); ok {
		return value, nil
	}
	if values, ok := property["type"].([]any); ok {
		nonNull := make([]string, 0, len(values))
		for _, value := range values {
			text, ok := value.(string)
			if !ok {
				return "", fmt.Errorf("schema type array contains non-string value %#v", value)
			}
			if text != "null" {
				nonNull = append(nonNull, text)
			}
		}
		if len(nonNull) == 1 {
			return nonNull[0], nil
		}
		return "", fmt.Errorf("unsupported schema type array %v", values)
	}
	ref, ok := property["$ref"].(string)
	if !ok {
		return "", fmt.Errorf("schema property has neither type nor $ref")
	}
	var definition any
	var found bool
	if strings.HasPrefix(ref, "#/$defs/") {
		definition, found = lookupValue(schema, "$defs", strings.TrimPrefix(ref, "#/$defs/"))
	} else {
		parts := strings.SplitN(ref, "#/$defs/", 2)
		if len(parts) != 2 {
			return "", fmt.Errorf("unsupported schema ref %q", ref)
		}
		definition, found = lookupValue(schemas[parts[0]], "$defs", parts[1])
	}
	if !found {
		return "", fmt.Errorf("schema ref %q cannot be resolved", ref)
	}
	definitionObject, ok := definition.(map[string]any)
	if !ok {
		return "", fmt.Errorf("schema ref %q is not an object", ref)
	}
	value, ok := definitionObject["type"].(string)
	if !ok {
		return "", fmt.Errorf("schema ref %q has no string type", ref)
	}
	return value, nil
}

func checkGovernanceEnum(messageName, fieldName string, properties map[string]any, expected []string) error {
	property, ok := properties[fieldName].(map[string]any)
	if !ok {
		return fmt.Errorf("%s schema property %s is missing", messageName, fieldName)
	}
	actual, ok := stringList(property["enum"])
	if !ok {
		return fmt.Errorf("%s.%s enum must be a string array", messageName, fieldName)
	}
	want := append([]string(nil), expected...)
	slices.Sort(actual)
	slices.Sort(want)
	if !slices.Equal(actual, want) {
		return fmt.Errorf("%s.%s enum %v does not match %v", messageName, fieldName, actual, want)
	}
	return nil
}

func governanceSchemaAllowsNull(properties map[string]any, fieldName string) bool {
	property, ok := properties[fieldName].(map[string]any)
	if !ok {
		return false
	}
	if property["type"] == "null" {
		return true
	}
	values, _ := property["type"].([]any)
	for _, value := range values {
		if value == "null" {
			return true
		}
	}
	return false
}

func readGovernanceViewFields(root, typeName string) ([]string, []string, error) {
	path := filepath.Join(root, "internal", "qaqd", "views.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("parse qaqd governance views: %w", err)
	}
	properties := make([]string, 0)
	required := make([]string, 0)
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok || general.Tok != token.TYPE {
			continue
		}
		for _, spec := range general.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if !ok || typeSpec.Name.Name != typeName {
				continue
			}
			structure, ok := typeSpec.Type.(*ast.StructType)
			if !ok {
				return nil, nil, fmt.Errorf("qaqd %s must be a struct", typeName)
			}
			for _, field := range structure.Fields.List {
				if len(field.Names) == 0 || !ast.IsExported(field.Names[0].Name) {
					continue
				}
				if field.Tag == nil {
					return nil, nil, fmt.Errorf("qaqd %s field %s has no json tag", typeName, fieldName(field))
				}
				tag, err := strconv.Unquote(field.Tag.Value)
				if err != nil {
					return nil, nil, fmt.Errorf("qaqd %s field %s has invalid json tag: %w", typeName, fieldName(field), err)
				}
				jsonTag, ok := reflect.StructTag(tag).Lookup("json")
				if !ok || jsonTag == "-" {
					return nil, nil, fmt.Errorf("qaqd %s field %s has no usable json tag", typeName, fieldName(field))
				}
				parts := strings.Split(jsonTag, ",")
				if parts[0] == "" {
					return nil, nil, fmt.Errorf("qaqd %s field %s has empty json name", typeName, fieldName(field))
				}
				properties = append(properties, parts[0])
				if !slices.Contains(parts[1:], "omitempty") {
					required = append(required, parts[0])
				}
			}
			slices.Sort(properties)
			slices.Sort(required)
			return properties, required, nil
		}
	}
	return nil, nil, fmt.Errorf("qaqd governance view %s is missing", typeName)
}

func fieldName(field *ast.Field) string {
	if len(field.Names) == 0 {
		return "<embedded>"
	}
	return field.Names[0].Name
}

func sortedMapKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
