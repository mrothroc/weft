package cliartifact

import (
	"os"
	"syscall"
)

// digestDevice preserves the native device value without integer conversion.
type digestDevice = int32

func digestFileIdentity(info os.FileInfo) (digestIdentity, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return digestIdentity{}, false
	}
	return digestIdentity{stat.Dev, stat.Ino, info.Size(), info.ModTime().UnixNano(), stat.Ctimespec.Sec*1e9 + stat.Ctimespec.Nsec}, true
}
