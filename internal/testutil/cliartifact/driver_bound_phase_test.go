package cliartifact

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// driverBoundTestContext closes Done only when the test triggers it and then
// reports context.DeadlineExceeded. It lets a test expire the driver bound at
// the moment the observed phase is entered, instead of guessing a wall-clock
// budget for the pre-bound work, which a loaded Linux runner can exceed.
type driverBoundTestContext struct {
	context.Context
	done chan struct{}
	hit  atomic.Bool
}

func newDriverBoundTestContext(parent context.Context) *driverBoundTestContext {
	return &driverBoundTestContext{Context: parent, done: make(chan struct{})}
}

func (c *driverBoundTestContext) Done() <-chan struct{} { return c.done }

func (c *driverBoundTestContext) Err() error {
	if c.hit.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

func (c *driverBoundTestContext) expire() {
	if c.hit.CompareAndSwap(false, true) {
		close(c.done)
	}
}

// TestDriverBuildBoundNamesExpiredPhase drives the driver's bounded context to
// expire in two different phases. It reuses the package's existing seams: the
// driverCompiler parameter of compileDriverArtifact (through driverBuildCompiler)
// for the compile phase, and the real proof-cache flight used by concurrent
// acquisitions for the flight_wait phase. Neither the bound nor production
// behaviour changes.
func TestDriverBuildBoundNamesExpiredPhase(t *testing.T) {
	// Force the non-deferred environment path and run the source check once
	// outside the observed acquisition so only the phases under test run.
	priorScope := initializedDriverScope.Load()
	initializedDriverScope.Store(nil)
	t.Cleanup(func() { initializedDriverScope.Store(priorScope) })
	if _, err := selectedCommandScope(context.Background()); err != nil {
		t.Fatal(err)
	}
	c, err := readBuildHandoff()
	if err != nil {
		t.Fatal(err)
	}
	if err := validateBuildInputs(c, compiledBuildContext, true); err != nil {
		t.Fatal(err)
	}

	t.Run("compile", func(t *testing.T) {
		restore := driverBuildCompiler
		entered := make(chan struct{})
		driverBuildCompiler = func(ctx context.Context, _ string, _ []string, _ map[string][]byte, _, _ []string) (string, error) {
			close(entered)
			<-ctx.Done()
			return "", ctx.Err()
		}
		t.Cleanup(func() { driverBuildCompiler = restore })
		environment := replaceEnv(artifacts.env, "GO_WEFT_CLI_BOUND_PHASE_CASE", t.Name())
		ctx := newDriverBoundTestContext(t.Context())
		done := make(chan error, 1)
		go func() { _, err := acquireCLIDriver(ctx, Default, nil, environment); done <- err }()
		select {
		case <-entered:
		case <-time.After(30 * time.Second):
			t.Fatal("compile phase never entered")
		}
		ctx.expire()
		assertDriverBoundExpired(t, <-done, driverPhaseCompile)
	})

	t.Run("flight_wait", func(t *testing.T) {
		environment := replaceEnv(artifacts.env, "GO_WEFT_CLI_BOUND_PHASE_CASE", t.Name())
		key := driverBuildTestKey(t, environment)
		artifacts.proofs.mu.Lock()
		if artifacts.proofs.flights == nil {
			artifacts.proofs.flights = map[string]*driverProofFlight{}
		}
		artifacts.proofs.flights[key] = &driverProofFlight{done: make(chan struct{})}
		artifacts.proofs.mu.Unlock()
		t.Cleanup(func() {
			artifacts.proofs.mu.Lock()
			delete(artifacts.proofs.flights, key)
			artifacts.proofs.mu.Unlock()
		})
		before := proofMetrics.keyWaits.Load()
		ctx := newDriverBoundTestContext(t.Context())
		done := make(chan error, 1)
		go func() { _, err := acquireCLIDriver(ctx, Default, nil, environment); done <- err }()
		reviewWaitForWaiter(t, before)
		ctx.expire()
		assertDriverBoundExpired(t, <-done, driverPhaseFlightWait)
	})

	t.Run("non_deadline_compile_error", func(t *testing.T) {
		sentinel := errors.New("fixture compile failure")
		restore := driverBuildCompiler
		driverBuildCompiler = func(context.Context, string, []string, map[string][]byte, []string, []string) (string, error) {
			return "", sentinel
		}
		t.Cleanup(func() { driverBuildCompiler = restore })
		environment := replaceEnv(artifacts.env, "GO_WEFT_CLI_BOUND_PHASE_CASE", t.Name())
		_, err := acquireCLIDriver(t.Context(), Default, nil, environment)
		if !errors.Is(err, sentinel) {
			t.Fatalf("compile failure identity lost: %v", err)
		}
		if err.Error() != sentinel.Error() {
			t.Fatalf("non-deadline compile error text changed: %q", err.Error())
		}
	})
}

// driverBuildTestKey mirrors acquireCLIDriver's key computation for the
// non-deferred path so a test can seed the exact flight a later acquisition
// will wait on.
func driverBuildTestKey(t *testing.T, environment []string) string {
	t.Helper()
	c, err := readBuildHandoff()
	if err != nil {
		t.Fatal(err)
	}
	scope := initializedDriverScope.Load()
	if requireVerifiedContent() && scope != nil && scope == commandScope {
		environment, err = driverEnvironmentForScope(c, environment, scope)
	} else {
		environment, err = driverCommandEnvironment(context.Background(), c, environment)
	}
	if err != nil {
		t.Fatal(err)
	}
	p, err := prepareDriverInputs(c, Default, nil, environment)
	if err != nil {
		t.Fatal(err)
	}
	return artifactKeyEnvironment("./internal/cli", p.Flags, p.Overlay, nil, p.Environment)
}

func assertDriverBoundExpired(t *testing.T, err error, running string) {
	t.Helper()
	if err == nil {
		t.Fatal("driver build did not fail after the bound")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline identity lost: %v", err)
	}
	text := err.Error()
	if !strings.HasPrefix(text, "driver build bound expired in phase="+running+":") {
		t.Fatalf("phase diagnostic missing phase=%s: %s", running, text)
	}
	var listed []string
	for _, name := range driverBuildPhaseOrder {
		if strings.Contains(text, " "+name+"=") {
			listed = append(listed, name)
		}
	}
	if len(listed) == 0 || listed[len(listed)-1] != running {
		t.Fatalf("reached phases %v do not end at %s", listed, running)
	}
	// Reached phases must appear in the fixed canonical order. A phase this
	// path never enters (source, on the non-deferred path) is simply absent.
	pos := 0
	for _, name := range listed {
		for pos < len(driverBuildPhaseOrder) && driverBuildPhaseOrder[pos] != name {
			pos++
		}
		if pos == len(driverBuildPhaseOrder) {
			t.Fatalf("phase order drifted: %v", listed)
		}
		pos++
	}
}
