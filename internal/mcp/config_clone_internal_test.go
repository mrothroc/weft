package mcp

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/internal/config"
)

// TestCloneResolvedConfig_DeepCopiesPluginValues proves cloneResolvedConfig
// deep-copies the PluginValues map AND each json.RawMessage value, so a mutation
// of the clone cannot race or corrupt the original across concurrent config tool
// operations. It FAILS pre-fix (the map was aliased by the shallow struct copy).
func TestCloneResolvedConfig_DeepCopiesPluginValues(t *testing.T) {
	original := &config.ResolvedConfig{
		Config: config.Default(),
		PluginValues: map[string]json.RawMessage{
			"acme.enabled": json.RawMessage(`false`),
		},
	}

	clone := cloneResolvedConfig(original)

	// Mutating the clone's map must not add a key to the original.
	clone.PluginValues["acme.mode"] = json.RawMessage(`"fast"`)
	if _, present := original.PluginValues["acme.mode"]; present {
		t.Fatal("mutating clone's PluginValues map added a key to the original (map aliased)")
	}

	// Mutating the bytes of the clone's RawMessage must not change the original's.
	clone.PluginValues["acme.enabled"][0] = 'X'
	if string(original.PluginValues["acme.enabled"]) != "false" {
		t.Fatalf("mutating clone's RawMessage changed the original to %q; the value slice was aliased",
			string(original.PluginValues["acme.enabled"]))
	}
}
