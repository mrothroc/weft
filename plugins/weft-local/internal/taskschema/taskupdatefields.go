package taskschema

import (
	"strings"
)

// UpdateFieldSpec declares one key accepted inside the `update_fields`
// object of the tasks tool. It is the SINGLE source of truth for the
// set of update fields the tasks tool advertises and accepts.
//
// The local schema generator uses these fields for discovery. A shared
// contract check compares provider-derived field sets and records intentional
// differences. Handler and readback tests cover the runtime path.
type UpdateFieldSpec struct {
	// Name is the JSON property key.
	Name string
	// JSONType is the draft-07 property type.
	JSONType string
	// SingleTask is true when the field is accepted on the single-task
	// `update` action's update_fields object.
	SingleTask bool
	// Batch reports support through the audited batch lifecycle service.
	Batch bool
	// HasMin is true when the field declares a JSON-schema "minimum".
	HasMin bool
	// Min is the minimum value emitted when HasMin is true.
	Min int
	// ExactInteger preserves the JSON number and declares both bounds.
	ExactInteger bool
	Max          int
}

// SupportedUpdateFields is the authoritative, ordered set of update
// fields. Order is significant: it is the property order emitted into
// the generated JSON schema and the order keys are listed in the DSL
// description, so changing it produces a deterministic regeneration
// diff.
//
// Batch status changes use the lifecycle service, including transition
// admission and status-log auditing.
var SupportedUpdateFields = []UpdateFieldSpec{
	{Name: "name", JSONType: "string", SingleTask: true},
	{Name: "description", JSONType: "string", SingleTask: true},
	{Name: "acceptance_criteria", JSONType: "string", SingleTask: true},
	{Name: "status", JSONType: "string", SingleTask: true, Batch: true},
	{Name: "priority", JSONType: "string", SingleTask: true, Batch: true},
	{Name: "assigned_agent", JSONType: "string", SingleTask: true, Batch: true},
	{Name: "release_id", JSONType: "string", SingleTask: true, Batch: true},
	{Name: "needs_design", JSONType: "boolean", SingleTask: true, Batch: true},
	{Name: "estimated_hours", JSONType: "number", SingleTask: true, Batch: true, HasMin: true, Min: 0},
	{Name: "wsjf_user_value", JSONType: "integer", SingleTask: true, HasMin: true, Min: 1, Max: 10, ExactInteger: true},
	{Name: "wsjf_time_criticality", JSONType: "integer", SingleTask: true, HasMin: true, Min: 1, Max: 10, ExactInteger: true},
	{Name: "wsjf_risk_reduction", JSONType: "integer", SingleTask: true, HasMin: true, Min: 1, Max: 10, ExactInteger: true},
	{Name: "wsjf_job_size", JSONType: "integer", SingleTask: true, HasMin: true, Min: 1, Max: 10, ExactInteger: true},
}

// SingleTaskUpdateFieldNames returns the keys accepted on the single-task
// `update` action, in declaration order.
func SingleTaskUpdateFieldNames() []string {
	names := make([]string, 0, len(SupportedUpdateFields))
	for _, f := range SupportedUpdateFields {
		if f.SingleTask {
			names = append(names, f.Name)
		}
	}
	return names
}

// SingleTaskUpdateFieldsMCPProperties returns the gomcp property map for the
// single-task update_fields object. It is derived from SupportedUpdateFields
// so the runtime DSL and generated static schema advertise the same nested
// keys.
func SingleTaskUpdateFieldsMCPProperties() map[string]any {
	props := make(map[string]any, len(SupportedUpdateFields))
	for _, f := range SupportedUpdateFields {
		if !f.SingleTask {
			continue
		}
		prop := map[string]any{"type": f.JSONType}
		if f.HasMin {
			prop["minimum"] = f.Min
		}
		if f.ExactInteger {
			prop["description"] = wsjfFactorDescription
			prop["maximum"] = f.Max
			prop["x-weft-exact-integer"] = true
		}
		props[f.Name] = prop
	}
	return props
}

// BatchUpdateFieldNames returns the keys accepted on the `batch` action,
// in declaration order.
func BatchUpdateFieldNames() []string {
	names := make([]string, 0, len(SupportedUpdateFields))
	for _, f := range SupportedUpdateFields {
		if f.Batch {
			names = append(names, f.Name)
		}
	}
	return names
}

// singleTaskUpdateDescription and batchUpdateDescription are the schema
// `description` strings for the two generated update_fields objects.
// They are also the prose tail of the DSL description. Kept as package
// constants (rather than per-field) because the semantic conventions
// they document (clear-semantics, batch status-rejection rationale) are
// about the object as a whole, not any single field.
const wsjfFactorDescription = "The first WSJF score on create or update needs all four factors plus agent_id. Later updates may change individual factors."

const singleTaskUpdateDescription = "Fields to set on a single-task update. The first WSJF score on create or update needs all four factors plus agent_id. Later updates may change individual factors. " +
	"needs_design=true maps to status=needs_design; false maps to status=todo. " +
	"Omit a field to leave it unchanged. Empty strings clear release_id and assigned_agent. " +
	"Name, description, and acceptance_criteria must be non-blank when supplied. Use the top-level clear_fields array to clear description or acceptance_criteria. " +
	"priority is a CHECK-constrained enum (critical/high/medium/low) and empty is rejected — " +
	"to change priority send one of the four values."

const batchUpdateDescription = "Fields to set on every matched task (batch update). " +
	"Status changes follow the audited lifecycle path. An explicit status must agree with needs_design when both are supplied. " +
	"Description, acceptance_criteria, and name are single-task fields. At least one field is required."

// UpdateFieldsDSLDescription renders the gomcp DSL Description string for
// the tasks tool's `update_fields` parameter from SupportedUpdateFields.
// Wiring TasksTool.Definition() to this function binds the advertised
// DSL prose to the single source: add or remove a field in
// SupportedUpdateFields and the DSL key lists update automatically.
func UpdateFieldsDSLDescription() string {
	var b strings.Builder
	b.WriteString("Fields to set. Single-task update accepts: {")
	b.WriteString(strings.Join(SingleTaskUpdateFieldNames(), ", "))
	b.WriteString("}. ")
	b.WriteString(singleTaskUpdateDescription)
	b.WriteString(" Batch update accepts a narrower subset: {")
	b.WriteString(strings.Join(BatchUpdateFieldNames(), ", "))
	b.WriteString("}. ")
	b.WriteString(batchUpdateDescription)
	return b.String()
}

// SchemaNode is an ordered JSON object node used to emit deterministic,
// key-ordered draft-07 schema fragments. The generator
// (plugins/weft-local/internal/tools/gentaskschema)
// reuses these nodes; ordering is preserved on emission so the generated
// tasks.json is byte-stable.
type SchemaNode struct {
	Members []SchemaMember
}

// SchemaMember is one ordered key/value pair of a SchemaNode. Value may
// be a string, bool, int, []string, or a nested *SchemaNode.
type SchemaMember struct {
	Key   string
	Value any
}

func (n *SchemaNode) put(key string, value any) {
	n.Members = append(n.Members, SchemaMember{Key: key, Value: value})
}

// fieldPropertyNode builds the per-field property schema, e.g.
// {"type":"number","minimum":0}.
func fieldPropertyNode(f UpdateFieldSpec) *SchemaNode {
	node := &SchemaNode{}
	node.put("type", f.JSONType)
	if f.HasMin {
		node.put("minimum", f.Min)
	}
	if f.ExactInteger {
		node.put("description", wsjfFactorDescription)
		node.put("maximum", f.Max)
		node.put("x-weft-exact-integer", true)
	}
	return node
}

// updateFieldsSchema builds the ordered draft-07 object node for an
// update_fields surface, including only fields matching keep(spec).
func updateFieldsSchema(description string, keep func(UpdateFieldSpec) bool) *SchemaNode {
	props := &SchemaNode{}
	for _, f := range SupportedUpdateFields {
		if keep(f) {
			props.put(f.Name, fieldPropertyNode(f))
		}
	}
	node := &SchemaNode{}
	node.put("type", "object")
	node.put("description", description)
	node.put("properties", props)
	node.put("additionalProperties", false)
	return node
}

// SingleTaskUpdateFieldsSchema returns the ordered JSON schema node for
// the `update` action's update_fields object.
func SingleTaskUpdateFieldsSchema() *SchemaNode {
	return updateFieldsSchema(singleTaskUpdateDescription, func(f UpdateFieldSpec) bool { return f.SingleTask })
}

// BatchUpdateFieldsSchema returns the ordered JSON schema node for the
// `batch` action's update_fields object.
func BatchUpdateFieldsSchema() *SchemaNode {
	return updateFieldsSchema(batchUpdateDescription, func(f UpdateFieldSpec) bool { return f.Batch })
}
