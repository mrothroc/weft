//go:build unix

package taskevents

import (
	"fmt"
	"os"
	"syscall"
)

// ownedByCurrentUser verifies the discovery directory is owned by the uid of
// the current process. On a shared machine this prevents a different local user
// from supplying the directory (and the endpoint .addr files inside it). The
// caller has already rejected symlinks and group/other-accessible modes; this
// closes the remaining "directory owned by someone else" case.
func ownedByCurrentUser(info os.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		// Unknown stat backing — fail closed rather than assume ownership.
		return fmt.Errorf("cannot determine directory owner")
	}
	if uid := os.Getuid(); int(st.Uid) != uid {
		return fmt.Errorf("owned by uid %d, not the current uid %d", st.Uid, uid)
	}
	return nil
}
