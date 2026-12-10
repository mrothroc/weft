// Package servicetest hosts test fixtures for internal/service interfaces
// that production code must not depend on. Tests across packages can
// import this package without dragging plugin-owned types into their own
// import graph.
//
// MockGateRunner is the canonical fake implementation of
// service.GateRunner. The interface returns a neutral *coreresult.Result
// envelope; this fixture stores and returns that neutral result shape
// directly so service tests remain independent of plugin review DTOs.
package servicetest

import (
	"context"
	"sync"

	coreresult "wefthq.dev/weft/core/result"
)

// MockGateRunner satisfies internal/service.GateRunner for testing. Tests
// author results in the neutral coreresult.Result shape returned by the
// GateRunner interface.
//
// Two modes:
//   - Result: single-result mode. Returned for any gateName.
//   - Results: keyed-by-gate-name multi-result mode. Falls back to a
//     synthesized approved result for any unknown gate.
//
// Err short-circuits both modes.
type MockGateRunner struct {
	mu sync.Mutex

	Result  *coreresult.Result            // single-result mode
	Results map[string]*coreresult.Result // multi-result mode (keyed by gate name)
	Err     error

	called    bool
	lastGate  string
	lastInput any
}

// RunGate satisfies the service.GateRunner interface. It records the
// invocation, then returns either the configured Err, the matching
// Results entry, a synthesized approved fallback, or the single Result.
func (m *MockGateRunner) RunGate(_ context.Context, gateName string, artifact any) (*coreresult.Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.called = true
	m.lastGate = gateName
	m.lastInput = artifact
	if m.Err != nil {
		return nil, m.Err
	}
	if m.Results != nil {
		if r, ok := m.Results[gateName]; ok {
			return r, nil
		}
		return &coreresult.Result{Passed: true, GateName: gateName}, nil
	}
	return m.Result, nil
}

// WasCalled reports whether RunGate has been invoked.
func (m *MockGateRunner) WasCalled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.called
}

// Gate returns the most recent gate name passed to RunGate.
func (m *MockGateRunner) Gate() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastGate
}

// Input returns the most recent artifact passed to RunGate.
func (m *MockGateRunner) Input() any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastInput
}
