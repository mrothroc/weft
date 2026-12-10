package weftlocal

import (
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/schemas"
)

// TestRequiredParameterContractDerivesFromSchema is the STRUCTURAL half of the
// required-parameter guard. The behavioural guard
// (TestSchemaRequiredFieldsAreValidated) proves the shipped contract is
// enforced; this proves the contract is DERIVED from the shipped schema rather
// than restated in Go.
//
// Without it, a change that hard-coded the required set in Go — or that read a
// stale copy — would keep the behavioural guard green while the schema was no
// longer the source of truth. The test feeds the loader a schema READER that
// serves a modified copy of the real schema, drops a required entry from it, and
// shows the SAME handler then accepts the request it refused. The only variable
// is the schema text.
//
// The seam is requiredSchemaSources (the reader the loader calls) plus the
// resettable requiredContractsFor cache; production never touches either.
func TestRequiredParameterContractDerivesFromSchema(t *testing.T) {
	const (
		tool   = "tasks"
		action = "list_deps"
		field  = "task_id"
	)
	original, err := schemas.Read(tool)
	if err != nil {
		t.Fatalf("read %s schema: %v", tool, err)
	}

	// Control: the real schema requires task_id, so omitting it is refused.
	setRequiredSchemaSource(t, tool, original)
	p := testPlugin(t)
	_, err = p.HandleRequest(t.Context(), tool, mustMarshal(t, map[string]any{"action": action}))
	if !isMissingFieldRefusal(err, field) {
		t.Fatalf("control: expected refusal naming %q for %s.%s, got %v", field, tool, action, err)
	}

	// Mutate: drop task_id from the action's "required" list in the schema the
	// loader reads. Nothing else changes.
	mutated, dropped := guardDropRequiredField(t, original, action, field)
	if !dropped {
		t.Fatalf("could not find %s.%s required entry %q to drop; the schema shape changed and this test must be updated", tool, action, field)
	}
	setRequiredSchemaSource(t, tool, mutated)
	p2 := testPlugin(t)
	_, err = p2.HandleRequest(t.Context(), tool, mustMarshal(t, map[string]any{"action": action}))
	if err != nil {
		t.Fatalf("with %q dropped from the schema, the same request should no longer be refused for it, got %v", field, err)
	}

	// Restore so nothing later in this package observes the mutation.
	setRequiredSchemaSource(t, tool, original)
}

// setRequiredSchemaSource points the loader seam at a schema reader serving the
// given document for tool (and the real documents for every other tool), then
// invalidates the memoized contract so the next load reads it.
func setRequiredSchemaSource(t *testing.T, tool string, doc []byte) {
	t.Helper()
	requiredSchemaSources = struct {
		names func() ([]string, error)
		read  func(name string) ([]byte, error)
	}{
		names: schemas.Names,
		read: func(name string) ([]byte, error) {
			if name == tool {
				return doc, nil
			}
			return schemas.Read(name)
		},
	}
	requiredContractsFor.invalidate()
	t.Cleanup(func() {
		requiredSchemaSources = struct {
			names func() ([]string, error)
			read  func(name string) ([]byte, error)
		}{names: schemas.Names, read: schemas.Read}
		requiredContractsFor.invalidate()
	})
}

// guardDropRequiredField removes field from the "required" list of the oneOf
// branch whose action const/enum equals action, and reports whether it found and
// removed one.
func guardDropRequiredField(t *testing.T, doc []byte, action, field string) ([]byte, bool) {
	t.Helper()
	var schema map[string]any
	if err := json.Unmarshal(doc, &schema); err != nil {
		t.Fatalf("parse schema: %v", err)
	}
	variants, ok := schema["oneOf"].([]any)
	if !ok {
		t.Fatalf("schema has no oneOf")
	}
	dropped := false
	for _, v := range variants {
		variant, ok := v.(map[string]any)
		if !ok {
			continue
		}
		props, _ := variant["properties"].(map[string]any)
		if variantAction(props) != action {
			continue
		}
		required, _ := variant["required"].([]any)
		kept := make([]any, 0, len(required))
		for _, r := range required {
			if s, ok := r.(string); ok && s == field {
				dropped = true
				continue
			}
			kept = append(kept, r)
		}
		variant["required"] = kept
	}
	if !dropped {
		return doc, false
	}
	out, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("marshal mutated schema: %v", err)
	}
	return out, true
}

// isMissingFieldRefusal reports whether err is the INVALID_PARAMS refusal naming
// field as a whole token.
func isMissingFieldRefusal(err error, field string) bool {
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		return false
	}
	return pe.Code == "INVALID_PARAMS" && guardNamesField(pe.Message, field)
}
