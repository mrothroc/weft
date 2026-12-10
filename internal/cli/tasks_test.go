package cli

// An earlier refactor migrated the `weft tasks` action
// subcommands from static cobra commands to the
// CLI plugin proxy (internal/cli/pluginproxy/) backed by the weft-local
// plugin's `tasks` tool. The tests that previously locked in static
// `tasksListCmd / tasksCreateCmd / tasksUpdateCmd / tasksWorkLogsCmd /
// tasksEscalationsCmd / tasksResolveEscalationCmd / tasksBatchCmd` cobra
// objects + their flags were removed because those objects no longer
// exist — the proxy builds them at startup from the plugin's
// schemas/tasks.json. The structural guarantee is now: (a) the proxy can
// build the parent and attach static sibling subcommands, and (b) the plugin's
// tasks tool dispatches the actions (covered by plugins/weft-local live
// handler tests).
//
// The tests retained here cover concerns that remain CLI-side after the
// migration: error mapping in handleTaskError, the daemon-DB navigational
// error format used by escalation lookups, and the static `tasks watch`
// subcommand declared by tasks_watch.go.

import (
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/pluginproxy"
)

// --- Watch subcommand (still a static cobra command in tasks_watch.go) ---

func TestTasksWatchCmd_Registered(t *testing.T) {
	previousParent := tasksWatchCmd.Parent()
	t.Cleanup(func() {
		if current := tasksWatchCmd.Parent(); current != nil && current != previousParent {
			current.RemoveCommand(tasksWatchCmd)
		}
		if previousParent != nil && childCommandNamed(previousParent, tasksWatchCmd.Name()) == nil {
			previousParent.AddCommand(tasksWatchCmd)
		}
	})

	root := &cobra.Command{Use: "weft"}
	if err := pluginproxy.Register(root, []app.ActiveBundleTool{{
		Name:        "tasks",
		Description: "Manage tasks",
		Schema: map[string]any{
			"type":     "object",
			"required": []any{"action"},
			"properties": map[string]any{
				"action": map[string]any{"type": "string", "enum": []any{"list"}},
			},
		},
		OwnerPlugin: "test",
		SourceRank:  1,
	}}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	tasksParent := childCommandNamed(root, "tasks")
	if tasksParent == nil {
		t.Fatal("proxy did not build tasks parent")
	}
	if childCommandNamed(tasksParent, "watch") != tasksWatchCmd {
		t.Fatal("tasksWatchCmd not registered under proxy-built tasks parent")
	}
}

func TestTasksWatchCmd_HasTimeoutFlag(t *testing.T) {
	f := tasksWatchCmd.Flags().Lookup("timeout")
	if f == nil {
		t.Fatal("watch command missing --timeout flag")
	}
}

// --- Escalation error format (host-side error mapping) ---

func TestTasksEscalationsCmd_NoDaemonDB(t *testing.T) {
	// Verify the navigational error format for missing daemon DB.
	err := &NavigationalError{
		Err:        errors.New("daemon database not found at .weft/daemon.db"),
		Suggestion: "weft scheduler start  (run the scheduler first to create the database)",
	}
	if !strings.Contains(err.Error(), "daemon database not found") {
		t.Errorf("unexpected error format: %s", err.Error())
	}
	if !strings.Contains(err.Error(), "Try: weft scheduler start") {
		t.Errorf("expected scheduler start suggestion, got: %s", err.Error())
	}
}

// --- handleTaskError mapping (still host-side, lives in tasks_errors.go) ---

func TestHandleTaskError_NotFound(t *testing.T) {
	err := handleTaskError(apperrors.ErrNotFound, "task-123")
	var navErr *NavigationalError
	if !errors.As(err, &navErr) {
		t.Fatal("expected NavigationalError")
	}
	if !strings.Contains(navErr.Error(), "task-123") {
		t.Errorf("expected task ID in error, got: %s", navErr.Error())
	}
	if navErr.Suggestion != "weft tasks list" {
		t.Errorf("expected 'weft tasks list' suggestion, got: %s", navErr.Suggestion)
	}
}

func TestHandleTaskError_Invalid(t *testing.T) {
	err := handleTaskError(apperrors.ErrInvalid, "task-456")
	var navErr *NavigationalError
	if !errors.As(err, &navErr) {
		t.Fatal("expected NavigationalError")
	}
	if navErr.Suggestion != "weft tasks create --help" {
		t.Errorf("expected 'weft tasks create --help' suggestion, got: %s", navErr.Suggestion)
	}
}

func TestHandleTaskError_Conflict(t *testing.T) {
	err := handleTaskError(apperrors.ErrConflict, "task-789")
	var navErr *NavigationalError
	if !errors.As(err, &navErr) {
		t.Fatal("expected NavigationalError")
	}
	if navErr.Suggestion != "weft tasks get task-789" {
		t.Errorf("expected 'weft tasks get task-789' suggestion, got: %s", navErr.Suggestion)
	}
}

func TestHandleTaskError_Forbidden(t *testing.T) {
	err := handleTaskError(apperrors.ErrForbidden, "task-abc")
	var navErr *NavigationalError
	if !errors.As(err, &navErr) {
		t.Fatal("expected NavigationalError")
	}
	if navErr.Suggestion != "weft auth login" {
		t.Errorf("expected 'weft auth login' suggestion, got: %s", navErr.Suggestion)
	}
}

func TestHandleTaskError_Unknown(t *testing.T) {
	original := errors.New("something unexpected")
	err := handleTaskError(original, "task-xyz")
	if err != original {
		t.Errorf("unknown errors should pass through unchanged, got: %v", err)
	}
}

func childCommandNamed(parent *cobra.Command, name string) *cobra.Command {
	for _, child := range parent.Commands() {
		if child.Name() == name {
			return child
		}
	}
	return nil
}
