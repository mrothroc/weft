//go:build unix

package fullboot

import (
	"fmt"
	"os"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMain(m *testing.M) {
	// The watchdog sentinel belongs exclusively to e2eutil, even on reexec.
	if os.Getenv("WEFT_FULLBOOT_SOCKET") != "" && os.Getenv("WEFT_E2E_WATCHDOG") == "" {
		if err := bridge(os.Getenv("WEFT_FULLBOOT_SOCKET")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		return
	}
	e2eutil.RunTests(m)
}
