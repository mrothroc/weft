package pluginserver

import (
	"os"
	"path/filepath"
)

// testTmpdirAllocationRoot is the private allocation root a tmpdir worker
// fixture registers. Acquisition records each run's allocation beneath it and
// refuses a tmpdir registration without one; storage never opens the path.
func testTmpdirAllocationRoot() string {
	return filepath.Join(os.TempDir(), "weft-pluginserver-tmpdir-allocations")
}
