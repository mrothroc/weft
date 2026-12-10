package cli

import (
	"context"
	"io"
	"os"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestExecuteCapturesRuntimeInputs(t *testing.T) {
	oldRoot, oldArgs := rootCmd, os.Args
	t.Cleanup(func() { rootCmd = oldRoot; os.Args = oldArgs })
	rootCmd = &cobra.Command{Use: "weft", Version: "fixture"}
	rootCmd.SetOut(io.Discard)
	rootCmd.SetContext(context.Background())
	rootCmd.SetArgs([]string{"--version"})
	os.Args = []string{"weft", "--version"}
	runtimeDir, authorityDir, home, temporary := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv(runtimepath.Env, runtimeDir)
	t.Setenv(runtimepath.AuthorityEnv, authorityDir)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("TMPDIR", temporary)
	t.Setenv("TMP", temporary)
	t.Setenv("TEMP", temporary)
	i := newInvocation()
	i.execute()
	inputs, ok := i.inputs.Paths, true
	if !ok || inputs.RuntimeDir != runtimeDir || inputs.AuthorityDir != authorityDir || inputs.Home != home || inputs.TempDir != temporary {
		t.Fatal("entry did not capture path configuration")
	}
	t.Setenv(runtimepath.AuthorityEnv, "relative-after-capture")
	if i.inputs.Paths.AuthorityDir != authorityDir {
		t.Fatal("command reread ambient authority")
	}
}

func TestExecuteInputsRefreshAcrossInvocations(t *testing.T) {
	oldRoot, oldArgs := rootCmd, os.Args
	t.Cleanup(func() { rootCmd = oldRoot; os.Args = oldArgs })
	t.Setenv(runtimepath.Env, "")
	var previous invocation
	for n := 0; n < 2; n++ {
		home, cwd := t.TempDir(), t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Chdir(cwd)
		rootCmd = &cobra.Command{Use: "weft", Version: "fixture"}
		rootCmd.SetOut(io.Discard)
		rootCmd.SetArgs([]string{"--version"})
		os.Args = []string{"weft", "--version"}
		i := newInvocation()
		i.execute()
		physical, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if i.inputs.Paths.Home != home || i.inputs.WorkingDir != physical {
			t.Fatal("Execute retained another invocation's HOME/cwd")
		}
		layout, err := i.inputs.Paths.Layout()
		if err != nil {
			t.Fatal(err)
		}
		want, werr := runtimepath.Resolve("", home)
		if werr != nil {
			t.Fatal(werr)
		}
		if layout.Root != want.Root {
			t.Fatal("Execute resolved another HOME")
		}
		if n > 0 && (previous.inputs.Paths.Home == home || previous.inputs.WorkingDir == physical) {
			t.Fatal("Execute cached inputs")
		}
		previous = i
	}
}

// testRuntimeInputs captures the current process's runtime inputs for direct
// handler calls in tests. Handler callers below a composition root receive these
// explicitly instead of the handler re-reading the environment.
func testRuntimeInputs() runtimepath.Inputs { return runtimepath.CaptureProcess().Paths }
