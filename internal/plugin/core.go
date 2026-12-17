package plugin

// Core is an immutable validated plugin session. It exposes only capabilities
// declared by the manifest and only ordinary business tools.
type Core struct {
	manifest Manifest
	tools    []ToolDefinition
}

// Handshake validates a plugin manifest and creates a capability-scoped core.
func Handshake(manifest Manifest) (*Core, error) {
	if err := ValidateManifest(manifest); err != nil {
		return nil, err
	}
	enabled := make(map[Capability]struct{}, len(manifest.Capabilities))
	for _, capability := range manifest.Capabilities {
		enabled[capability] = struct{}{}
	}
	tools := make([]ToolDefinition, 0, len(enabled))
	for _, capability := range businessToolOrder {
		if _, ok := enabled[capability]; !ok {
			continue
		}
		tools = append(tools, cloneToolDefinition(businessTools[capability]))
	}
	return &Core{manifest: cloneManifest(manifest), tools: tools}, nil
}

// NewCore is an alias for Handshake.
func NewCore(manifest Manifest) (*Core, error) { return Handshake(manifest) }

// Manifest returns a copy of the validated manifest.
func (core *Core) Manifest() Manifest {
	if core == nil {
		return Manifest{}
	}
	return cloneManifest(core.manifest)
}

// Tools returns a deep copy of the enabled ordinary-plugin tool definitions.
func (core *Core) Tools() []ToolDefinition {
	if core == nil {
		return nil
	}
	tools := make([]ToolDefinition, len(core.tools))
	for index, definition := range core.tools {
		tools[index] = cloneToolDefinition(definition)
	}
	return tools
}

// Tool looks up an enabled tool by name.
func (core *Core) Tool(name string) (ToolDefinition, bool) {
	if core == nil {
		return ToolDefinition{}, false
	}
	for _, definition := range core.tools {
		if definition.Name == name {
			return cloneToolDefinition(definition), true
		}
	}
	return ToolDefinition{}, false
}
