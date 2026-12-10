package authconfig

import (
	"os"
	"path/filepath"
	"sync"
)

var authFileObserver struct {
	sync.RWMutex
	callback func(operation, path string)
}

// ObserveFileAccess observes host auth file operations before they are attempted,
// including failures. Paths are normalized lexically, without filesystem probes.
// Install before bootstrap and restore after teardown; observers never see data.
// Scoped observers must not overlap; callers serialize their observation scope.
func ObserveFileAccess(observer func(operation, path string)) (restore func()) {
	authFileObserver.Lock()
	prior := authFileObserver.callback
	authFileObserver.callback = observer
	authFileObserver.Unlock()
	return func() { authFileObserver.Lock(); authFileObserver.callback = prior; authFileObserver.Unlock() }
}

func observeAuthFile(operation, path string) {
	absolute, err := filepath.Abs(path)
	if err == nil {
		path = absolute
	}
	authFileObserver.RLock()
	callback := authFileObserver.callback
	authFileObserver.RUnlock()
	if callback != nil {
		callback(operation, filepath.Clean(path))
	}
}
func readAuthFile(path string) ([]byte, error) {
	observeAuthFile("read", path)
	return os.ReadFile(path)
}
func statAuthFile(path string) (os.FileInfo, error) {
	observeAuthFile("stat", path)
	return os.Stat(path)
}
func access(path string, mode uint32) bool {
	observeAuthFile("access", path)
	return platformAccess(path, mode)
}
