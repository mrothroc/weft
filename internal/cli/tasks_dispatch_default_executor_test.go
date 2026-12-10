package cli

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp"
)

func TestDispatchDefaultExecutorFlagHelp(t *testing.T) {
	tool := mcp.NewDaemonTool(nil).Definition()
	property := tool.InputSchema.Properties["executor"].(map[string]any)
	flag := tasksDispatchCmd.Flags().Lookup("executor")
	for name, text := range map[string]string{"schema": property["description"].(string), "flag": flag.Usage, "tool": tool.Description} {
		if !strings.Contains(text, "default_executor") {
			t.Errorf("%s description omits default_executor: %s", name, text)
		}
	}
	_, selection, found := strings.Cut(flag.Usage, "For local ")
	if !found {
		t.Fatal("flag help omits the local selection sentence")
	}
	for _, text := range []string{property["description"].(string), tool.Description} {
		if !strings.Contains(text, "For local "+selection) {
			t.Fatalf("MCP and CLI selection sentences differ: %s", text)
		}
	}
}
