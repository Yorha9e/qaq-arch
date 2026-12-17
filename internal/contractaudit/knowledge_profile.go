package contractaudit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	"github.com/Yorha9e/qaq-arch/internal/kprofile"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const knowledgeProfileSchemaFile = "knowledge-profile-snapshot.schema.json"

var knowledgeContextFields = []struct {
	name   string
	number protoreflect.FieldNumber
}{
	{name: "knowledge_profile_id", number: 11},
	{name: "knowledge_profile_version", number: 12},
	{name: "knowledge_config_hash", number: 13},
}

func checkKnowledgeProfileParity(root string, schemas map[string]map[string]any) error {
	schema := schemas[knowledgeProfileSchemaFile]
	if schema == nil {
		return fmt.Errorf("%s is missing", knowledgeProfileSchemaFile)
	}
	message := commonv1.File_qaq_common_v1_common_proto.Messages().ByName("KnowledgeProfileSnapshot")
	if message == nil {
		return fmt.Errorf("compiled Protobuf KnowledgeProfileSnapshot is missing")
	}
	if err := checkKnowledgeMessageParity("KnowledgeProfileSnapshot", message, schema, schema, schemas); err != nil {
		return err
	}
	if err := checkKnowledgeRequestContext(schemas); err != nil {
		return err
	}
	if err := checkKnowledgeTraceFields(schemas); err != nil {
		return err
	}
	validator, err := compileKnowledgeProfileSchema(schemas)
	if err != nil {
		return err
	}

	projection := knowledgeProjectionSnapshot()
	if err := kprofile.Validate(&projection); err != nil {
		return fmt.Errorf("invalid Go knowledge-profile projection fixture: %w", err)
	}
	if err := checkKnowledgeSnapshotProjection("Go projection", &projection, validator); err != nil {
		return err
	}

	engineering, err := kprofile.CompileFile(filepath.Join(root, "deploy", "knowledge-profiles", "engineering_v1.toml"))
	if err != nil {
		return fmt.Errorf("load default engineering knowledge profile: %w", err)
	}
	if engineering.ProfileID != "engineering_v1" {
		return fmt.Errorf("default engineering knowledge profile has profile_id %q", engineering.ProfileID)
	}
	engineering.TenantID = "audit-tenant"
	engineering.ProjectID = "audit-project"
	if err := checkKnowledgeSnapshotProjection("default engineering profile", engineering, validator); err != nil {
		return err
	}
	return nil
}

func checkKnowledgeMessageParity(prefix string, message protoreflect.MessageDescriptor, object, document map[string]any, schemas map[string]map[string]any) error {
	if object["type"] != "object" {
		return fmt.Errorf("%s schema type must be object", prefix)
	}
	if object["additionalProperties"] != false {
		return fmt.Errorf("%s schema must close additionalProperties", prefix)
	}
	propertiesValue, ok := object["properties"]
	if !ok {
		return fmt.Errorf("%s schema properties are missing", prefix)
	}
	properties, ok := propertiesValue.(map[string]any)
	if !ok {
		return fmt.Errorf("%s schema properties must be an object", prefix)
	}
	required, ok := stringList(object["required"])
	if !ok {
		return fmt.Errorf("%s schema required must be a string array", prefix)
	}

	fields := message.Fields()
	protoNames := make([]string, 0, fields.Len())
	requiredProto := make([]string, 0, fields.Len())
	for index := 0; index < fields.Len(); index++ {
		field := fields.Get(index)
		name := string(field.Name())
		protoNames = append(protoNames, name)
		if !field.HasOptionalKeyword() {
			requiredProto = append(requiredProto, name)
		}
		property, ok := properties[name].(map[string]any)
		if !ok {
			return fmt.Errorf("%s schema property %s is missing or not an object", prefix, name)
		}
		if err := checkKnowledgeFieldParity(prefix+"."+name, field, property, document, schemas); err != nil {
			return err
		}
	}

	schemaNames := sortedMapKeys(properties)
	slices.Sort(protoNames)
	if !slices.Equal(protoNames, schemaNames) {
		return fmt.Errorf("%s proto fields %v do not match schema properties %v", prefix, protoNames, schemaNames)
	}
	slices.Sort(required)
	slices.Sort(requiredProto)
	if !slices.Equal(required, requiredProto) {
		return fmt.Errorf("%s schema required %v do not match required proto fields %v", prefix, required, requiredProto)
	}
	return nil
}

func checkKnowledgeFieldParity(prefix string, field protoreflect.FieldDescriptor, property, document map[string]any, schemas map[string]map[string]any) error {
	if field.IsMap() {
		schemaType, err := governanceSchemaType(property, document, schemas)
		if err != nil {
			return fmt.Errorf("%s: %w", prefix, err)
		}
		if schemaType != "object" {
			return fmt.Errorf("%s proto map does not match schema type %s", prefix, schemaType)
		}
		additional, ok := property["additionalProperties"].(map[string]any)
		if !ok {
			return fmt.Errorf("%s schema map additionalProperties are missing", prefix)
		}
		if field.MapValue().Message() != nil {
			nested, err := knowledgeSchemaObject(additional, document, string(field.MapValue().Message().Name()))
			if err != nil {
				return fmt.Errorf("%s map values: %w", prefix, err)
			}
			return checkKnowledgeMessageParity(prefix+"{}", field.MapValue().Message(), nested, document, schemas)
		}
		valueType, err := governanceSchemaType(additional, document, schemas)
		if err != nil {
			return fmt.Errorf("%s map values: %w", prefix, err)
		}
		if valueType != protoJSONType(field.MapValue().Kind()) {
			return fmt.Errorf("%s proto map value type %s does not match schema type %s", prefix, field.MapValue().Kind(), valueType)
		}
		return nil
	}

	schemaType, err := governanceSchemaType(property, document, schemas)
	if err != nil {
		return fmt.Errorf("%s: %w", prefix, err)
	}
	if field.IsList() {
		if schemaType != "array" {
			return fmt.Errorf("%s proto repeated field does not match schema type %s", prefix, schemaType)
		}
		items, ok := property["items"].(map[string]any)
		if !ok {
			return fmt.Errorf("%s schema items are missing", prefix)
		}
		if field.Message() != nil {
			nested, err := knowledgeSchemaObject(items, document, string(field.Message().Name()))
			if err != nil {
				return fmt.Errorf("%s items: %w", prefix, err)
			}
			return checkKnowledgeMessageParity(prefix+"[]", field.Message(), nested, document, schemas)
		}
		itemType, err := governanceSchemaType(items, document, schemas)
		if err != nil {
			return fmt.Errorf("%s items: %w", prefix, err)
		}
		if itemType != protoJSONType(field.Kind()) {
			return fmt.Errorf("%s proto item type %s does not match schema item type %s", prefix, field.Kind(), itemType)
		}
		return nil
	}

	if field.Message() != nil {
		nested, err := knowledgeSchemaObject(property, document, string(field.Message().Name()))
		if err != nil {
			return fmt.Errorf("%s: %w", prefix, err)
		}
		return checkKnowledgeMessageParity(prefix, field.Message(), nested, document, schemas)
	}
	if schemaType != protoJSONType(field.Kind()) {
		return fmt.Errorf("%s proto type %s does not match schema type %s", prefix, field.Kind(), schemaType)
	}
	return nil
}

func knowledgeSchemaObject(property, document map[string]any, expectedName string) (map[string]any, error) {
	ref, hasRef := property["$ref"].(string)
	if !hasRef {
		if property["type"] != "object" {
			return nil, fmt.Errorf("schema message property must have type object")
		}
		return property, nil
	}
	const prefix = "#/$defs/"
	if !strings.HasPrefix(ref, prefix) {
		return nil, fmt.Errorf("unsupported message schema ref %q", ref)
	}
	name := strings.TrimPrefix(ref, prefix)
	if name != expectedName {
		return nil, fmt.Errorf("schema ref %q does not match proto message %s", ref, expectedName)
	}
	value, ok := lookupValue(document, "$defs", name)
	if !ok {
		return nil, fmt.Errorf("schema ref %q cannot be resolved", ref)
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("schema ref %q is not an object", ref)
	}
	return object, nil
}

func checkKnowledgeRequestContext(schemas map[string]map[string]any) error {
	schema := schemas["request-context.schema.json"]
	if schema == nil {
		return fmt.Errorf("request-context.schema.json is missing")
	}
	message := commonv1.File_qaq_common_v1_common_proto.Messages().ByName("RequestContext")
	if message == nil {
		return fmt.Errorf("compiled Protobuf RequestContext is missing")
	}
	propertiesValue, ok := lookupValue(schema, "properties")
	if !ok {
		return fmt.Errorf("RequestContext schema properties are missing")
	}
	properties, ok := propertiesValue.(map[string]any)
	if !ok {
		return fmt.Errorf("RequestContext schema properties must be an object")
	}
	required, ok := stringList(schema["required"])
	if !ok {
		return fmt.Errorf("RequestContext schema required must be a string array")
	}
	for _, expected := range knowledgeContextFields {
		field := message.Fields().ByName(protoreflect.Name(expected.name))
		if field == nil {
			return fmt.Errorf("RequestContext proto field %s is missing", expected.name)
		}
		if field.Number() != expected.number {
			return fmt.Errorf("RequestContext.%s proto number = %d, want %d", expected.name, field.Number(), expected.number)
		}
		if field.IsList() || field.IsMap() || field.Kind() != protoreflect.StringKind {
			return fmt.Errorf("RequestContext.%s proto field must be a string", expected.name)
		}
		property, ok := properties[expected.name].(map[string]any)
		if !ok {
			return fmt.Errorf("RequestContext schema property %s is missing or not an object", expected.name)
		}
		schemaType, err := governanceSchemaType(property, schema, schemas)
		if err != nil {
			return fmt.Errorf("RequestContext.%s: %w", expected.name, err)
		}
		if schemaType != "string" {
			return fmt.Errorf("RequestContext.%s proto type string does not match schema type %s", expected.name, schemaType)
		}
		if slices.Contains(required, expected.name) {
			return fmt.Errorf("RequestContext.%s must remain optional", expected.name)
		}
	}
	return nil
}

func checkKnowledgeTraceFields(schemas map[string]map[string]any) error {
	schema := schemas["trace.schema.json"]
	if schema == nil {
		return fmt.Errorf("trace.schema.json is missing")
	}
	propertiesValue, ok := lookupValue(schema, "properties", "fields", "properties")
	if !ok {
		return fmt.Errorf("trace schema fields properties are missing")
	}
	properties, ok := propertiesValue.(map[string]any)
	if !ok {
		return fmt.Errorf("trace schema fields properties must be an object")
	}
	for _, expected := range knowledgeContextFields {
		property, ok := properties[expected.name].(map[string]any)
		if !ok {
			return fmt.Errorf("trace schema fields property %s is missing or not an object", expected.name)
		}
		schemaType, err := governanceSchemaType(property, schema, schemas)
		if err != nil {
			return fmt.Errorf("trace fields.%s: %w", expected.name, err)
		}
		if schemaType != "string" {
			return fmt.Errorf("trace fields.%s schema type = %s, want string", expected.name, schemaType)
		}
	}
	return nil
}

func compileKnowledgeProfileSchema(schemas map[string]map[string]any) (*jsonschema.Schema, error) {
	compiler := jsonschema.NewCompiler()
	for name, document := range schemas {
		if err := compiler.AddResource(name, document); err != nil {
			return nil, fmt.Errorf("register knowledge profile schema resource %s: %w", name, err)
		}
	}
	validator, err := compiler.Compile(knowledgeProfileSchemaFile)
	if err != nil {
		return nil, fmt.Errorf("compile knowledge profile snapshot schema: %w", err)
	}
	return validator, nil
}

func checkKnowledgeSnapshotProjection(label string, snapshot *kprofile.Snapshot, validator *jsonschema.Schema) error {
	if snapshot == nil {
		return fmt.Errorf("%s knowledge-profile snapshot is nil", label)
	}
	goObject, err := knowledgeJSONObject(snapshot)
	if err != nil {
		return fmt.Errorf("marshal %s Go snapshot: %w", label, err)
	}
	protoObject, err := knowledgeProtoJSONObject(snapshot)
	if err != nil {
		return fmt.Errorf("marshal %s Go->Proto snapshot: %w", label, err)
	}
	if err := checkKnowledgeGoProtoObject(label, snapshot.ToProto().ProtoReflect().Descriptor(), goObject, protoObject); err != nil {
		return err
	}
	if err := validator.Validate(protoObject); err != nil {
		return fmt.Errorf("%s ToProto does not satisfy %s: %w", label, knowledgeProfileSchemaFile, err)
	}
	return nil
}

func knowledgeJSONObject(value any) (map[string]any, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return decodeKnowledgeObject(encoded)
}

func knowledgeProtoJSONObject(snapshot *kprofile.Snapshot) (map[string]any, error) {
	encoded, err := (protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}).Marshal(snapshot.ToProto())
	if err != nil {
		return nil, err
	}
	return decodeKnowledgeObject(encoded)
}

func decodeKnowledgeObject(encoded []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, fmt.Errorf("JSON projection must be an object")
	}
	return object, nil
}

func checkKnowledgeGoProtoObject(prefix string, message protoreflect.MessageDescriptor, goObject, protoObject map[string]any) error {
	fields := message.Fields()
	expected := make([]string, 0, fields.Len())
	for index := 0; index < fields.Len(); index++ {
		expected = append(expected, string(fields.Get(index).Name()))
	}
	slices.Sort(expected)
	if goNames := sortedMapKeys(goObject); !slices.Equal(goNames, expected) {
		return fmt.Errorf("%s Go JSON fields %v do not match proto fields %v", prefix, goNames, expected)
	}
	if protoNames := sortedMapKeys(protoObject); !slices.Equal(protoNames, expected) {
		return fmt.Errorf("%s Proto JSON fields %v do not match proto fields %v", prefix, protoNames, expected)
	}

	for index := 0; index < fields.Len(); index++ {
		field := fields.Get(index)
		name := string(field.Name())
		goValue := goObject[name]
		protoValue := protoObject[name]
		fieldPrefix := prefix + "." + name
		switch {
		case field.IsMap():
			goMap, ok := knowledgeGoMap(goValue)
			if !ok {
				return fmt.Errorf("%s Go JSON value is not a map", fieldPrefix)
			}
			protoMap, ok := protoValue.(map[string]any)
			if !ok {
				return fmt.Errorf("%s Proto JSON value is not a map", fieldPrefix)
			}
			if len(goMap) != len(protoMap) {
				return fmt.Errorf("%s Go/Proto map sizes = %d/%d", fieldPrefix, len(goMap), len(protoMap))
			}
			for key, goItem := range goMap {
				protoItem, exists := protoMap[key]
				if !exists {
					return fmt.Errorf("%s Proto JSON map key %q is missing", fieldPrefix, key)
				}
				if field.MapValue().Message() != nil {
					goItemObject, ok := goItem.(map[string]any)
					if !ok {
						return fmt.Errorf("%s[%q] Go JSON value is not an object", fieldPrefix, key)
					}
					protoItemObject, ok := protoItem.(map[string]any)
					if !ok {
						return fmt.Errorf("%s[%q] Proto JSON value is not an object", fieldPrefix, key)
					}
					if err := checkKnowledgeGoProtoObject(fmt.Sprintf("%s[%q]", fieldPrefix, key), field.MapValue().Message(), goItemObject, protoItemObject); err != nil {
						return err
					}
					continue
				}
				if !knowledgeValuesEqual(goItem, protoItem) {
					return fmt.Errorf("%s[%q] Go->Proto projection = %#v, Go JSON = %#v", fieldPrefix, key, protoItem, goItem)
				}
			}
		case field.IsList():
			goList, ok := knowledgeGoList(goValue)
			if !ok {
				return fmt.Errorf("%s Go JSON value is not a list", fieldPrefix)
			}
			protoList, ok := protoValue.([]any)
			if !ok {
				return fmt.Errorf("%s Proto JSON value is not a list", fieldPrefix)
			}
			if len(goList) != len(protoList) {
				return fmt.Errorf("%s Go/Proto list sizes = %d/%d", fieldPrefix, len(goList), len(protoList))
			}
			for itemIndex, goItem := range goList {
				protoItem := protoList[itemIndex]
				if field.Message() != nil {
					goItemObject, ok := goItem.(map[string]any)
					if !ok {
						return fmt.Errorf("%s[%d] Go JSON value is not an object", fieldPrefix, itemIndex)
					}
					protoItemObject, ok := protoItem.(map[string]any)
					if !ok {
						return fmt.Errorf("%s[%d] Proto JSON value is not an object", fieldPrefix, itemIndex)
					}
					if err := checkKnowledgeGoProtoObject(fmt.Sprintf("%s[%d]", fieldPrefix, itemIndex), field.Message(), goItemObject, protoItemObject); err != nil {
						return err
					}
					continue
				}
				if !knowledgeValuesEqual(goItem, protoItem) {
					return fmt.Errorf("%s[%d] Go->Proto projection = %#v, Go JSON = %#v", fieldPrefix, itemIndex, protoItem, goItem)
				}
			}
		case field.Message() != nil:
			goObjectValue, ok := goValue.(map[string]any)
			if !ok {
				return fmt.Errorf("%s Go JSON value is not an object", fieldPrefix)
			}
			protoObjectValue, ok := protoValue.(map[string]any)
			if !ok {
				return fmt.Errorf("%s Proto JSON value is not an object", fieldPrefix)
			}
			if err := checkKnowledgeGoProtoObject(fieldPrefix, field.Message(), goObjectValue, protoObjectValue); err != nil {
				return err
			}
		default:
			if !knowledgeValuesEqual(goValue, protoValue) {
				return fmt.Errorf("%s Go->Proto projection = %#v, Go JSON = %#v", fieldPrefix, protoValue, goValue)
			}
		}
	}
	return nil
}

func knowledgeGoList(value any) ([]any, bool) {
	if value == nil {
		return []any{}, true
	}
	items, ok := value.([]any)
	return items, ok
}

func knowledgeGoMap(value any) (map[string]any, bool) {
	if value == nil {
		return map[string]any{}, true
	}
	items, ok := value.(map[string]any)
	return items, ok
}

func knowledgeValuesEqual(left, right any) bool {
	if reflect.DeepEqual(left, right) {
		return true
	}
	leftNumber, leftOK := policyNumber(left)
	rightNumber, rightOK := policyNumber(right)
	return leftOK && rightOK && leftNumber == rightNumber
}

func knowledgeProjectionSnapshot() kprofile.Snapshot {
	return kprofile.Snapshot{
		SchemaVersion:   "1",
		ProfileID:       "audit-profile",
		ProfileVersion:  "9.8.7+audit",
		ConfigHash:      strings.Repeat("b", 64),
		TenantID:        "tenant-proto",
		ProjectID:       "project-proto",
		VisibleFields:   []string{"title", "status"},
		HiddenFields:    []string{"chat_confirmed"},
		ProtectedFields: []string{"tenant_id", "project_id"},
		FieldMappings:   map[string]string{"source_type": "source_type", "doc_path": "doc_path"},
		StatusMapping:   map[string]string{"active": "active", "pending": "pending"},
		Timeline: kprofile.TimelineConfig{
			Enabled:        true,
			UseForCredit:   true,
			EntityKey:      []string{"project_id"},
			DistanceSource: "relevant_events",
			EventTypes:     []string{"document_updated"},
			CoverageField:  "timeline_coverage",
			DistanceBands: []kprofile.DistanceBand{
				{Max: 8, Multiplier: 0.75},
				{Max: -1, Multiplier: 0.5},
			},
		},
		Liveness: kprofile.LivenessConfig{
			RuleVersion:         "business-liveness-v1",
			Priority:            []string{"not_covered", "conflict", "stale", "suspect", "current", "stable", "unknown"},
			StableRequiresHuman: true,
			Rules: map[string]string{
				"not_covered": "no_timeline_or_governance_signal",
				"conflict":    "unresolved_current_candidates",
				"stale":       "superseded_or_deprecated_or_historical",
				"suspect":     "proposed_or_pending_or_overdue",
				"current":     "confirmed_and_effective",
				"stable":      "human_confirmed_with_review_evidence",
				"unknown":     "insufficient_evidence",
			},
		},
		Credit: kprofile.CreditBindings{
			Formula:        "credit-v1",
			FreshSource:    "business_timeline",
			AuthSource:     "source_type",
			ScopeSource:    "project_scope",
			AnchorSource:   "source_precision",
			ConflictSource: "relation",
		},
		Defaults: kprofile.Defaults{
			MissingCoverage: "NOT_COVERED",
			UnknownFresh:    0.42,
		},
		Compatibility: kprofile.CompatibilityConfig{LegacySync: true},
	}
}
