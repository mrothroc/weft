//go:build !unix

package pluginserver

import "io/fs"

// fileOwnerUID reports no ownership evidence off unix, so the gate fails closed.
func fileOwnerUID(fs.FileInfo) (int, bool) { return 0, false }
