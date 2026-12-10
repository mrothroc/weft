package routing

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestRegisterDeepUserSchema(t *testing.T) {
	schema := `{"type":"string"}`
	for i := 0; i < 130; i++ {
		schema = `{"type":"object","properties":{"child":` + schema + `}}`
	}
	raw := []byte(schema)
	if !json.Valid(raw) {
		t.Fatal("fixture must be accepted by encoding/json")
	}
	registry := NewRouteRegistry()
	if err := registry.Register(Route{Name: "deep-schema", Schema: SchemaSource(raw), Dispatcher: nopDispatcher}); err != nil {
		t.Fatalf("legitimate schema (%d bytes): %v", len(raw), err)
	}
	registered, ok := registry.Lookup("deep-schema")
	if !ok || registered.Flattened == nil {
		t.Fatal("schema was not registered")
	}
	var source, published struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &source); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(registered.Flattened.Published, &published); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(source.Properties["child"], published.Properties["child"]) {
		t.Fatal("nested property schema was changed or lost")
	}
}

func TestRegisterLargeUserSchema(t *testing.T) {
	description := strings.Repeat("x", 5<<20)
	raw, err := json.Marshal(map[string]any{"type": "object", "description": description, "properties": map[string]any{"value": map[string]any{"type": "string"}}})
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRouteRegistry()
	if err := registry.Register(Route{Name: "large-schema", Schema: SchemaSource(raw), Dispatcher: nopDispatcher}); err != nil {
		t.Fatalf("legitimate large schema (%d bytes): %v", len(raw), err)
	}
	registered, ok := registry.Lookup("large-schema")
	if !ok || registered.Flattened == nil || !bytes.Contains(registered.Flattened.Published, []byte(description)) {
		t.Fatal("description was not preserved")
	}
}
