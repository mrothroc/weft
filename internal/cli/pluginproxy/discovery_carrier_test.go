package pluginproxy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
)

func TestDiscoveryCarrierDoesNotReachCLIHelpOrFlags(t *testing.T) {
	const key = "x-weft-internal-action-discovery"
	raw := loadPingSchema(t)
	flat := mcp.FlattenPluginSchema(raw)
	if _, exists := flat[key]; !exists {
		t.Fatal("fixture lacks discovery carrier")
	}
	clean := make(map[string]any, len(flat))
	for k, v := range flat {
		if k != key {
			clean[k] = v
		}
	}
	snapshot := func(schema map[string]any) string {
		root := &cobra.Command{Use: "weft"}
		bt := app.ActiveBundleTool{Name: "ping", Description: "Fixture guidance", Schema: schema, ActionSchemas: mcp.ActionSchemasByName(raw), OwnerPlugin: "fixture"}
		if err := newProxyRegistry().Register(root, []app.ActiveBundleTool{bt}); err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		var walk func(*cobra.Command)
		walk = func(cmd *cobra.Command) {
			cmd.SetOut(&output)
			cmd.SetErr(&output)
			if err := cmd.Help(); err != nil {
				t.Fatal(err)
			}
			cmd.Flags().VisitAll(func(flag *pflag.Flag) {
				data, err := json.Marshal(map[string]any{"name": flag.Name, "usage": flag.Usage, "default": flag.DefValue, "annotations": flag.Annotations})
				if err != nil {
					t.Fatal(err)
				}
				output.Write(data)
			})
			for _, child := range cmd.Commands() {
				walk(child)
			}
		}
		walk(root)
		return output.String()
	}
	withCarrier, withoutCarrier := snapshot(flat), snapshot(clean)
	if withCarrier != withoutCarrier {
		t.Fatal("carrier altered CLI actions, help, flags, or required annotations")
	}
	if strings.Contains(withCarrier, key) {
		t.Fatal("carrier displayed by CLI")
	}
}
