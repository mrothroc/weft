package cli

import (
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestCLI_BareTasksListsActionSubcommands proves, through the built binary,
// that a bare `weft tasks` renders the plugin-built action subcommands. The
// pluginproxy unit tests build the tree; only the binary proves the help a
// user sees.
func TestCLI_BareTasksListsActionSubcommands(t *testing.T) {
	db := e2eutil.TestDB(t)
	stdout, stderr, err := e2eutil.RunCLI(t, db, "tasks")
	if err != nil {
		t.Fatalf("bare `weft tasks` failed: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	output := stdout + stderr
	_, commands, found := strings.Cut(output, "\nAvailable Commands:\n")
	if !found {
		t.Fatalf("bare `weft tasks` did not render a subcommand list:\n%s", output)
	}
	names := map[string]bool{}
	for _, line := range strings.Split(commands, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			break // the command list ends at the first blank line
		}
		names[fields[0]] = true
	}
	for _, want := range []string{"list", "create"} {
		if !names[want] {
			t.Errorf("bare `weft tasks` subcommand list lacks %q; got %v", want, names)
		}
	}
}

// TestCLI_GetUnknownIDIsNotFound proves `tasks get` and `projects get` with
// an ID that names nothing exit non-zero with a typed NOT_FOUND error. The
// store is seeded first, so the refusal is a lookup miss and not a missing
// store; the seeded project's own get is the positive control.
func TestCLI_GetUnknownIDIsNotFound(t *testing.T) {
	const unknownID = "999999999"
	for _, entity := range []string{"tasks", "projects"} {
		t.Run(entity, func(t *testing.T) {
			db := e2eutil.TestDB(t)
			projectID := e2eutil.ExtractID(t, e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Not Found Probe"))
			e2eutil.MustRunCLI(t, db, "projects", "get", projectID)
			stdout, stderr, err := e2eutil.RunCLI(t, db, entity, "get", unknownID)
			if err == nil {
				t.Fatalf("%s get %s exited 0 for an unknown ID\nstdout: %s", entity, unknownID, stdout)
			}
			if !strings.Contains(stderr, "NOT_FOUND") || !strings.Contains(stderr, "not found") {
				t.Errorf("%s get %s: stderr should carry NOT_FOUND and \"not found\", got: %q", entity, unknownID, stderr)
			}
		})
	}
}
