package executor

import (
	"os"
	"syscall"
)

func openEffectStoreReadOnly(root *os.Root, path string) (*os.File, error) {
	return root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

const effectStoreFencePlatformSupported = true

func sameEffectChangeTime(a, b os.FileInfo) (bool, error) {
	left, ok := a.Sys().(*syscall.Stat_t)
	right, other := b.Sys().(*syscall.Stat_t)
	return ok && other && left.Ctimespec == right.Ctimespec, nil
}
