//go:build unix

package dispatchdeadlinecli

import (
	"fmt"
	"os"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/dispatchdeadlinefixture"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMain(m *testing.M) {
	if err := dispatchdeadlinefixture.SetGitMaintenanceEnv(nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	e2eutil.RunTests(m)
}
