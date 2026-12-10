package cli

import (
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// readOnlyEnrollmentCommand is one entry in the closed allowlist of commands
// that create no state and therefore skip maintenance-journal enrollment.
//
// A command belongs here only if it provably creates nothing: no project store,
// runtime directory, lock, log or cache file, under any effective runtime root.
// TestReadOnlyCommandsCreateNoState runs each entry with fresh HOME, WEFT_HOME,
// WEFT_RUNTIME_DIR and WEFT_ADHOC_AUTHORITY_ROOT and asserts nothing appeared;
// adding an entry requires extending that test. The allowlist is deny-by-
// default: any command not listed here keeps enrolling before its first effect.
type readOnlyEnrollmentCommand struct {
	// Path is the resolved Cobra command path the entry matches.
	Path string
	// Args is the exact invocation the no-state guard test drives.
	Args []string
	// DocsOnly, when true, requires the --docs-only flag on the MCP command.
	DocsOnly bool
}

// readOnlyEnrollmentCommands is the single owner of the read-only enrollment
// allowlist. Do not replace it with a verb-name heuristic: an accident of
// naming must never skip enrollment for a command that creates state.
var readOnlyEnrollmentCommands = []readOnlyEnrollmentCommand{
	{Path: "weft docs list", Args: []string{"docs", "list"}},
	{Path: "weft docs get", Args: []string{"docs", "get", "platform-overview"}},
	{Path: "weft mcp", Args: []string{"mcp", "--docs-only"}, DocsOnly: true},
}

// skipsMaintenanceEnrollment reports whether the resolved invocation is on the
// read-only allowlist. Unknown commands, lookup failures and every command that
// is not allowlisted return false so startHost retains the "enrol before any
// creating effect" guarantee.
func skipsMaintenanceEnrollment(resolved commandResolution) bool {
	if resolved.cmd == nil || resolved.err != nil || resolved.lookupOnly {
		return false
	}
	for _, entry := range readOnlyEnrollmentCommands {
		if resolved.cmd.CommandPath() != entry.Path {
			continue
		}
		if entry.DocsOnly {
			return mcpDocsOnlyRequested(resolved)
		}
		return true
	}
	return false
}

// mcpDocsOnlyRequested parses the disposable startup copy of the mcp command's
// flags before Cobra parses them, so enrollment is skipped before any effect.
// A parse failure keeps the conservative enrollment path.
func mcpDocsOnlyRequested(resolved commandResolution) bool {
	flags := startupFlags(resolved.cmd, "readonly-docs-only", func(flags *pflag.FlagSet) {
		startupUsageFlags(resolved.cmd)(flags)
		// Declare a real bool so parsing --docs-only updates the value; copied
		// command flags are ignored-value clones and cannot be read back.
		flags.Bool("docs-only", false, "")
	})
	if flags.Parse(resolved.remaining) != nil {
		return false
	}
	return startupBool(flags, "docs-only")
}

// docsOnlyMCPCommand reports whether cmd is the MCP command serving the
// docs-only surface. It is the parsed counterpart of the pre-parse allowlist
// check, used by runMCP after Cobra has bound the flag.
func docsOnlyMCPCommand(cmd *cobra.Command) bool {
	if cmd.Flags().Lookup("docs-only") == nil {
		return false
	}
	docsOnly, _ := cmd.Flags().GetBool("docs-only")
	return docsOnly
}

// skipsMaintenanceEnrollmentCommand is the post-parse allowlist check used by
// the command's own App bootstrap (initializeApp), where Cobra has bound the
// flags. It shares the one closed allowlist with skipsMaintenanceEnrollment.
func skipsMaintenanceEnrollmentCommand(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	for _, entry := range readOnlyEnrollmentCommands {
		if cmd.CommandPath() != entry.Path {
			continue
		}
		if entry.DocsOnly {
			return docsOnlyMCPCommand(cmd)
		}
		return true
	}
	return false
}
