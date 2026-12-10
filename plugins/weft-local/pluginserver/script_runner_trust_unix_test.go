//go:build unix

package pluginserver

import (
	"fmt"
	"math"
	"syscall"
)

// fakeOwnerSys builds the platform ownership evidence for a synthetic uid so
// the predicate test can exercise a foreign owner without chown.
func fakeOwnerSys(uid int) any {
	if uid < 0 || uid > math.MaxUint32 {
		panic(fmt.Sprintf("synthetic uid %d out of range", uid))
	}
	return &syscall.Stat_t{Uid: uint32(uid)}
}
