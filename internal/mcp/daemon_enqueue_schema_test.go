package mcp

import (
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

func TestEnqueueParameterDefaults(t *testing.T) {
	schema := gomcp.NewTool("fixture",
		gomcp.WithString("placement", gomcp.DefaultString("pool")),
		gomcp.WithBoolean("force", gomcp.DefaultBool(false)),
		gomcp.WithNumber("limit", gomcp.DefaultNumber(2.5)),
		gomcp.WithNumber("offset", gomcp.DefaultNumber(0)),
		gomcp.WithBoolean("preview"),
	).InputSchema
	for _, tc := range []struct{ name, kind, value string }{
		{"placement", "string", "pool"},
		{"force", "boolean", "false"},
		{"limit", "number", "2.5"},
		{"offset", "number", "0"},
		{"preview", "boolean", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := projectEnqueueParameter(tc.name, schema.Properties[tc.name].(map[string]any))
			if err != nil || got.Type != tc.kind || got.Default != tc.value {
				t.Fatalf("got %+v, %v, want type %q and default %q", got, err, tc.kind, tc.value)
			}
		})
	}
}
