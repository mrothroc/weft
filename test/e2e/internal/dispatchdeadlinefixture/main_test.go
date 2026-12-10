//go:build unix

package dispatchdeadlinefixture

import (
	"fmt"
	"os"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMain(m *testing.M) {
	if err := SetGitMaintenanceEnv(nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if os.Getenv("GO_WEFT_DEADLINE_RELAY_PROBE") == "1" {
		if err := RunRelay(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	e2eutil.RunTests(m)
}
