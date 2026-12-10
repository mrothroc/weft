package e2eutil

import (
	"sync"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

var fixtureRuntimes = struct {
	sync.Mutex
	roots map[testing.TB]string
}{roots: make(map[testing.TB]string)}

// PrivateRuntimeRoot selects one private runtime per test for subprocesses,
// without changing HOME or the parent process environment.
func PrivateRuntimeRoot(t testing.TB) string {
	t.Helper()
	fixtureRuntimes.Lock()
	defer fixtureRuntimes.Unlock()
	if root, ok := fixtureRuntimes.roots[t]; ok {
		return root
	}
	root := runtimeenv.NewRuntimeRoot(t)
	fixtureRuntimes.roots[t] = root
	t.Cleanup(func() {
		fixtureRuntimes.Lock()
		defer fixtureRuntimes.Unlock()
		delete(fixtureRuntimes.roots, t)
	})
	return root
}
