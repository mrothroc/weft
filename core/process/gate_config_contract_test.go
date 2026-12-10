package process

import (
	"reflect"
	"strings"
	"testing"
)

func TestGateConfigRetiresUnusedScriptFields(t *testing.T) {
	typ := reflect.TypeOf(GateConfig{})
	for _, name := range []string{"Type", "Command", "Args", "Timeout"} {
		if _, ok := typ.FieldByName(name); ok {
			t.Errorf("unused script field %s still advertises configuration", name)
		}
	}
	// Unknown fields remain permissively ignored outside the tier-1 raw-body guard.
	data := strings.Replace(string(genericProviderWorkflow(t)), "gates: {}", "gates:\n  check:\n    type: script\n    command: false\n    args: [unused]\n    timeout: 60s", 1)
	if _, err := ParseAndValidate([]byte(data), "provider"); err != nil {
		t.Fatal(err)
	}
}
