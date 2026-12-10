//go:build !unix

package runtimeregistry

import (
	"fmt"
	"runtime"
)

// lock is unsupported on non-unix platforms. weft targets darwin/linux only;
// this build-tagged stub makes an accidental cross-build fail loudly at the
// call site rather than silently running the registry with no cross-process
// serialization.
func (r *Registry) lock() (func(), error) {
	return nil, fmt.Errorf("runtimeregistry: file locking is not supported on %s (weft targets darwin/linux only)", runtime.GOOS)
}

// readLock is unsupported on non-unix platforms for the same reason as lock.
func (r *Registry) readLock() (func(), error) {
	return nil, fmt.Errorf("runtimeregistry: file locking is not supported on %s (weft targets darwin/linux only)", runtime.GOOS)
}
