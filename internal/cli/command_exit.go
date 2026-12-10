package cli

import (
	"os"
	"sync"
	"sync/atomic"
)

type commandExitScope struct {
	mu     sync.Mutex
	leases []func() error
	once   sync.Once
}

var activeCommandExitScope atomic.Pointer[commandExitScope]

func retainCommandExitScope(finish func() error) {
	if scope := activeCommandExitScope.Load(); scope != nil {
		scope.mu.Lock()
		defer scope.mu.Unlock()
		scope.leases = append(scope.leases, finish)
	}
}

func (s *commandExitScope) snapshot() []func() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]func() error(nil), s.leases...)
}

func (s *commandExitScope) finish() {
	s.once.Do(func() {
		leases := s.snapshot()
		for i := len(leases) - 1; i >= 0; i-- {
			finishMaintenanceScope(leases[i])
		}
	})
}

// All CLI process exits pass through this owner. Ordinary errors have returned
// from their command stack and finish registered scopes first. Emergency fuses
// perform no logging or filesystem I/O: their hard deadline cannot wait on the
// failed sink, and their already-durable unfinished records remain unproven.
func exitCLIProcess(code int, unproven bool) {
	if !unproven {
		if scope := activeCommandExitScope.Load(); scope != nil {
			scope.finish()
		}
	}
	os.Exit(code)
}
