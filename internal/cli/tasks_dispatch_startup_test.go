package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
)

func TestForegroundDispatchDefersAppBoot(t *testing.T) {
	singleShotCommandFixture(t)
	root := t.TempDir()
	t.Chdir(root)
	previous := cliApp
	cliApp = nil
	t.Cleanup(func() { cliApp = previous })
	if err := tasksDispatchCmd.Flags().Set("placement", "adhoc"); err != nil {
		t.Fatal(err)
	}
	if err := initApp(tasksDispatchCmd, nil, newInvocation().inputs); err != nil {
		t.Errorf("foreground pre-run booted generic storage app: %v", err)
	}
	if cliApp != nil {
		t.Error("foreground pre-run initialized an app before source selection")
	}
}

func TestForegroundStartupUsesParsedPlacement(t *testing.T) {
	singleShotCommandFixture(t)
	root := t.TempDir()
	t.Chdir(root)
	markProjectFixture(t, root)
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte("{broken"), 0600); err != nil {
		t.Fatal(err)
	}
	previous := cliApp
	cliApp = nil
	t.Cleanup(func() { cliApp = previous })
	var oldParent *cobra.Command
	for _, cmd := range rootCmd.Commands() {
		if cmd.Name() == "tasks" {
			oldParent = cmd
			rootCmd.RemoveCommand(cmd)
			break
		}
	}
	oldDispatchParent := tasksDispatchCmd.Parent()
	if oldDispatchParent != nil {
		oldDispatchParent.RemoveCommand(tasksDispatchCmd)
	}
	parent := &cobra.Command{Use: "tasks"}
	parent.AddCommand(tasksDispatchCmd)
	rootCmd.AddCommand(parent)
	t.Cleanup(func() {
		parent.RemoveCommand(tasksDispatchCmd)
		rootCmd.RemoveCommand(parent)
		if oldParent != nil {
			rootCmd.AddCommand(oldParent)
		}
		if oldDispatchParent != nil {
			oldDispatchParent.AddCommand(tasksDispatchCmd)
		}
	})
	for _, tc := range []struct {
		name   string
		args   []string
		skip   bool
		format string
	}{
		{"after-argument", []string{"tasks", "dispatch", "fixture", "--placement", "adhoc"}, true, "text"},
		{"before-argument", []string{"tasks", "dispatch", "--placement=adhoc", "fixture"}, true, "text"},
		{"json-before-command", []string{"--output-format", "json", "tasks", "dispatch", "--placement=adhoc", "fixture"}, true, "json"},
		{"json-before-parser-error", []string{"--output-format=json", "tasks", "dispatch", "--unknown"}, true, "json"},
		{"terminator", []string{"tasks", "dispatch", "--", "--placement", "adhoc", "--output-format", "json"}, false, "text"},
		{"pool", []string{"tasks", "dispatch", "fixture", "--placement", "pool"}, false, "text"},
		{"pool-explicit-no-help", []string{"tasks", "dispatch", "fixture", "--help=false"}, false, "text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			foreground, format := foregroundDispatchFormat(resolveInvocation(rootCmd, tc.args))
			if foreground != tc.skip || format != tc.format {
				t.Errorf("resolved foreground and format = %t, %q, want %t, %q", foreground, format, tc.skip, tc.format)
			}
			err := registerStartupForTest(tc.args, newInvocation().inputs)
			if (err == nil) != tc.skip {
				t.Errorf("early boot selection: err=%v skip=%v", err, tc.skip)
			}
			if cliApp != nil {
				t.Fatal("invalid fixture config unexpectedly booted")
			}
		})
	}
}
