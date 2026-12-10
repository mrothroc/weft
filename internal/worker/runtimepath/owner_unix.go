//go:build unix

package runtimepath

import (
	"os"
	"syscall"
)

func rootOwnedByUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int64(stat.Uid) == int64(os.Geteuid())
}
