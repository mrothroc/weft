package weftlocal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// TestShippedSchemaAdvertisesNoParameterTheHandlerCannotReceive closes the
// CLASS behind the design-sections defect rather than its instance.
//
// The instance was: plugins/weft-local/schemas/designs.json advertised six
// design section properties on create/store/update, designParams had fields for
// none of them, encoding/json dropped them silently, and the call then failed
// with "content is required". Nothing failed until a caller tried it — which is
// how it survived long enough to be found by hand.
//
// The guard compares the SHIPPED schema against the struct the handler actually
// decodes into, per tool+action. registerHandler is the only place that knows
// that type, so it records it (Plugin.recordDecodeParamType); this test reads
// the record. A property that no field can receive fails here at build time.
//
// COVERAGE, stated plainly as the acceptance criteria require:
//
//   - COVERED: every tool+action pair registered through the generic
//     registerHandler, which is every action whose params are struct-decoded.
//     The list is derived at runtime from the registration itself, NOT
//     hand-maintained, so a newly added tool is covered the day it is
//     registered and cannot be forgotten.
//   - NOT COVERED: actions registered through the raw Plugin.RegisterHandler
//     (json.RawMessage in, no struct), because there is no decode struct to
//     compare against — nothing is dropped silently there since the handler
//     parses the payload itself. Also not covered: whether a decoded field is
//     subsequently USED. This guard proves a parameter can be RECEIVED, which
//     is the silent-discard failure; it cannot prove the handler honours it.
//     TestDesignSectionsAreHonouredNotJustReceived covers that for designs.
//   - NOT COVERED: schema variants that declare no `action` const (they cannot
//     be attributed to one handler). None exist in designs.json today.
func TestShippedSchemaAdvertisesNoParameterTheHandlerCannotReceive(t *testing.T) {
	p := &Plugin{handlers: map[string]HandlerFunc{}}
	p.registerDesignHandlers()

	types := p.DecodeParamTypes()
	if len(types) == 0 {
		t.Fatal("no decode param types recorded; the guard would be vacuous")
	}

	schemaPath := filepath.Join("schemas", "designs.json")
	raw, err := os.ReadFile(schemaPath) // #nosec G304 -- fixed in-repo test fixture path
	if err != nil {
		t.Fatalf("read %s: %v", schemaPath, err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("parse %s: %v", schemaPath, err)
	}

	variants, ok := schema["oneOf"].([]any)
	if !ok || len(variants) == 0 {
		t.Fatalf("%s has no oneOf variants to check", schemaPath)
	}

	checked := 0
	for i, v := range variants {
		variant, ok := v.(map[string]any)
		if !ok {
			continue
		}
		props, ok := variant["properties"].(map[string]any)
		if !ok {
			continue
		}
		action := variantAction(props)
		if action == "" {
			continue // no action const: not attributable to a handler
		}
		declType, ok := types["designs."+action]
		if !ok {
			continue // action not registered through the typed path
		}
		receivable := jsonReceivableFields(declType)
		var missing []string
		for name := range props {
			if name == "action" {
				continue
			}
			if !receivable[name] {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			t.Errorf(
				"schemas/designs.json oneOf/%d (action=%q) advertises %d parameter(s) that %s cannot receive: %s\n"+
					"They would be discarded silently by encoding/json. Add fields with matching json tags, or remove them from the schema.",
				i, action, len(missing), declType, strings.Join(missing, ", "))
		}
		checked++
	}

	// Without this, deleting the section properties from the schema would make
	// the loop pass over nothing and report success.
	if checked < 3 {
		t.Fatalf("checked only %d designs variants with an action const, want >= 3 (create, store, update)", checked)
	}
}

// variantAction extracts the action const a schema variant pins itself to.
func variantAction(props map[string]any) string {
	actionProp, ok := props["action"].(map[string]any)
	if !ok {
		return ""
	}
	if c, ok := actionProp["const"].(string); ok {
		return c
	}
	// A single-valued enum is equivalent to a const for attribution purposes.
	if e, ok := actionProp["enum"].([]any); ok && len(e) == 1 {
		if s, ok := e[0].(string); ok {
			return s
		}
	}
	return ""
}

// jsonReceivableFields returns the set of JSON property names a struct can
// receive, following anonymous embedding the way encoding/json does — the six
// design sections arrive through an embedded designSectionParams, so a guard
// that ignored embedding would report a false failure.
func jsonReceivableFields(t reflect.Type) map[string]bool {
	out := map[string]bool{}
	collectJSONFields(t, out)
	return out
}

func collectJSONFields(t reflect.Type, out map[string]bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous {
			collectJSONFields(f.Type, out)
			continue
		}
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch name {
		case "-":
			continue
		case "":
			// encoding/json falls back to the field name, matched
			// case-insensitively; record both forms.
			out[f.Name] = true
			out[strings.ToLower(f.Name)] = true
		default:
			out[name] = true
		}
	}
}
