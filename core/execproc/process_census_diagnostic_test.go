//go:build darwin || linux

package execproc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"
)

type phaseDiagnosticProbe struct {
	initialDiagnosticProbe
	phase CensusPhase
}

func (p phaseDiagnosticProbe) CensusWithDiagnostics(ctx context.Context, r *CensusDiagnosticRecorder) ([]ProcessIdentity, error) {
	trace, _ := ctx.Value(initialSampleKey{}).(*initialSampleTrace)
	if trace == nil || trace.probe != r {
		panic("recorder was not attached before worker launch")
	}
	r.Begin(p.phase)
	rows, err := p.Census(ctx)
	r.End(p.phase)
	return rows, err
}
func phaseFixture(t *testing.T, phase CensusPhase) *initialDiagnosticFixture {
	return startInitialDiagnosticWith(t, "first", &initialDiagnosticObserver{}, func(p initialDiagnosticProbe) ProcessIdentityProbe { return phaseDiagnosticProbe{p, phase} })
}
func fixtureTrace(t *testing.T, f *initialDiagnosticFixture) *initialSampleTrace {
	t.Helper()
	value, ok := observedCommands.Load(f.cmd)
	if !ok {
		t.Fatal("missing tracked command")
	}
	return value.(*observedCommand).initialSample
}
func assertPhaseReceipt(t *testing.T, e ProcessEvidence, err error, phase CensusPhase, complete bool) {
	t.Helper()
	var observation *ProcessObservationError
	if !errors.As(err, &observation) || e.DrainKnown || !e.Joined {
		t.Fatalf("uncertainty changed: %+v %v", e, err)
	}
	if e.InitialSample == nil || e.InitialSample.Probe == nil {
		t.Fatal("missing coarse phase report")
	}
	d := e.InitialSample
	p := d.Probe
	if !reflect.DeepEqual(d, observation.InitialSample) {
		t.Fatal("typed error/evidence differ")
	}
	if d.RetryCount != nil || p.MetricsStatus != CensusMetricsUnavailable {
		t.Fatalf("unknown data invented: %+v", d)
	}
	if (p.Flags&CensusDiagnosticComplete != 0) != complete {
		t.Fatalf("completion=%v report=%+v", complete, p)
	}
	bit := uint16(1 << (2 * phase))
	if p.PhaseValid&bit == 0 || (p.PhaseValid&(bit<<1) != 0) != complete {
		t.Fatalf("missing phase bookend: %+v", p)
	}
	text := fmt.Sprintf("fixture process: %+v", Result{Err: err})
	if !strings.Contains(text, "initial_phase[") || !strings.Contains(text, []string{",a=", ",dcd=", ",p=", ",q=", ",rd="}[phase]) || !strings.Contains(text, ",m=na") {
		t.Fatalf("captured Result lost phase evidence: %s", text)
	}
	if strings.Contains(text, "metrics=0") || strings.Contains(text, "m=0") {
		t.Fatal("unavailable metrics shown as zero")
	}
	if len(e.Reason) > 512 || !utf8.ValidString(e.Reason) {
		t.Fatal("reason budget violated", e.Reason)
	}
}
func TestCensusDiagnosticPendingFrozen(t *testing.T) {
	for _, phase := range []CensusPhase{CensusAcquisition, CensusDecode, CensusProjection, CensusAcquisitionQuery, CensusAcquisitionRead} {
		t.Run(fmt.Sprint(phase), func(t *testing.T) {
			f := phaseFixture(t, phase)
			trace := fixtureTrace(t, f)
			err := f.finish()
			assertPhaseReceipt(t, f.observer.evidence, err, phase, false)
			before, _ := json.Marshal(f.observer.evidence)
			text := fmt.Sprintf("%+v", Result{Err: err})
			receipt := filepath.Join(t.TempDir(), "receipt.json")
			if e := os.WriteFile(receipt, before, 0600); e != nil {
				t.Fatal(e)
			}
			if e := os.RemoveAll(filepath.Dir(receipt)); e != nil {
				t.Fatal(e)
			}
			f.release()
			samplerWait(t, func() bool { return trace.exited.Load() != 0 && trace.probe.complete.Load() })
			after, _ := json.Marshal(f.observer.evidence)
			if string(before) != string(after) || text != fmt.Sprintf("%+v", Result{Err: err}) {
				t.Fatal("late worker changed frozen receipt/output")
			}
		})
	}
}
func TestCensusDiagnosticLateCompleted(t *testing.T) {
	f := phaseFixture(t, CensusAcquisition)
	trace := fixtureTrace(t, f)
	f.release()
	samplerWait(t, func() bool { return trace.exited.Load() != 0 && trace.probe.complete.Load() })
	err := f.finish()
	assertPhaseReceipt(t, f.observer.evidence, err, CensusAcquisition, true)
	if f.observer.evidence.InitialSample.CensusExitNS == nil || !*f.observer.evidence.InitialSample.ReturnedAfterDeadline {
		t.Fatal("late return lost")
	}
}
func TestCensusDiagnosticRunOutput(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	s := &initialDiagnosticSource{gate: make(chan struct{}), entered: make(chan context.Context, 1), mode: "first"}
	defer close(s.gate)
	p := phaseDiagnosticProbe{initialDiagnosticProbe{s, NewProcessCensusSampler(s)}, CensusAcquisition}
	o := &initialDiagnosticObserver{}
	ctx = WithProcessIdentityProbe(WithProcessObserver(ctx, o), p)
	done := make(chan Result, 1)
	go func() { done <- Run(ctx, Spec{Binary: "/bin/sh", Args: []string{"-c", "exit 0"}}) }()
	select {
	case <-s.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case result := <-done:
		assertPhaseReceipt(t, o.evidence, result.Err, CensusAcquisition, false)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
func TestCensusDiagnosticCheckpointInterleaving(t *testing.T) {
	for _, phase := range []CensusPhase{CensusAcquisition, CensusDecode, CensusProjection, CensusAcquisitionQuery, CensusAcquisitionRead} {
		t.Run(fmt.Sprint(phase), func(t *testing.T) {
			r := &CensusDiagnosticRecorder{}
			r.recordAt(phase, false, 10)
			trace := &initialSampleTrace{probe: r}
			trace.entered.Store(2)
			now := int64(100)
			paused := false
			d := trace.snapshotUsing(func() int64 { return now }, func(slot *atomic.Int64) int64 {
				value := slot.Load()
				if slot == &r.slots[phase][1] && !paused {
					paused = true
					r.recordAt(phase, true, 110)
					r.complete.Store(true)
					trace.exited.Store(121)
					now = 10000
				}
				return value
			})
			if d.SnapshotElapsedNS != 100 || d.Probe.Flags&CensusDiagnosticComplete != 0 || d.Probe.PhaseValid&(2<<(2*phase)) != 0 {
				t.Fatalf("finalizer delay charged/upgraded report: %+v %+v", d, d.Probe)
			}
			duration, ok, pending := d.Probe.duration(phase, d.SnapshotElapsedNS)
			if !ok || !pending || duration != 90 {
				t.Fatalf("finalizer delay charged to phase: %d %v %v", duration, ok, pending)
			}
			if !strings.Contains(d.compact(), "us+") {
				t.Fatal("exit-unobserved marker missing", d.compact())
			}
		})
	}
}
func TestCensusDiagnosticPublicationOrder(t *testing.T) {
	for _, where := range []string{"outer", "completion", "complete_before_outer", "outer_done"} {
		t.Run(where, func(t *testing.T) {
			r := &CensusDiagnosticRecorder{}
			r.recordAt(CensusAcquisition, false, 10)
			trace := &initialSampleTrace{probe: r}
			trace.entered.Store(2)
			if where == "complete_before_outer" || where == "outer_done" {
				r.recordAt(CensusAcquisition, true, 20)
				r.complete.Store(true)
			}
			if where == "outer_done" {
				trace.exited.Store(31)
			}
			d := trace.snapshotUsing(func() int64 {
				if where == "completion" {
					r.recordAt(CensusAcquisition, true, 20)
					r.complete.Store(true)
					trace.exited.Store(31)
				}
				return 100
			}, func(slot *atomic.Int64) int64 {
				value := slot.Load()
				if slot == &trace.exited && where == "outer" {
					r.recordAt(CensusAcquisition, true, 20)
					r.complete.Store(true)
					trace.exited.Store(31)
				}
				return value
			})
			want := where != "completion"
			if (d.Probe.Flags&CensusDiagnosticComplete != 0) != want {
				t.Fatalf("completion reloaded: %+v", d.Probe)
			}
			if where != "outer_done" && d.CensusExitNS != nil {
				t.Fatal("outer exit reloaded")
			}
		})
	}
}
func TestCensusDiagnosticCutoffClockAndSize(t *testing.T) {
	if unsafe.Sizeof(CensusDiagnosticRecorder{}) > 128 {
		t.Fatal("recorder grew beyond its fixed budget")
	}
	if unsafe.Sizeof(CensusDiagnostic{}) != 96 {
		t.Fatal("report grew")
	}
	for _, tc := range []struct {
		name                string
		entry, exit, cutoff int64
		valid               uint16
		bad                 bool
	}{
		{"future_entry", 110, 120, 100, 0, false}, {"future_exit", 10, 110, 100, 1, false}, {"equal", 10, 10, 100, 3, false},
		{"backward", 20, 10, 100, 0, true}, {"negative", -1, 10, 100, 0, true}, {"overflow", math.MaxInt64, math.MaxInt64, math.MaxInt64, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &CensusDiagnosticRecorder{}
			r.recordAt(CensusAcquisition, false, tc.entry)
			r.recordAt(CensusAcquisition, true, tc.exit)
			trace := &initialSampleTrace{probe: r}
			d := trace.snapshotUsing(func() int64 { return tc.cutoff }, (*atomic.Int64).Load)
			if d.Probe.PhaseValid != tc.valid || (d.Probe.Flags&CensusDiagnosticClockInvalid != 0) != tc.bad {
				t.Fatalf("bad cutoff/clock report: %+v", d.Probe)
			}
		})
	}
	origin := time.Now()
	wallJump := origin.AddDate(1, 0, 0)
	r := newCensusDiagnosticRecorder(origin)
	r.Begin(CensusAcquisition)
	r.End(CensusAcquisition)
	if time.Since(origin) >= wallJump.Sub(origin) {
		t.Fatal("wall clock fixture invalid")
	}
	if r.flags.Load() != 0 {
		t.Fatal("monotonic clock corrupted")
	}
}
func TestCensusDiagnosticReasonFallback(t *testing.T) {
	r := &CensusDiagnosticRecorder{}
	r.recordAt(CensusAcquisition, false, 10)
	d := (&initialSampleTrace{probe: r}).snapshotUsing(func() int64 { return 100 }, (*atomic.Int64).Load)
	tracked := &observedCommand{}
	tracked.recordSampleFailure("initial_sample", errors.New(strings.Repeat("界\xff\n", 500)))
	reason := tracked.diagnosticReason("observed process identity/census uncertain", false, d)
	if !strings.Contains(reason, ",a=0us+") || !strings.Contains(reason, ",m=na") || len(reason) > 512 {
		t.Fatal("lost full phase suffix", reason)
	}
	for i := 0; i < 18; i++ {
		tracked.recordIssue(fmt.Sprintf("fixture_issue_%02d", i), "detail")
	}
	reason = tracked.diagnosticReason("observed process identity/census uncertain", false, d)
	if !strings.Contains(reason, "; initial_phase[q=-,rd=-,s=a?]") || len(reason) > 512 || !utf8.ValidString(reason) {
		t.Fatal("lost phase-bearing fallback", reason)
	}
	err := &ProcessObservationError{InitialSample: d, Err: errors.New(reason)}
	if !strings.Contains(fmt.Sprintf("%+v", Result{Err: err}), "initial_phase[q=-,rd=-,s=a?]") {
		t.Fatal("Result lost fallback")
	}
}

func TestInitialSampleDiagnosticRetryCount(t *testing.T) {
	t.Run("recorded", func(t *testing.T) {
		r := &CensusDiagnosticRecorder{}
		r.recordAt(CensusAcquisition, false, 10)
		r.RecordFetchAttempts(2)
		d := (&initialSampleTrace{probe: r}).snapshotUsing(func() int64 { return 100 }, (*atomic.Int64).Load)
		r.RecordFetchAttempts(3) // Later progress must not change the frozen count.
		if d.RetryCount == nil || *d.RetryCount != 1 {
			t.Fatalf("retry_count = %v, want 1", d.RetryCount)
		}
		if !strings.Contains(d.compact(), "r=1") {
			t.Fatalf("compact retry marker missing: %s", d.compact())
		}
	})
	t.Run("unrecorded", func(t *testing.T) {
		r := &CensusDiagnosticRecorder{}
		r.recordAt(CensusAcquisition, false, 10)
		d := (&initialSampleTrace{probe: r}).snapshotUsing(func() int64 { return 100 }, (*atomic.Int64).Load)
		if d.RetryCount != nil {
			t.Fatalf("retry_count = %v, want nil", *d.RetryCount)
		}
		if !strings.Contains(d.compact(), "r=unknown") {
			t.Fatalf("compact unknown marker missing: %s", d.compact())
		}
	})
}

// This checks direct reader dependencies in diagnostic orchestration, not every
// runtime operation that a host probe or the Go scheduler may perform.
func TestCensusDiagnosticNoRuntimeReaders(t *testing.T) {
	for _, path := range []string{"process_initial_sample.go", "process_census_diagnostic.go", "process_observer.go"} {
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range f.Imports {
			if im.Path.Value == `"runtime/metrics"` {
				t.Errorf("blocking metrics dependency in %s", path)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "ReadMemStats" {
				t.Errorf("replacement metrics reader in %s", path)
			}
			return true
		})
	}
}

func TestCensusDiagnosticAcquisitionResetInterleaving(t *testing.T) {
	for _, overlap := range []bool{false, true} {
		t.Run(fmt.Sprint(overlap), func(t *testing.T) {
			r := &CensusDiagnosticRecorder{}
			r.RecordFetchAttempts(1)
			r.recordAt(CensusAcquisitionQuery, false, 10)
			r.recordAt(CensusAcquisitionQuery, true, 20)
			r.recordAt(CensusAcquisitionRead, false, 30)
			r.recordAt(CensusAcquisitionRead, true, 40)
			changed := false
			raw := r.readSlots(func(slot *atomic.Int64) int64 {
				value := slot.Load()
				if overlap && !changed {
					changed = true
					r.RecordFetchAttempts(2)
					r.recordAt(CensusAcquisitionQuery, false, 50)
				}
				return value
			})
			d := r.snapshotAt(false, 0, 100, raw)
			if overlap {
				if d.PhaseValid != 0 {
					t.Fatalf("mixed attempts: %+v", d)
				}
			} else if d.PhaseValid != 15<<(2*CensusAcquisitionQuery) {
				t.Fatalf("lost complete sub-spans: %+v", d)
			}
		})
	}
	var r *CensusDiagnosticRecorder
	r.RecordFetchAttempts(1)
	r.Begin(CensusAcquisitionQuery)
	r.End(CensusAcquisitionQuery)
	r.Begin(CensusAcquisitionRead)
	r.End(CensusAcquisitionRead)
}

func TestCensusDiagnosticAcquisitionSuffixBudget(t *testing.T) {
	r := &CensusDiagnosticRecorder{}
	r.RecordFetchAttempts(1)
	r.recordAt(CensusAcquisition, false, 0)
	r.recordAt(CensusAcquisitionQuery, false, 10)
	r.recordAt(CensusAcquisitionQuery, true, 20)
	r.recordAt(CensusAcquisitionRead, false, 30)
	d := (&initialSampleTrace{probe: r}).snapshotUsing(func() int64 { return 100 }, (*atomic.Int64).Load)
	tracked := &observedCommand{}
	for i := 0; i < 2; i++ {
		reason := tracked.diagnosticReason("observed process identity/census uncertain", false, d)
		queryMarker := ",q=0us"
		if i == 1 {
			queryMarker = "[q=0us"
		}
		for _, marker := range []string{queryMarker, ",rd=0us+"} {
			if !strings.Contains(reason, marker) {
				t.Fatalf("lost sub-span %s: %s", marker, reason)
			}
		}
		if len(reason) > 512 || !utf8.ValidString(reason) {
			t.Fatal("reason budget violated", reason)
		}
		if i == 1 && !strings.Contains(reason, "; initial_phase[q=0us,rd=0us+,s=rd?]") {
			t.Fatal("did not exercise fallback", reason)
		}
		for j := 0; j < 18; j++ {
			tracked.recordIssue(fmt.Sprintf("fixture_issue_%02d", j), "detail")
		}
	}
}
