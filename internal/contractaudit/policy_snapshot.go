package contractaudit

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	commonv1 "github.com/Yorha9e/qaq-arch/api/gen/go/qaq/common/v1"
	"github.com/Yorha9e/qaq-arch/internal/policy"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func checkPolicySnapshotParity(openapi map[string]any, schemas map[string]map[string]any) error {
	schema := schemas["policy-snapshot.schema.json"]
	if schema == nil {
		return fmt.Errorf("policy-snapshot.schema.json is missing")
	}
	openAPIDefault, ok := lookupValue(openapi, "components", "schemas", "SchemaVersion", "default")
	if !ok {
		return fmt.Errorf("OpenAPI SchemaVersion default is missing")
	}
	commonDefault, ok := lookupValue(schemas["common.schema.json"], "$defs", "SchemaVersion", "default")
	if !ok {
		return fmt.Errorf("common.schema.json SchemaVersion default is missing")
	}
	goDefault := policy.DefaultProfile().SchemaVersion
	if !policyValuesEqual(openAPIDefault, commonDefault) || !policyValuesEqual(commonDefault, goDefault) {
		return fmt.Errorf("SchemaVersion defaults disagree: OpenAPI=%v JSON Schema=%v Go=%q", openAPIDefault, commonDefault, goDefault)
	}
	properties, ok := lookupValue(schema, "properties")
	if !ok {
		return fmt.Errorf("PolicySnapshot properties are missing")
	}
	propertyMap, ok := properties.(map[string]any)
	if !ok {
		return fmt.Errorf("PolicySnapshot properties must be an object")
	}

	message := commonv1.File_qaq_common_v1_common_proto.Messages().ByName("PolicySnapshot")
	if message == nil {
		return fmt.Errorf("compiled Protobuf PolicySnapshot is missing")
	}
	protoFields := message.Fields()
	protoNames := make([]string, 0, protoFields.Len())
	for i := 0; i < protoFields.Len(); i++ {
		protoNames = append(protoNames, string(protoFields.Get(i).Name()))
	}
	schemaNames := make([]string, 0, len(propertyMap))
	for name := range propertyMap {
		schemaNames = append(schemaNames, name)
	}
	slices.Sort(protoNames)
	slices.Sort(schemaNames)
	if !slices.Equal(protoNames, schemaNames) {
		return fmt.Errorf("PolicySnapshot proto fields %v do not match schema properties %v", protoNames, schemaNames)
	}

	required, ok := stringList(schema["required"])
	if !ok {
		return fmt.Errorf("PolicySnapshot required must be a string array")
	}
	slices.Sort(required)
	if !slices.Equal(required, protoNames) {
		return fmt.Errorf("PolicySnapshot required %v do not match proto fields %v", required, protoNames)
	}

	for i := 0; i < protoFields.Len(); i++ {
		field := protoFields.Get(i)
		property, ok := propertyMap[string(field.Name())].(map[string]any)
		if !ok {
			return fmt.Errorf("PolicySnapshot schema property %s is missing or not an object", field.Name())
		}
		jsonType, err := policySchemaType(property, schemas)
		if err != nil {
			return fmt.Errorf("PolicySnapshot.%s: %w", field.Name(), err)
		}
		if jsonType != protoJSONType(field.Kind()) {
			return fmt.Errorf("PolicySnapshot.%s proto type %s does not match schema type %s", field.Name(), field.Kind(), jsonType)
		}
		if field.Message() != nil {
			if err := checkRecallPolicyParity(property, schemas); err != nil {
				return err
			}
		}
	}

	snapshot := policy.Snapshot{
		Profile:       policy.DefaultProfile(),
		TenantID:      "tenant",
		ProjectID:     "project",
		PolicyVersion: "1.0.0",
		ConfigHash:    strings.Repeat("a", 64),
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("marshal Go PolicySnapshot: %w", err)
	}
	var goSnapshot map[string]any
	if err := json.Unmarshal(encoded, &goSnapshot); err != nil {
		return fmt.Errorf("decode Go PolicySnapshot: %w", err)
	}
	goNames := make([]string, 0, len(goSnapshot))
	for name := range goSnapshot {
		goNames = append(goNames, name)
	}
	slices.Sort(goNames)
	if !slices.Equal(goNames, schemaNames) {
		return fmt.Errorf("Go PolicySnapshot fields %v do not match schema properties %v", goNames, schemaNames)
	}
	if err := checkPolicySnapshotGoProto(); err != nil {
		return err
	}

	defaults := make(map[string]any)
	defaultJSON, err := json.Marshal(policy.DefaultProfile())
	if err != nil {
		return fmt.Errorf("marshal policy defaults: %w", err)
	}
	if err := json.Unmarshal(defaultJSON, &defaults); err != nil {
		return fmt.Errorf("decode policy defaults: %w", err)
	}
	for name, rawProperty := range propertyMap {
		property, ok := rawProperty.(map[string]any)
		if !ok {
			continue
		}
		defaultValue, hasDefault := property["default"]
		if !hasDefault {
			if ref, ok := property["$ref"].(string); ok {
				defaultValue, hasDefault = policyRefDefault(ref, schemas)
			}
		}
		if !hasDefault {
			continue
		}
		goValue, ok := defaults[name]
		if !ok {
			return fmt.Errorf("PolicySnapshot.%s has a schema default but no Go default", name)
		}
		if !policyValuesEqual(defaultValue, goValue) {
			return fmt.Errorf("PolicySnapshot.%s schema default %v does not match Go default %v", name, defaultValue, goValue)
		}
	}
	return nil
}

func checkRecallPolicyParity(property map[string]any, schemas map[string]map[string]any) error {
	properties, ok := lookupValue(property, "properties")
	if !ok {
		return fmt.Errorf("PolicySnapshot.recall_policy properties are missing")
	}
	propertyMap, ok := properties.(map[string]any)
	if !ok {
		return fmt.Errorf("PolicySnapshot.recall_policy properties must be an object")
	}
	message := commonv1.File_qaq_common_v1_common_proto.Messages().ByName("RecallPolicy")
	if message == nil {
		return fmt.Errorf("compiled Protobuf RecallPolicy is missing")
	}
	protoNames := make([]string, 0, message.Fields().Len())
	for i := 0; i < message.Fields().Len(); i++ {
		field := message.Fields().Get(i)
		protoNames = append(protoNames, string(field.Name()))
		schemaProperty, ok := propertyMap[string(field.Name())].(map[string]any)
		if !ok {
			return fmt.Errorf("RecallPolicy schema property %s is missing", field.Name())
		}
		jsonType, err := policySchemaType(schemaProperty, schemas)
		if err != nil {
			return fmt.Errorf("RecallPolicy.%s: %w", field.Name(), err)
		}
		if jsonType != protoJSONType(field.Kind()) {
			return fmt.Errorf("RecallPolicy.%s proto type %s does not match schema type %s", field.Name(), field.Kind(), jsonType)
		}
	}
	schemaNames := make([]string, 0, len(propertyMap))
	for name := range propertyMap {
		schemaNames = append(schemaNames, name)
	}
	slices.Sort(protoNames)
	slices.Sort(schemaNames)
	if !slices.Equal(protoNames, schemaNames) {
		return fmt.Errorf("RecallPolicy proto fields %v do not match schema properties %v", protoNames, schemaNames)
	}
	required, ok := stringList(property["required"])
	if !ok {
		return fmt.Errorf("RecallPolicy required must be a string array")
	}
	slices.Sort(required)
	if !slices.Equal(required, protoNames) {
		return fmt.Errorf("RecallPolicy required %v do not match proto fields %v", required, protoNames)
	}

	defaults := make(map[string]any)
	encoded, err := json.Marshal(policy.DefaultProfile().Recall)
	if err != nil {
		return fmt.Errorf("marshal recall defaults: %w", err)
	}
	if err := json.Unmarshal(encoded, &defaults); err != nil {
		return fmt.Errorf("decode recall defaults: %w", err)
	}
	goNames := make([]string, 0, len(defaults))
	for name := range defaults {
		goNames = append(goNames, name)
	}
	slices.Sort(goNames)
	if !slices.Equal(goNames, schemaNames) {
		return fmt.Errorf("Go RecallPolicy fields %v do not match schema properties %v", goNames, schemaNames)
	}
	for name, rawProperty := range propertyMap {
		schemaProperty, ok := rawProperty.(map[string]any)
		if !ok {
			continue
		}
		defaultValue, hasDefault := schemaProperty["default"]
		if !hasDefault {
			continue
		}
		goValue, ok := defaults[name]
		if !ok {
			return fmt.Errorf("RecallPolicy.%s has a schema default but no Go default", name)
		}
		if !policyValuesEqual(defaultValue, goValue) {
			return fmt.Errorf("RecallPolicy.%s schema default %v does not match Go default %v", name, defaultValue, goValue)
		}
	}
	return nil
}

func policySchemaType(property map[string]any, schemas map[string]map[string]any) (string, error) {
	if value, ok := property["type"].(string); ok {
		return value, nil
	}
	ref, ok := property["$ref"].(string)
	if !ok {
		return "", fmt.Errorf("schema property has neither type nor $ref")
	}
	parts := strings.SplitN(ref, "#/$defs/", 2)
	if len(parts) != 2 {
		return "", fmt.Errorf("unsupported schema ref %q", ref)
	}
	definition, ok := lookupValue(schemas[parts[0]], "$defs", parts[1])
	if !ok {
		return "", fmt.Errorf("schema ref %q cannot be resolved", ref)
	}
	definitionObject, ok := definition.(map[string]any)
	if !ok {
		return "", fmt.Errorf("schema ref %q is not an object", ref)
	}
	value, ok := definitionObject["type"].(string)
	if !ok {
		return "", fmt.Errorf("schema ref %q has no type", ref)
	}
	return value, nil
}

func policyRefDefault(ref string, schemas map[string]map[string]any) (any, bool) {
	parts := strings.SplitN(ref, "#/$defs/", 2)
	if len(parts) != 2 {
		return nil, false
	}
	definition, ok := lookupValue(schemas[parts[0]], "$defs", parts[1])
	if !ok {
		return nil, false
	}
	definitionObject, ok := definition.(map[string]any)
	if !ok {
		return nil, false
	}
	value, found := definitionObject["default"]
	return value, found
}

func protoJSONType(kind protoreflect.Kind) string {
	switch kind {
	case protoreflect.BoolKind:
		return "boolean"
	case protoreflect.StringKind:
		return "string"
	case protoreflect.Int32Kind, protoreflect.Int64Kind, protoreflect.Sint32Kind, protoreflect.Sint64Kind, protoreflect.Sfixed32Kind, protoreflect.Sfixed64Kind, protoreflect.Uint32Kind, protoreflect.Uint64Kind, protoreflect.Fixed32Kind, protoreflect.Fixed64Kind:
		return "integer"
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return "number"
	case protoreflect.MessageKind:
		return "object"
	default:
		return kind.String()
	}
}

func checkPolicySnapshotGoProto() error {
	snapshot := policy.Snapshot{
		Profile: policy.Profile{
			SchemaVersion:             "1",
			PolicyID:                  "policy-x",
			SearchInlineTextMaxChars:  11,
			FetchEvidenceTextMaxChars: 12,
			FetchDocumentTextMaxChars: 13,
			FetchDocumentPageSize:     14,
			UploadMaxBytes:            15,
			UploadMaxTotalBytes:       16,
			UploadChunkSizeBytes:      17,
			FeedbackEnabled:           true,
			FeedbackShadowEnabled:     true,
			FeedbackMaxTargetRefs:     18,
			Recall: policy.RecallPolicy{
				Dense: true, BM25: true, Entity: true, Title: true, Time: true,
				PerChannelK: 19, BM25K: 20, RRFK: 21, PoolCap: 22,
				BM25Theta: 0.25, BM25QualifiedRank: 23,
			},
			TopK:          24,
			ContextBudget: 25,
			MinSim:        0.75,
		},
		TenantID:      "tenant-x",
		ProjectID:     "project-x",
		PolicyVersion: "version-x",
		ConfigHash:    strings.Repeat("b", 64),
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("marshal Go PolicySnapshot for proto projection: %w", err)
	}
	var goObject map[string]any
	if err := json.Unmarshal(encoded, &goObject); err != nil {
		return fmt.Errorf("decode Go PolicySnapshot for proto projection: %w", err)
	}
	return checkPolicyProtoObject("PolicySnapshot", snapshot.ToProto().ProtoReflect(), goObject)
}

func checkPolicyProtoObject(prefix string, message protoreflect.Message, goObject map[string]any) error {
	fields := message.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		name := string(field.Name())
		goValue, ok := goObject[name]
		if !ok {
			return fmt.Errorf("%s.%s is missing from Go JSON projection", prefix, name)
		}
		if field.Message() != nil {
			nestedGo, ok := goValue.(map[string]any)
			if !ok {
				return fmt.Errorf("%s.%s Go JSON value is not an object", prefix, name)
			}
			if err := checkPolicyProtoObject(prefix+"."+name, message.Get(field).Message(), nestedGo); err != nil {
				return err
			}
			continue
		}
		protoValue := policyProtoValue(message.Get(field))
		if !policyValuesEqual(protoValue, goValue) {
			return fmt.Errorf("%s.%s Go->Proto projection = %v, Go JSON = %v", prefix, name, protoValue, goValue)
		}
	}
	return nil
}

func policyProtoValue(value protoreflect.Value) any {
	return value.Interface()
}

func policyValuesEqual(a, b any) bool {
	if fmt.Sprint(a) == fmt.Sprint(b) {
		return true
	}
	aNumber, aOK := policyNumber(a)
	bNumber, bOK := policyNumber(b)
	return aOK && bOK && aNumber == bNumber
}

func policyNumber(value any) (float64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := number.Float64()
		return parsed, err == nil
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int32:
		return float64(number), true
	case int64:
		return float64(number), true
	default:
		return 0, false
	}
}
