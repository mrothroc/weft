package singleshot

import (
	"fmt"
	"os"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/servicetest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const initStoreArg = "--single-shot-init-store"

// TestMain owns one host build and the watchdog for this package. The template
// repository is created lazily in the OS temp tree (see templateRepo) and shared
// by every scenario. Its lifetime spans this process; OS temp cleanup reclaims it.
func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == initStoreArg {
		store, err := servicetest.NewSQLiteStore(os.Args[2], os.Args[3], false)
		if err == nil {
			err = store.Close()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	e2eutil.RunTests(m)
}
