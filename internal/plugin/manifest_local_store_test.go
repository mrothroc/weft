package plugin

import (
	"encoding/json"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestManifestConsumesLocalStore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field string
		want  bool
	}{
		{name: "undeclared"},
		{name: "false", field: "false"},
		{name: "true", field: "true", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			yamlData := "transport: stdio\n"
			jsonData := `{"transport":"stdio"`
			if tc.field != "" {
				yamlData += "consumes_local_store: " + tc.field + "\n"
				jsonData += `,"consumes_local_store":` + tc.field
			}
			jsonData += "}"
			var m Manifest
			if err := yaml.Unmarshal([]byte(yamlData), &m); err != nil {
				t.Fatal(err)
			}
			var pm PackageManifest
			if err := json.Unmarshal([]byte(jsonData), &pm); err != nil {
				t.Fatal(err)
			}
			if m.ConsumesLocalStore != tc.want || pm.ToManifest().ConsumesLocalStore != tc.want {
				t.Fatalf("yaml=%t json-converted=%t; want %t", m.ConsumesLocalStore, pm.ToManifest().ConsumesLocalStore, tc.want)
			}
		})
	}
}
