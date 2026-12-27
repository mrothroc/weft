//go:build !darwin && !linux

package executor

import "os"

const effectStoreFencePlatformSupported = false

func openEffectStoreReadOnly(root *os.Root, path string) (*os.File, error) {
	return root.OpenFile(path, os.O_RDONLY, 0)
}

func sameEffectChangeTime(_, _ os.FileInfo) (bool, error) {
	return false, errEffectStorePlatformUnsupported
}
