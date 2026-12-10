package cli

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func TestM0StaticCommandRefusalInventory(t *testing.T) {
	var visit func(*cobra.Command)
	count := 0
	visit = func(command *cobra.Command) {
		if command.Runnable() {
			args := strings.Fields(command.CommandPath())[1:]
			required := false
			command.Flags().VisitAll(func(flag *pflag.Flag) {
				if len(flag.Annotations[cobra.BashCompOneRequiredFlag]) != 0 {
					required = true
				}
			})
			t.Logf("command=%q args_validator=%t required_flags=%t static_administrative=%t raw_flags=%t", strings.Join(args, " "), command.Args != nil, required, issuerContextInvocation(resolveInvocation(rootCmd, args)), command.DisableFlagParsing)
			count++
		}
		for _, child := range command.Commands() {
			visit(child)
		}
	}
	visit(rootCmd)
	if count == 0 {
		t.Fatal("empty command inventory")
	}
	t.Logf("runnable_static_commands=%d", count)
}
