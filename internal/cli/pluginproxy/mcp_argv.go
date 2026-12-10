package pluginproxy

import (
	"fmt"
	"strings"
)

// RejectMCPSyntax prevents help-only parents from accepting an MCP invocation
// as unused positional arguments. It never executes the suggested command.
func RejectMCPSyntax(commandPath string, args []string) error {
	if len(args) == 0 || !strings.HasPrefix(args[0], "action=") {
		return nil
	}
	action := strings.TrimPrefix(args[0], "action=")
	suggestion := commandPath + " " + action
	for _, arg := range args[1:] {
		key, _, ok := strings.Cut(arg, "=")
		if ok {
			suggestion += " --" + strings.ReplaceAll(key, "_", "-") + " ..."
		}
	}
	return fmt.Errorf("that is MCP syntax; the CLI equivalent is `%s`", suggestion)
}
