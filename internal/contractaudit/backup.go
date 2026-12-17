package contractaudit

import (
	"fmt"
	"slices"
)

func checkBackupManifestContract(schemas map[string]map[string]any) error {
	schema, found := schemas["backup.schema.json"]
	if !found {
		return fmt.Errorf("backup.schema.json is missing")
	}
	required, ok := stringList(schema["required"])
	if !ok || !hasStrings(required, "schema_version", "created_at", "mode", "database", "files", "active_snapshots", "total_bytes") {
		return fmt.Errorf("backup.schema.json must require schema_version, created_at, mode, database, files, active_snapshots, and total_bytes")
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("backup.schema.json properties are missing")
	}
	for _, name := range []string{"schema_version", "created_at", "mode", "database", "files", "active_snapshots", "total_bytes"} {
		if _, ok := properties[name].(map[string]any); !ok {
			return fmt.Errorf("backup.schema.json property %s is missing", name)
		}
	}
	mode, ok := properties["mode"].(map[string]any)
	if !ok {
		return fmt.Errorf("backup.schema.json mode must be a schema")
	}
	modes, ok := stringList(mode["enum"])
	if !ok || !slices.Contains(modes, "online") || !slices.Contains(modes, "offline") {
		return fmt.Errorf("backup.schema.json mode enum must include online and offline")
	}
	files, ok := properties["files"].(map[string]any)
	if !ok || files["type"] != "array" {
		return fmt.Errorf("backup.schema.json files must be an array")
	}
	return nil
}
