//go:build unix

package pluginserver

import (
	"io/fs"
	"syscall"
)

// fileOwnerUID reads the owning uid from platform file metadata. It reports
// false when the platform exposes no such evidence, so callers fail closed.
func fileOwnerUID(info fs.FileInfo) (int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
