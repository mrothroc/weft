// Package workerscope decides whether this process runs as part of a test and,
// only then, supplies a test-scoped worker identity. A release build is never
// in test mode: it ignores the private keys below, whatever their values, so an
// inherited key cannot change an operator's worker id or keychain use.
//
// Test mode holds in a binary built by `go test` (testing.Testing) or in a host
// compiled with the weft_test_host tag by a test build owner.
package workerscope

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
)

const (
	// ScopeEnv carries a package run's scope to its test processes. It is read
	// only in test mode.
	ScopeEnv = "GO_WEFT_TEST_WORKER_SCOPE"
	// GuardEnv names the gate's keychain receipt file. It is read only in test mode.
	GuardEnv = "GO_WEFT_TEST_WORKER_GUARD"
	// ProductionStablePrefix is the namespace of host-derived production worker ids.
	ProductionStablePrefix = "weft-worker-"

	scopeBytes = 16
)

// TestMode reports whether this process is a test binary or a test-tagged host.
func TestMode() bool { return active(testHostBuild, testing.Testing()) }

func active(tagged, testBinary bool) bool { return tagged || testBinary }

// Scope returns the test scope (32 lowercase hex characters): the inherited
// package scope when present, else one random scope per process. It returns ""
// outside test mode and refuses a malformed value or a randomness failure.
func Scope() (string, error) { return current().scope() }

// StableWorkerID returns the registration id a test process uses in place of
// the host-derived production id.
func StableWorkerID() (string, error) { return current().stableWorkerID() }

// LocalWorkerPrefix returns the prefix of local runtime worker ids in test mode.
func LocalWorkerPrefix() (string, error) { return current().localWorkerPrefix() }

// Receipt returns the gate receipt path, or "" outside test mode or a gate run.
// It is the value this process started with: a test that later redirects or
// clears the key cannot move where its keychain attempts are recorded.
func Receipt() string { return startupReceipt }

// startupReceipt is read once, during package initialization, before any test
// or command runs.
var startupReceipt = current().receipt()

// RefuseProductionIdentity rejects a production-namespace worker id at test
// identity ingress. Outside test mode it accepts every id.
func RefuseProductionIdentity(workerID string) error {
	return current().refuseProductionIdentity(workerID)
}

type resolver struct {
	active bool
	getenv func(string) string
	read   func([]byte) (int, error)
	// generated holds the one scope a process draws when none is inherited.
	// It is nil in unit fixtures, which draw on every call.
	generated *generatedScope
}

type generatedScope struct {
	once  sync.Once
	scope string
	err   error
}

var processScope generatedScope

func current() resolver {
	return resolver{active: TestMode(), getenv: os.Getenv, read: readScopeRandom, generated: &processScope}
}

func readScopeRandom(buf []byte) (int, error) { return io.ReadFull(rand.Reader, buf) }

func (r resolver) scope() (string, error) {
	if !r.active {
		return "", nil
	}
	if value := r.getenv(ScopeEnv); value != "" {
		if !valid(value) {
			return "", fmt.Errorf("worker_test_scope_invalid: %s must be %d lowercase hex characters", ScopeEnv, 2*scopeBytes)
		}
		return value, nil
	}
	if r.read == nil {
		return "", fmt.Errorf("worker_test_scope_unavailable: no randomness source")
	}
	if r.generated == nil {
		return generate(r.read)
	}
	r.generated.once.Do(func() { r.generated.scope, r.generated.err = generate(r.read) })
	return r.generated.scope, r.generated.err
}

func generate(read func([]byte) (int, error)) (string, error) {
	buf := make([]byte, scopeBytes)
	if _, err := read(buf); err != nil {
		return "", fmt.Errorf("worker_test_scope_unavailable: generate scope: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// ValidScope reports whether value is a well-formed scope.
func ValidScope(value string) bool { return valid(value) }

func valid(value string) bool {
	if len(value) != 2*scopeBytes {
		return false
	}
	for _, c := range value {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func (r resolver) stableWorkerID() (string, error) {
	scope, err := r.testScope()
	if err != nil {
		return "", err
	}
	return "weft-test-worker-" + scope, nil
}

func (r resolver) localWorkerPrefix() (string, error) {
	scope, err := r.testScope()
	if err != nil {
		return "", err
	}
	return "worker-test-" + scope, nil
}

func (r resolver) testScope() (string, error) {
	if !r.active {
		return "", fmt.Errorf("worker_test_scope_outside_test_mode")
	}
	return r.scope()
}

func (r resolver) receipt() string {
	if !r.active {
		return ""
	}
	return r.getenv(GuardEnv)
}

func (r resolver) refuseProductionIdentity(workerID string) error {
	if r.active && strings.HasPrefix(workerID, ProductionStablePrefix) {
		return fmt.Errorf("worker_test_production_identity: test processes must not use production worker id %q", workerID)
	}
	return nil
}
