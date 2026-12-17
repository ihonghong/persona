package codexstart

// Field is one top-level thread/start wire parameter. Fields are constructed
// by the planner and read back by the node adapter, which owns the wire map and
// the node-only TOML config replay.
type Field struct {
	key   string
	value any
}

// NewField builds a wire parameter.
func NewField(key string, value any) Field { return Field{key: key, value: value} }

// Key is the JSON-RPC parameter name.
func (f Field) Key() string { return f.key }

// Value is the parameter value.
func (f Field) Value() any { return f.value }

// WireFields returns the top-level thread/start parameters the plan can emit
// directly. The node caller appends the config object (raw -c overrides
// replayed through its TOML reader and the reasoning effort) itself.
func (p Plan) WireFields() []Field {
	fields := []Field{NewField("cwd", p.cwd)}
	if p.modelSet {
		fields = append(fields, NewField("model", p.model))
	}
	if p.sandboxSet {
		fields = append(fields, NewField("sandbox", p.sandbox))
	}
	if p.approvalPolicySet {
		fields = append(fields, NewField("approvalPolicy", p.approvalPolicy))
	}
	if p.developerInstructionsSet {
		fields = append(fields, NewField("developerInstructions", p.developerInstructions))
	}
	if p.serviceTier != "" {
		fields = append(fields, NewField("serviceTier", p.serviceTier))
	}
	if len(p.workspaceRoots) != 0 {
		fields = append(fields, NewField("runtimeWorkspaceRoots", p.workspaceRoots))
	}
	return fields
}
