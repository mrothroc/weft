//go:build darwin || linux

package sqliteguard

import (
	"os"
	"syscall"
)

func sourceOwnedBy(info os.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && uid >= 0 && int64(stat.Uid) == int64(uid)
}
