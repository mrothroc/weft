// Command gen-task-schema refreshes derived fields in the full task and
// release schemas. It patches an order-preserving JSON tree and re-emits the
// document deterministically. Task update fields come from taskschema and each
// lifecycle enum comes from the corresponding generated model.
//
// Only those derived nodes are replaced. Every other node passes through
// byte-faithfully, so the unrelated actions are never hand-transcribed and the
// generator cannot itself introduce drift.
//
// Determinism guarantees (relied on by the verify-generated CI guard and
// the idempotency test):
//   - object key order is preserved (json.Decoder token stream + ordered
//     members, never Go maps);
//   - numbers round-trip exactly (json.Decoder.UseNumber, so minimum:0
//     stays 0 not 0.0);
//   - UTF-8 text (em-dashes) and &/<>/  are emitted unescaped
//     (json.Encoder.SetEscapeHTML(false));
//   - 2-space indentation, trailing newline.
//
// Invoked via `go generate` from plugins/weft-local/schemas and wired
// into `make generate`. See plugins/weft-local/internal/taskschema/taskupdatefields.go.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskschema"
)

func main() {
	if err := Run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// Run parses flags, regenerates the schema, and writes it to -out. It is
// exported for unit testing.
func Run(args []string) error {
	fs := flag.NewFlagSet("gen-task-schema", flag.ContinueOnError)
	out := fs.String("out", "tasks.json", "path to the full schema to regenerate in place")
	release := fs.Bool("release", false, "refresh release status enums")
	if err := fs.Parse(args); err != nil {
		return err
	}

	data, err := os.ReadFile(*out)
	if err != nil {
		return fmt.Errorf("read %s: %w", *out, err)
	}

	patch := patchTaskSchema
	if *release {
		patch = patchReleaseSchema
	}
	rendered, err := render(data, patch)
	if err != nil {
		return fmt.Errorf("render %s: %w", *out, err)
	}

	if err := writeSchemaOutput(*out, rendered, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", *out, err)
	}
	return nil
}

// Render refreshes the derived fields in tasks.json.
func Render(current []byte) ([]byte, error) {
	return render(current, patchTaskSchema)
}

func render(current []byte, patch func(*orderedObject) error) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(current))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("read first token: %w", err)
	}
	root, err := decodeValue(dec, tok)
	if err != nil {
		return nil, err
	}

	rootObj, ok := root.(*orderedObject)
	if !ok {
		return nil, fmt.Errorf("schema root is not a JSON object")
	}
	if err := patch(rootObj); err != nil {
		return nil, err
	}

	var b strings.Builder
	if err := emit(root, 0, &b); err != nil {
		return nil, err
	}
	b.WriteString("\n")
	return []byte(b.String()), nil
}

func patchTaskSchema(root *orderedObject) error {
	if err := patchUpdateFields(root); err != nil {
		return err
	}
	if err := patchStatusEnums(root, "tasks", model.TaskStatuses(), "list", "update"); err != nil {
		return err
	}
	if err := patchCLIAliases(root); err != nil {
		return err
	}
	props, err := propertiesForAction(root, "list_work_logs")
	if err != nil {
		return err
	}
	// genlistlimits fills these from the shared count limits.
	for _, name := range []string{"limit", "offset"} {
		if props.get(name) == nil {
			props.set(name, &orderedObject{})
		}
	}
	return nil
}

func patchReleaseSchema(root *orderedObject) error {
	return patchStatusEnums(root, "releases", model.ReleaseStatuses(), "list", "create", "update", "review_train")
}

// patchUpdateFields walks oneOf and replaces the update_fields object for
// the update and batch actions with the source-derived fragments.
func patchUpdateFields(root *orderedObject) error {
	oneOf, ok := root.get("oneOf").([]any)
	if !ok {
		return fmt.Errorf("tasks.json has no oneOf array")
	}
	patched := map[string]bool{}
	for _, raw := range oneOf {
		entry, ok := raw.(*orderedObject)
		if !ok {
			continue
		}
		props, ok := entry.get("properties").(*orderedObject)
		if !ok {
			continue
		}
		actionNode, ok := props.get("action").(*orderedObject)
		if !ok {
			continue
		}
		constVal, _ := actionNode.get("const").(string)
		switch constVal {
		case "update":
			props.set("update_fields", schemaNodeToOrdered(taskschema.SingleTaskUpdateFieldsSchema()))
			patched["update"] = true
		case "batch":
			props.set("update_fields", schemaNodeToOrdered(taskschema.BatchUpdateFieldsSchema()))
			patched["batch"] = true
		}
	}
	if !patched["update"] {
		return fmt.Errorf("no oneOf entry with action const %q found", "update")
	}
	if !patched["batch"] {
		return fmt.Errorf("no oneOf entry with action const %q found", "batch")
	}
	return nil
}

// patchStatusEnums refreshes only the named branches' top-level status enums
// from the generated lifecycle set, so MCP discovery cannot drift from the
// persisted statuses by hand. The bare `status` nodes inside update_fields and
// the batch filter carry no enum and are intentionally left untouched. An empty
// set is refused rather than emitted as an empty enum.
func patchStatusEnums(root *orderedObject, tool string, statuses []string, actions ...string) error {
	if len(statuses) == 0 {
		return fmt.Errorf("%s: generated lifecycle status set is empty", tool)
	}
	statusEnum := make([]any, len(statuses))
	for i, status := range statuses {
		statusEnum[i] = status
	}
	for _, action := range actions {
		prop, err := propertyForAction(root, action, "status")
		if err != nil {
			return err
		}
		if prop.get("enum") == nil {
			return fmt.Errorf("oneOf action %q status property has no enum to replace", action)
		}
		prop.set("enum", statusEnum)
	}
	return nil
}

func patchCLIAliases(root *orderedObject) error {
	for _, alias := range []struct {
		action   string
		property string
		alias    string
	}{
		{action: "add_dep", property: "task_id", alias: "id"},
		{action: "remove_dep", property: "dependency_id", alias: "id"},
		{action: "resolve_escalation", property: "escalation_id", alias: "id"},
	} {
		prop, err := propertyForAction(root, alias.action, alias.property)
		if err != nil {
			return err
		}
		prop.set("x-weft-cli-aliases", []any{alias.alias})
	}
	return nil
}

func propertyForAction(root *orderedObject, action, property string) (*orderedObject, error) {
	props, err := propertiesForAction(root, action)
	if err != nil {
		return nil, err
	}
	prop, ok := props.get(property).(*orderedObject)
	if !ok {
		return nil, fmt.Errorf("oneOf action %q has no object property %q", action, property)
	}
	return prop, nil
}

func propertiesForAction(root *orderedObject, action string) (*orderedObject, error) {
	oneOf, ok := root.get("oneOf").([]any)
	if !ok {
		return nil, fmt.Errorf("tasks.json has no oneOf array")
	}
	for _, raw := range oneOf {
		entry, ok := raw.(*orderedObject)
		if !ok {
			continue
		}
		props, ok := entry.get("properties").(*orderedObject)
		if !ok {
			continue
		}
		actionNode, ok := props.get("action").(*orderedObject)
		if !ok {
			continue
		}
		constVal, _ := actionNode.get("const").(string)
		if constVal != action {
			continue
		}
		return props, nil
	}
	return nil, fmt.Errorf("no oneOf entry with action const %q found", action)
}

// schemaNodeToOrdered converts a taskschema.SchemaNode (the ordered schema
// fragment from the single source) into the generator's orderedObject so
// it emits with the same deterministic encoder as the rest of the tree.
func schemaNodeToOrdered(n *taskschema.SchemaNode) *orderedObject {
	obj := &orderedObject{}
	for _, m := range n.Members {
		obj.members = append(obj.members, orderedMember{key: m.Key, val: convertSchemaValue(m.Value)})
	}
	return obj
}

func convertSchemaValue(v any) any {
	switch t := v.(type) {
	case *taskschema.SchemaNode:
		return schemaNodeToOrdered(t)
	case int:
		// Emit integers as json.Number so they match the UseNumber()
		// round-trip of the rest of the file (minimum:0, not 0.0).
		return json.Number(fmt.Sprintf("%d", t))
	default:
		return v
	}
}

// --- ordered JSON tree ---

type orderedMember struct {
	key string
	val any
}

type orderedObject struct {
	members []orderedMember
}

func (o *orderedObject) get(key string) any {
	for _, m := range o.members {
		if m.key == key {
			return m.val
		}
	}
	return nil
}

// set replaces the value of an existing key in place (preserving its
// position) or appends it if absent.
func (o *orderedObject) set(key string, val any) {
	for i := range o.members {
		if o.members[i].key == key {
			o.members[i].val = val
			return
		}
	}
	o.members = append(o.members, orderedMember{key: key, val: val})
}

func decodeValue(dec *json.Decoder, tok json.Token) (any, error) {
	if delim, ok := tok.(json.Delim); ok {
		switch delim {
		case '{':
			obj := &orderedObject{}
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, fmt.Errorf("expected object key, got %T", keyTok)
				}
				valTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				val, err := decodeValue(dec, valTok)
				if err != nil {
					return nil, err
				}
				obj.members = append(obj.members, orderedMember{key: key, val: val})
			}
			if _, err := dec.Token(); err != nil { // consume '}'
				return nil, err
			}
			return obj, nil
		case '[':
			arr := []any{}
			for dec.More() {
				valTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				val, err := decodeValue(dec, valTok)
				if err != nil {
					return nil, err
				}
				arr = append(arr, val)
			}
			if _, err := dec.Token(); err != nil { // consume ']'
				return nil, err
			}
			return arr, nil
		}
	}
	return tok, nil
}

func emit(v any, indent int, b *strings.Builder) error {
	switch t := v.(type) {
	case *orderedObject:
		if len(t.members) == 0 {
			b.WriteString("{}")
			return nil
		}
		b.WriteString("{")
		for i, m := range t.members {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString("\n")
			b.WriteString(indentStr(indent + 1))
			if err := writeScalar(m.key, b); err != nil {
				return err
			}
			b.WriteString(": ")
			if err := emit(m.val, indent+1, b); err != nil {
				return err
			}
		}
		b.WriteString("\n")
		b.WriteString(indentStr(indent))
		b.WriteString("}")
		return nil
	case []any:
		if len(t) == 0 {
			b.WriteString("[]")
			return nil
		}
		b.WriteString("[")
		for i, e := range t {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString("\n")
			b.WriteString(indentStr(indent + 1))
			if err := emit(e, indent+1, b); err != nil {
				return err
			}
		}
		b.WriteString("\n")
		b.WriteString(indentStr(indent))
		b.WriteString("]")
		return nil
	default:
		return writeScalar(v, b)
	}
}

// writeScalar marshals a scalar (string, bool, json.Number, nil) with
// HTML escaping disabled so em-dashes and &/<>/ survive.
func writeScalar(v any, b *strings.Builder) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	b.Write(bytes.TrimRight(buf.Bytes(), "\n"))
	return nil
}

func indentStr(n int) string {
	return strings.Repeat("  ", n)
}

func writeSchemaOutput(path string, data []byte, mode os.FileMode) (result error) {
	checked, err := storepaths.RefuseProtectedDestination(path, nil, nil)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, checked.Close()) }()

	flags := os.O_RDWR
	if checked.Fresh() {
		flags |= os.O_CREATE | os.O_EXCL
	}
	file, err := checked.Root.OpenFile(checked.Name, flags, mode)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, file.Close()) }()
	if err = checked.VerifyFile(file); err != nil {
		return err
	}
	if err = file.Truncate(0); err != nil {
		return err
	}
	_, err = file.Write(data)
	return err
}
