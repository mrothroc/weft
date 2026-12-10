package plugin

import (
	"encoding/json"
	"fmt"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDelegatedGateMethodsRejectsCaseFoldedYAMLKeys(t *testing.T) {
	for _, key := range []string{"Delegated_Gate_Methods", "DELEGATED_GATE_METHODS"} {
		t.Run(key, func(t *testing.T) {
			var component Component
			jsonInput := fmt.Sprintf(`{"enabled":true,%q:[{"method":"evaluate","gates":["fixture"]}]}`, key)
			jsonErr := json.Unmarshal([]byte(jsonInput), &component)
			if jsonErr == nil {
				t.Fatal("JSON accepted a case-folded declaration key")
			}

			yamlInput := fmt.Sprintf("enabled: true\n%s:\n  - method: evaluate\n    gates: [fixture]\n", key)
			yamlErr := yaml.Unmarshal([]byte(yamlInput), &component)
			if yamlErr == nil || yamlErr.Error() != jsonErr.Error() {
				t.Fatalf("YAML declaration error = %v, want %q", yamlErr, jsonErr.Error())
			}
		})
	}
}
