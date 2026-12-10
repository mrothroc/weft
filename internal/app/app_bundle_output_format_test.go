package app

import (
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

func TestPluginToolAdmissionReservesOutputFormat(t *testing.T) {
	for _, tc := range []struct {
		property string
		schema   string
	}{
		{"output_format", `{"type":"object","properties":{"%s":{"type":"string"}}}`},
		{"output-format", `{"type":"object","properties":{"action":{"enum":["list"]}},
			"oneOf":[{"properties":{"action":{"const":"list"},"%s":{"type":"string"}}}]}`},
		{"outputFormat", `{"type":"object","properties":{"action":{"enum":["inspect"]}},
			"oneOf":[{"properties":{"action":{"const":"inspect"}},
			"allOf":[{"properties":{"%s":{"type":"object"}}}]}]}`},
	} {
		t.Run(tc.property, func(t *testing.T) {
			bundle := &plugin.Bundle{Tools: []plugin.BundleTool{
				{Name: "reserved", SchemaPath: "schemas/reserved.json"},
				{Name: "legacy", Schema: map[string]any{"properties": map[string]any{"output": map[string]any{"type": "string"}}}},
			}}
			read := func(string) ([]byte, error) {
				return []byte(fmt.Sprintf(tc.schema, tc.property)), nil
			}
			selected, rejected := selectBundleToolsWithRejections(bundle, "fixture", "/fixture", 4, read, stubTransport{})
			if len(selected) != 1 || selected[0].Name != "legacy" || len(rejected) != 1 || rejected[0].Name != "reserved" {
				t.Fatalf("expected admission of legacy tool only, got selected=%v rejected=%v", toolNamesFromActive(selected), rejected)
			}
			reason := rejected[0].Reason
			if !strings.Contains(reason, tc.property) || !strings.Contains(reason, "--output-format") || !strings.Contains(reason, "host-reserved") {
				t.Fatalf("unexpected rejection reason %q", reason)
			}
		})
	}
}
