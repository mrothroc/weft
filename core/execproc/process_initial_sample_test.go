//go:build darwin || linux

package execproc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// This wire view deliberately compiles against the pre-diagnostic API, so the
// first red is a missing outcome field, not a compiler error.
type initialDiagnosticWire struct {
	DeadlineAfterNS         int64   `json:"deadline_after_ns"`
	WallToDeadlineNS        *int64  `json:"wall_to_deadline_ns"`
	SampleElapsedNS         int64   `json:"sample_elapsed_ns"`
	GoroutineStartLatencyNS *int64  `json:"goroutine_start_latency_ns"`
	CensusEnterNS           *int64  `json:"census_enter_ns"`
	CensusExitNS            *int64  `json:"census_exit_ns"`
	RetryCount              *uint64 `json:"retry_count"`
	ReturnedAfterDeadline   *bool   `json:"returned_after_deadline"`
	SnapshotElapsedNS       int64   `json:"snapshot_elapsed_ns"`
}

func initialWire(t *testing.T, value any) *initialDiagnosticWire {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Initial *initialDiagnosticWire `json:"initial_sample"`
	}
	if err = json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Initial
}

type initialDiagnosticSource struct {
	gate    chan struct{}
	entered chan context.Context
	calls   atomic.Int32
	mode    string
	failure error
	track   bool
	mu      sync.Mutex
	blocked []initialDiagnosticPending
}

type initialDiagnosticPending struct {
	trace    *initialSampleTrace
	returned chan struct{}
}
type initialDiagnosticSnapshot struct{}

func (initialDiagnosticSnapshot) Census(_ context.Context, scope ProcessCensusScope) ([]ProcessIdentity, error) {
	leader := scope.Leader
	leader.Zombie = true
	return []ProcessIdentity{leader}, nil
}
func (s *initialDiagnosticSource) Snapshot(ctx context.Context, _ []ProcessCensusScope) (ProcessCensusSnapshot, error) {
	first := s.calls.Add(1) == 1
	if first {
		s.entered <- ctx
	}
	if s.failure != nil {
		return nil, s.failure
	}
	if s.mode == "all" || (first && (s.mode == "first" || s.mode == "cancel")) {
		if s.track {
			trace, _ := ctx.Value(initialSampleKey{}).(*initialSampleTrace)
			pending := initialDiagnosticPending{trace: trace, returned: make(chan struct{})}
			s.mu.Lock()
			s.blocked = append(s.blocked, pending)
			s.mu.Unlock()
			defer close(pending.returned) // Probe return, before boundedCensus's exit mark.
		}
		<-s.gate
	} // intentionally ignores ctx
	return initialDiagnosticSnapshot{}, nil
}

type initialDiagnosticProbe struct {
	source  *initialDiagnosticSource
	sampler *ProcessCensusSampler
}

func (p initialDiagnosticProbe) ProcessCensusSampler() *ProcessCensusSampler { return p.sampler }
func (initialDiagnosticProbe) Capture(_ context.Context, pid int) (ProcessIdentity, error) {
	return ProcessIdentity{PID: pid, Group: pid, Birth: "fixture-birth"}, nil
}
func (p initialDiagnosticProbe) Census(ctx context.Context) ([]ProcessIdentity, error) {
	scope, _ := CensusScopeFromContext(ctx)
	snapshot, err := p.source.Snapshot(ctx, []ProcessCensusScope{scope})
	if err != nil {
		return nil, err
	}
	return snapshot.Census(ctx, scope)
}

type initialDiagnosticObserver struct {
	evidence ProcessEvidence
	failure  error
	entered  chan ProcessEvidence
	release  <-chan struct{}
}

func (*initialDiagnosticObserver) BeforeStart(context.Context, string) error      { return nil }
func (*initialDiagnosticObserver) Started(context.Context, ProcessIdentity) error { return nil }
func (o *initialDiagnosticObserver) Finished(ctx context.Context, e ProcessEvidence) error {
	o.evidence = e
	if o.entered != nil {
		o.entered <- e
	}
	if o.release != nil {
		select {
		case <-o.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return o.failure
}

type initialDiagnosticFixture struct {
	ctx      context.Context
	cancel   context.CancelFunc
	source   *initialDiagnosticSource
	observer *initialDiagnosticObserver
	cmd      *exec.Cmd
	stdin    *os.File
	joined   bool
	release  func()
}

func startInitialDiagnostic(t *testing.T, mode string, o *initialDiagnosticObserver) *initialDiagnosticFixture {
	t.Helper()
	return startInitialDiagnosticWith(t, mode, o, nil)
}

func startInitialDiagnosticWith(t *testing.T, mode string, o *initialDiagnosticObserver, wrap func(initialDiagnosticProbe) ProcessIdentityProbe) *initialDiagnosticFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	s := &initialDiagnosticSource{gate: make(chan struct{}), entered: make(chan context.Context, 1), mode: mode}
	if mode == "error" {
		s.failure = errors.New("fixture permanent census error")
	}
	p := initialDiagnosticProbe{source: s, sampler: NewProcessCensusSampler(s)}
	var probe ProcessIdentityProbe = p
	if wrap != nil {
		probe = wrap(p)
	}
	ctx = WithProcessIdentityProbe(WithProcessObserver(ctx, o), probe)
	r, w, err := os.Pipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "read finish; exit 0")
	cmd.Stdin = r
	ConfigureCommand(cmd)
	var once sync.Once
	f := &initialDiagnosticFixture{ctx: ctx, cancel: cancel, source: s, observer: o, cmd: cmd, stdin: w, release: func() { once.Do(func() { close(s.gate) }) }}
	t.Cleanup(func() {
		f.release()
		cancel()
		_ = w.Close()
		_ = r.Close()
		if cmd.Process != nil && !f.joined {
			_ = WaitObserved(ctx, cmd)
		}
	})
	started := make(chan error, 1)
	go func() { started <- StartObserved(ctx, cmd) }()
	var initial context.Context
	select {
	case initial = <-s.entered:
	case <-ctx.Done():
		t.Fatal("census never entered", ctx.Err())
	}
	switch mode {
	case "first", "all":
		select {
		case <-initial.Done():
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	case "cancel":
		cancel()
	}
	select {
	case err = <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		// Parent cancellation is deliberately exercised without treating its readiness
		// as evidence that StartObserved has already returned.
		select {
		case err = <-started:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("start did not return")
		}
	}
	return f
}
func (f *initialDiagnosticFixture) finish() error {
	_ = f.stdin.Close()
	err := WaitObserved(f.ctx, f.cmd)
	f.joined = true
	return err
}
func requireInitialDiagnostic(t *testing.T, f *initialDiagnosticFixture, err error) *initialDiagnosticWire {
	t.Helper()
	var observation *ProcessObservationError
	if !errors.As(err, &observation) || !f.observer.evidence.Joined || f.observer.evidence.DrainKnown || !strings.Contains(f.observer.evidence.Reason, "initial_sample_error=1") {
		t.Fatalf("uncertainty outcome changed: err=%v evidence=%+v", err, f.observer.evidence)
	}
	t.Logf("uncertainty preserved: code=%s reason=%s", observation.Reason, f.observer.evidence.Reason)
	d := initialWire(t, f.observer.evidence)
	if d == nil {
		t.Fatalf("missing initial_sample breakdown; uncertainty outcome preserved: %v", err)
	}
	if !reflect.DeepEqual(d, initialWire(t, observation)) {
		t.Fatalf("error/evidence breakdown differ: error=%+v evidence=%+v", initialWire(t, observation), d)
	}
	if !strings.Contains(f.observer.evidence.Reason, "; initial_phase[") {
		t.Fatalf("missing compact suffix: %s", f.observer.evidence.Reason)
	}
	if d.DeadlineAfterNS <= 0 || d.SampleElapsedNS < 0 || d.GoroutineStartLatencyNS == nil || *d.GoroutineStartLatencyNS < 0 || d.CensusEnterNS == nil || *d.CensusEnterNS < 0 || d.RetryCount != nil || d.SnapshotElapsedNS < d.SampleElapsedNS {
		t.Fatalf("invalid phase data: %+v", d)
	}
	return d
}
func TestInitialSampleDiagnosticPending(t *testing.T) {
	f := startInitialDiagnostic(t, "first", &initialDiagnosticObserver{})
	err := f.finish() // gate is still closed: neither caller may join that worker
	d := requireInitialDiagnostic(t, f, err)
	if d.WallToDeadlineNS == nil || *d.WallToDeadlineNS < d.DeadlineAfterNS || d.CensusExitNS != nil || d.ReturnedAfterDeadline != nil {
		t.Fatalf("pending census misreported: %+v", d)
	}
	if !strings.HasPrefix(f.observer.evidence.Reason, "observed process identity/census uncertain; initial_sample_error=1;") {
		t.Fatal(f.observer.evidence.Reason)
	}
}

func TestCensusStallRefusesDrain(t *testing.T) {
	for _, mode := range []string{"first", "all"} {
		t.Run(mode, func(t *testing.T) {
			f := startInitialDiagnosticWith(t, mode, &initialDiagnosticObserver{}, func(p initialDiagnosticProbe) ProcessIdentityProbe {
				p.source.track = true
				return p
			})
			// WaitObserved removes this entry. Retain the actual core trace now,
			// rather than treating a probe-return acknowledgment as a core join.
			value, ok := observedCommands.Load(f.cmd)
			if !ok {
				t.Fatal("missing observed command")
			}
			initial := value.(*observedCommand).initialSample
			finishLate := func() []initialDiagnosticPending {
				f.release()
				f.source.mu.Lock()
				pending := append([]initialDiagnosticPending(nil), f.source.blocked...)
				f.source.mu.Unlock()
				for _, call := range pending {
					// t.Context is already canceled during cleanup after a failed
					// assertion. Await the receipt itself with the existing backstop.
					samplerWait(t, func() bool {
						select {
						case <-call.returned:
							return true
						default:
							return false
						}
					})
					if call.trace != nil {
						// Synchronize the late core write AFTER the probe returned.
						// This orders trace writes, not the following result send.
						samplerWait(t, func() bool { return call.trace.exited.Load() != 0 })
					}
				}
				return pending
			}
			t.Cleanup(func() { finishLate() })
			err := f.finish() // Child joins while the proof calls remain gated.
			var observation *ProcessObservationError
			if !errors.As(err, &observation) || observation.Reason != "PROCESS_DRAIN_UNCONFIRMED" || f.observer.evidence.DrainKnown || !f.observer.evidence.Joined {
				t.Fatalf("census stall reported as a drain: err=%v evidence=%+v", err, f.observer.evidence)
			}
			d := requireInitialDiagnostic(t, f, err)
			if initial == nil || d.CensusExitNS != nil || (mode == "all") != (f.observer.evidence.PostJoinSample != nil) {
				t.Fatalf("stall did not reach the expected proof phases: %+v", f.observer.evidence)
			}
			before, marshalErr := json.Marshal([]any{f.observer.evidence, observation})
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			traced := 0
			foundInitial := false
			for _, call := range finishLate() {
				if call.trace != nil {
					traced++
					foundInitial = foundInitial || call.trace == initial
				}
			}
			want := 1
			if mode == "all" {
				want = 2
			}
			if !foundInitial || traced != want {
				t.Fatalf("core-exit synchronization covered %d proof calls, want %d (initial=%t)", traced, want, foundInitial)
			}
			after, marshalErr := json.Marshal([]any{f.observer.evidence, observation})
			if marshalErr != nil || string(before) != string(after) {
				t.Fatalf("late core writes changed frozen stall evidence: before=%s after=%s err=%v", before, after, marshalErr)
			}
		})
	}
}

func awaitInitialExit(t *testing.T, f *initialDiagnosticFixture) {
	t.Helper()
	value, ok := observedCommands.Load(f.cmd)
	if !ok {
		t.Fatal("tracked command missing")
	}
	trace := value.(*observedCommand).initialSample
	if trace == nil {
		t.Fatal("initial failure trace missing")
	}
	samplerWait(t, func() bool { return trace.exited.Load() != 0 })
}
func TestInitialSampleDiagnosticLateReturn(t *testing.T) {
	f := startInitialDiagnostic(t, "first", &initialDiagnosticObserver{})
	f.release()
	awaitInitialExit(t, f)
	d := requireInitialDiagnostic(t, f, f.finish())
	if d.CensusExitNS == nil || *d.CensusExitNS <= d.DeadlineAfterNS || *d.CensusExitNS < *d.CensusEnterNS || d.ReturnedAfterDeadline == nil || !*d.ReturnedAfterDeadline || d.SnapshotElapsedNS < *d.CensusExitNS {
		t.Fatalf("late return lost: %+v", d)
	}
}
func TestInitialSampleDiagnosticUnavailable(t *testing.T) {
	start := time.Now()
	f := startInitialDiagnostic(t, "all", &initialDiagnosticObserver{})
	d := requireInitialDiagnostic(t, f, f.finish())
	if time.Since(start) > 8*time.Second || d.CensusExitNS != nil || d.ReturnedAfterDeadline != nil || d.WallToDeadlineNS == nil {
		t.Fatalf("unavailable control lost bound/unknown: %+v elapsed=%s", d, time.Since(start))
	}
	t.Logf("unavailable control: elapsed=%s", time.Since(start))
}
func TestInitialSampleDiagnosticPermanentError(t *testing.T) {
	f := startInitialDiagnostic(t, "error", &initialDiagnosticObserver{})
	d := requireInitialDiagnostic(t, f, f.finish())
	if d.CensusExitNS == nil || d.ReturnedAfterDeadline == nil || *d.ReturnedAfterDeadline || d.WallToDeadlineNS != nil {
		t.Fatalf("permanent error invented a deadline: %+v", d)
	}
}
func TestInitialSampleDiagnosticFinalization(t *testing.T) {
	releaseFinished := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseFinished) }) }
	defer release()
	o := &initialDiagnosticObserver{entered: make(chan ProcessEvidence, 1), release: releaseFinished}
	f := startInitialDiagnostic(t, "first", o)
	value, _ := observedCommands.Load(f.cmd)
	trace := value.(*observedCommand).initialSample
	joined := make(chan error, 1)
	go func() { joined <- f.finish() }()
	var frozen ProcessEvidence
	select {
	case frozen = <-o.entered:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	before, err := json.Marshal(frozen)
	if err != nil {
		t.Fatal(err)
	}
	f.release()
	// Synchronize the actual core exit mark, not the probe's earlier return signal.
	samplerWait(t, func() bool { return trace.exited.Load() != 0 })
	release()
	select {
	case err = <-joined:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	d := requireInitialDiagnostic(t, f, err)
	after, _ := json.Marshal(frozen)
	if string(before) != string(after) || d.CensusExitNS != nil || d.ReturnedAfterDeadline != nil {
		t.Fatalf("finalized evidence mutated: before=%s after=%s", before, after)
	}
}
func TestInitialSampleDiagnosticFinishedError(t *testing.T) {
	cause := errors.New("fixture receipt write failure")
	f := startInitialDiagnostic(t, "error", &initialDiagnosticObserver{failure: cause})
	err := f.finish()
	d := requireInitialDiagnostic(t, f, err)
	if !errors.Is(err, cause) {
		t.Fatal("persistence cause lost", err)
	}
	var visit func(error)
	found := 0
	visit = func(err error) {
		if e, ok := err.(*ProcessObservationError); ok {
			found++
			if !reflect.DeepEqual(d, initialWire(t, e)) {
				t.Fatal("persistence/drain diagnostics differ")
			}
		}
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range joined.Unwrap() {
				visit(e)
			}
		}
	}
	visit(err)
	if found != 2 {
		t.Fatalf("observation errors=%d want=2", found)
	}
}
func TestInitialSampleDiagnosticNoFailure(t *testing.T) {
	for _, mode := range []string{"fast", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			f := startInitialDiagnostic(t, mode, &initialDiagnosticObserver{})
			f.release()
			err := f.finish()
			if mode == "fast" && err != nil {
				t.Fatal(err)
			}
			if initialWire(t, f.observer.evidence) != nil || strings.Contains(f.observer.evidence.Reason, "initial_sample_") {
				t.Fatalf("successful/cancelled initial acquired failure: %+v", f.observer.evidence)
			}
		})
	}
}
func TestInitialSampleDiagnosticReasonBudget(t *testing.T) {
	tracked := &observedCommand{}
	tracked.recordSampleFailure("initial_sample", errors.New(strings.Repeat("界\xff\n", 500)))
	legacy := tracked.diagnosticReason("observed process identity/census uncertain", false, nil)
	want := "observed process identity/census uncertain; initial_sample_error=1; initial_sample_error: " + tracked.issues["initial_sample_error"].detail
	if legacy != boundedProcessText(want, processReasonLimit) {
		t.Fatal("nil diagnostic changed legacy text", legacy)
	}
	d := &InitialSampleDiagnostic{DeadlineAfterNS: int64(processCleanupBudget)}
	reason := tracked.diagnosticReason("observed process identity/census uncertain", false, d)
	if len(reason) > 512 || !utf8.ValidString(reason) || strings.ContainsAny(reason, "\n\t") || !strings.Contains(reason, "initial_sample_error=1") || !strings.Contains(reason, "; initial_phase[") {
		t.Fatal("reason budget lost", reason)
	}
	// Put the fixed-vocabulary summary near the bound so optional phase detail
	// must become the short attached marker, without discarding count tokens.
	summary := "observed process identity/census uncertain"
	for i := 0; len(summary) < 450; i++ {
		key := strings.Repeat("x", 12) + string(rune('a'+i))
		tracked.recordIssue(key, "detail")
		summary = tracked.diagnosticReason("observed process identity/census uncertain", false, nil)
		// Count only the mandatory section, not the first-cause details.
		summary = strings.Split(summary, "; initial_sample_error:")[0]
	}
	reason = tracked.diagnosticReason("observed process identity/census uncertain", false, d)
	if len(reason) > 512 || !strings.Contains(reason, "; initial_phase=attached") {
		t.Fatal("missing attached fallback", reason)
	}
	for key := range tracked.issues {
		if !strings.Contains(reason, "; "+key+"=1") {
			t.Fatalf("count %s lost: %s", key, reason)
		}
	}
}
func TestInitialSampleDiagnosticRace(t *testing.T) {
	for range 100 {
		trace := &initialSampleTrace{origin: time.Now(), deadline: int64(time.Second)}
		done := make(chan struct{})
		go func() {
			defer close(done)
			trace.mark(&trace.started)
			trace.mark(&trace.entered)
			trace.mark(&trace.exited)
		}()
		for range 50 {
			d := trace.snapshot()
			if d.CensusExitNS != nil && (d.CensusEnterNS == nil || d.GoroutineStartLatencyNS == nil || *d.CensusEnterNS > *d.CensusExitNS || d.ReturnedAfterDeadline == nil) {
				t.Errorf("incoherent snapshot: %+v", d)
			}
			if _, err := json.Marshal(d); err != nil {
				t.Error(err)
			}
		}
		<-done
	}
}
