package plugin

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestCapabilityDeclComposableWire(t *testing.T) {
	for _, tt := range []struct {
		name, fields  string
		want, invalid bool
	}{
		{"omitted", "", false, false},
		{"false", `, "composable": false`, false, false},
		{"null", `, "composable": null`, false, false},
		{"true", `, "composable": true`, true, false},
		{"quoted", `, "composable": "true"`, false, true},
		{"numeric", `, "composable": 1`, false, true},
		{"folded", `, "Composable": true`, false, true},
		{"duplicate", `, "composable": true, "composable": false`, false, true},
		{"collision", `, "composable": true, "COMPOSABLE": false`, false, true},
	} {
		for _, format := range []string{"yaml", "json"} {
			t.Run(format+"/"+tt.name, func(t *testing.T) {
				decl := `{"name": "x", "trust": "local"` + tt.fields + "}"
				var cm ComponentMap
				var err error
				if format == "yaml" {
					m, e := ParseManifest([]byte("name: p\nversion: v1\ntransport: stdio\nbinary: bin/p\ncomponents:\n  alpha:\n    enabled: true\n    capabilities:\n      - " + decl))
					err = e
					if e == nil {
						cm = m.Components
					}
				} else {
					m, e := ParsePackageManifest([]byte(fmt.Sprintf(`{"name":"p","version":"v1","entry_point":"bin/p","components":{"alpha":{"enabled":true,"capabilities":[%s]}}}`, decl)))
					err = e
					if e == nil {
						cm = m.Components
					}
				}
				if (err != nil) != tt.invalid {
					t.Fatalf("invalid=%v, got %v", tt.invalid, err)
				}
				if err != nil {
					return
				}
				raw, err := json.Marshal(cm.Get("alpha").Capabilities[0])
				if err != nil || strings.Contains(string(raw), `"composable":true`) != tt.want || (!tt.want && strings.Contains(string(raw), "composable")) {
					t.Fatalf("composable=%t, round trip %s (%v)", tt.want, raw, err)
				}
			})
		}
	}
}
