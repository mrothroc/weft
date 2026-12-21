package clifixture

import (
	"bytes"
	"os"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func IsolateRuntime(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_DB", "")
	t.Setenv("WEFT_API_KEY", "")
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	runtime := t.TempDir()
	if err := os.Chmod(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtime)
}

func PrepareCommand(t *testing.T, cmd *cobra.Command) *bytes.Buffer {
	t.Helper()
	IsolateRuntime(t)
	previousContext := cmd.Context()
	previousOut, previousErr := cmd.OutOrStdout(), cmd.ErrOrStderr()
	cmd.Flags().VisitAll(func(flag *pflag.Flag) {
		value, changed := flag.Value.String(), flag.Changed
		t.Cleanup(func() {
			if err := flag.Value.Set(value); err != nil {
				t.Error(err)
			}
			flag.Changed = changed
		})
		if err := flag.Value.Set(flag.DefValue); err != nil {
			t.Fatal(err)
		}
		flag.Changed = false
	})
	out := &bytes.Buffer{}
	cmd.SetContext(t.Context())
	cmd.SetOut(out)
	cmd.SetErr(out)
	t.Cleanup(func() {
		cmd.SetArgs(nil)
		cmd.SetContext(previousContext)
		cmd.SetOut(previousOut)
		cmd.SetErr(previousErr)
	})
	return out
}
