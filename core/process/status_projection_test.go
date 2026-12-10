package process

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestStateStatusProjectionYAML(t *testing.T) {
	for _, value := range []string{"opaque_status", "''", "null", "[]", "true", "12"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			raw := "process: {name: opaque}\ninitial: route\nstates:\n - {name: route, status_projection: " + value + "}\n"
			def, err := ParseProcessYAML([]byte(raw))
			if value != "opaque_status" {
				if err == nil {
					t.Fatal("malformed projection accepted", value)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := yaml.Marshal(def.States["route"])
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(encoded), "status_projection: opaque_status") {
				t.Fatalf("opaque projection lost in schema: %s", encoded)
			}
		})
	}
}
