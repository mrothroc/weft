//go:build darwin

package procidentity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

type hostDiagnosticProbe struct {
	diagnosed         atomic.Bool
	refuse            bool
	phase             execproc.CensusPhase
	entered           chan context.Context
	release, returned chan struct{}
	leader            execproc.ProcessIdentity
}

func (p *hostDiagnosticProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	p.leader = execproc.ProcessIdentity{PID: pid, Group: pid, Birth: timefmt.Format(time.Unix(1234, 0))}
	return p.leader, nil
}
func (p *hostDiagnosticProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	id := p.leader
	id.Zombie = true
	return []execproc.ProcessIdentity{id}, nil
}
func (p *hostDiagnosticProbe) CensusWithDiagnostics(ctx context.Context, r *execproc.CensusDiagnosticRecorder) ([]execproc.ProcessIdentity, error) {
	if p.diagnosed.Swap(true) {
		return p.Census(ctx)
	}
	defer close(p.returned)
	gate := func(phase execproc.CensusPhase) {
		if p.phase == phase {
			p.entered <- ctx
			<-p.release
		}
	}
	rows, err := darwinCensus(ctx, r, func(context.Context) ([]unix.KinfoProc, error) {
		gate(execproc.CensusAcquisition)
		var ids [3]int32
		for i, pid := range [...]int{p.leader.PID, p.leader.Group, os.Getpid()} {
			if pid <= 0 || pid > math.MaxInt32 {
				return nil, errors.New("fixture PID outside int32 range")
			}
			ids[i] = int32(pid)
		}
		row := unix.KinfoProc{}
		row.Proc.P_pid = ids[0]
		row.Proc.P_starttime.Sec = 1234
		row.Eproc.Pgid = ids[1]
		row.Eproc.Ppid = ids[2]
		return []unix.KinfoProc{row}, nil
	}, func(ctx context.Context, rows []unix.KinfoProc) (*rawCensusSnapshot, error) {
		gate(execproc.CensusDecode)
		return darwinRawSnapshot(ctx, rows, darwinStart, censusExistence)
	}, func(ctx context.Context, s *rawCensusSnapshot) ([]execproc.ProcessIdentity, error) {
		gate(execproc.CensusProjection)
		return s.project(ctx, timefmt.Format)
	})
	if err == nil && p.refuse {
		return nil, errors.New("fixture refuses completed census")
	}
	return rows, err
}

type hostDiagnosticObserver struct{ e execproc.ProcessEvidence }

func (*hostDiagnosticObserver) BeforeStart(context.Context, string) error               { return nil }
func (*hostDiagnosticObserver) Started(context.Context, execproc.ProcessIdentity) error { return nil }
func (o *hostDiagnosticObserver) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	o.e = e
	return nil
}

func TestDarwinCensusDiagnosticPopulation(t *testing.T) {
	for _, phase := range []execproc.CensusPhase{execproc.CensusAcquisition, execproc.CensusDecode, execproc.CensusProjection} {
		t.Run(fmt.Sprint(phase), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			p := &hostDiagnosticProbe{phase: phase, entered: make(chan context.Context, 1), release: make(chan struct{}), returned: make(chan struct{})}
			o := &hostDiagnosticObserver{}
			ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, o), p)
			rd, wr, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rd.Close() }()
			defer func() { _ = wr.Close() }()
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "read finish")
			cmd.Stdin = rd
			execproc.ConfigureCommand(cmd)
			joined := false
			defer func() {
				close(p.release)
				cancel()
				if cmd.Process != nil && !joined {
					_ = execproc.WaitObserved(ctx, cmd)
				}
				select {
				case <-p.returned:
				case <-ctx.Done():
				}
			}()
			started := make(chan error, 1)
			go func() { started <- execproc.StartObserved(ctx, cmd) }()
			var initial context.Context
			select {
			case initial = <-p.entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			<-initial.Done()
			select {
			case err = <-started:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			_ = wr.Close()
			err = execproc.WaitObserved(ctx, cmd)
			joined = true
			var observed *execproc.ProcessObservationError
			if !errors.As(err, &observed) || o.e.InitialSample == nil || o.e.InitialSample.Probe == nil {
				t.Fatalf("missing host phase report: %v", err)
			}
			report := o.e.InitialSample.Probe
			if report.PhaseValid&(1<<(2*phase)) == 0 || report.PhaseValid&(2<<(2*phase)) != 0 {
				t.Fatalf("host phase population missing: %+v", report)
			}
			text := fmt.Sprintf("fixture process: %+v", execproc.Result{Err: err})
			if !strings.Contains(text, []string{",a=", ",dcd=", ",p="}[phase]) || !strings.Contains(text, ",m=na") {
				t.Fatal("gate output lost host phase", text)
			}
			if o.e.DrainKnown || report.MetricsStatus != execproc.CensusMetricsUnavailable || o.e.InitialSample.RetryCount != nil {
				t.Fatal("evidence policy/unknown metrics changed")
			}
		})
	}
}
func TestDarwinCensusDiagnosticCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, plain := (ExecutionProbe{}).Census(ctx)
	_, diagnostic := (ExecutionProbe{}).CensusWithDiagnostics(ctx, nil)
	if !errors.Is(plain, context.Canceled) || !errors.Is(diagnostic, context.Canceled) {
		t.Fatalf("ordinary census changed: %v %v", plain, diagnostic)
	}
}

// Refusing the otherwise successful initial sample retains its native report,
// so this checks the actual adapter rather than only its injected helper.
type refusedNativeDiagnosticProbe struct {
	ExecutionProbe
	outcome chan error
}

func (p refusedNativeDiagnosticProbe) CensusWithDiagnostics(ctx context.Context, r *execproc.CensusDiagnosticRecorder) ([]execproc.ProcessIdentity, error) {
	_, err := p.ExecutionProbe.CensusWithDiagnostics(ctx, r)
	p.outcome <- err
	if err != nil {
		return nil, err
	}
	return nil, errors.New("fixture refuses initial census")
}

func TestDarwinCensusDiagnosticNativeReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	o := &hostDiagnosticObserver{}
	outcome := make(chan error, 1)
	ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, o), refusedNativeDiagnosticProbe{outcome: outcome})
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rd.Close() }()
	defer func() { _ = wr.Close() }()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "read finish")
	cmd.Stdin = rd
	execproc.ConfigureCommand(cmd)
	if err := execproc.StartObserved(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	_ = wr.Close()
	err = execproc.WaitObserved(ctx, cmd)
	var observed *execproc.ProcessObservationError
	if !errors.As(err, &observed) || observed.InitialSample == nil || observed.InitialSample.Probe == nil {
		t.Fatalf("native adapter lost report: %v", err)
	}
	p := observed.InitialSample.Probe
	var nativeErr error
	select {
	case nativeErr = <-outcome:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if p.PhaseValid&3 != 3 || p.Flags&execproc.CensusDiagnosticComplete == 0 || (nativeErr == nil && p.PhaseValid != 1023) {
		t.Fatalf("native adapter did not populate reached bookends: %+v native_error=%v", p, nativeErr)
	}
	if nativeErr != nil {
		// The unchanged ordinary path must still fail closed in a restricted host.
		_, plainErr := (ExecutionProbe{}).Census(ctx)
		if errors.Is(nativeErr, unix.EPERM) && !errors.Is(plainErr, unix.EPERM) {
			t.Fatalf("diagnostic/ordinary list errors differ: %v / %v", nativeErr, plainErr)
		}
		t.Logf("native census unavailable; ordinary census=%v; captured diagnostic=%s", plainErr, fmt.Sprintf("%+v", execproc.Result{Err: err}))
	}
	if o.e.DrainKnown {
		t.Fatal("native failure claimed drain")
	}
	if !strings.Contains(fmt.Sprintf("%+v", execproc.Result{Err: err}), ",m=na") {
		t.Fatal("native receipt missing from captured output")
	}
}

// A controlled successful helper exercises all six optimized bookends even when
// the real host denies full-table inspection.
func TestDarwinCensusDiagnosticCompleteBookends(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	p := &hostDiagnosticProbe{phase: execproc.CensusPhase(255), refuse: true, returned: make(chan struct{})}
	o := &hostDiagnosticObserver{}
	ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, o), p)
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rd.Close() }()
	defer func() { _ = wr.Close() }()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "read finish")
	cmd.Stdin = rd
	execproc.ConfigureCommand(cmd)
	if err := execproc.StartObserved(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	_ = wr.Close()
	err = execproc.WaitObserved(ctx, cmd)
	var observed *execproc.ProcessObservationError
	if !errors.As(err, &observed) || observed.InitialSample == nil || observed.InitialSample.Probe == nil {
		t.Fatalf("missing completed helper report: %v", err)
	}
	report := observed.InitialSample.Probe
	if report.PhaseValid != 63 || report.Flags&execproc.CensusDiagnosticComplete == 0 {
		t.Fatalf("completed helper lost bookends: %+v", report)
	}
	if !strings.Contains(fmt.Sprintf("%+v", execproc.Result{Err: err}), ",m=na") {
		t.Fatal("completed helper report lost from output")
	}
}

func TestDarwinCensusPipelineParity(t *testing.T) {
	for _, site := range []string{"success", "cancel", "list", "decode", "project"} {
		t.Run(site, func(t *testing.T) {
			fault := errors.New("injected phase failure")
			invoke := func(r *execproc.CensusDiagnosticRecorder) ([]execproc.ProcessIdentity, []string, error) {
				ctx := t.Context()
				if site == "cancel" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				var calls []string
				rows, err := darwinCensus(ctx, r, func(context.Context) ([]unix.KinfoProc, error) {
					calls = append(calls, "list")
					if site == "list" {
						return nil, unix.EIO
					}
					return []unix.KinfoProc{*fixtureKinfo(2, darwinEXEC)}, nil
				}, func(ctx context.Context, rows []unix.KinfoProc) (*rawCensusSnapshot, error) {
					calls = append(calls, "decode")
					if site == "decode" {
						return nil, fault
					}
					return darwinProcessSnapshot(ctx, rows)
				}, func(ctx context.Context, s *rawCensusSnapshot) ([]execproc.ProcessIdentity, error) {
					calls = append(calls, "project")
					if site == "project" {
						return nil, fault
					}
					return darwinProcessProjection(ctx, s)
				})
				return rows, calls, err
			}
			plain, plainCalls, plainErr := invoke(nil)
			recorded, recordedCalls, recordedErr := invoke(&execproc.CensusDiagnosticRecorder{})
			if !reflect.DeepEqual(plain, recorded) || !reflect.DeepEqual(plainCalls, recordedCalls) {
				t.Fatalf("recording changed pipeline: %v / %v; %v / %v", plain, recorded, plainCalls, recordedCalls)
			}
			expected := []string{"list", "decode", "project"}
			var want error
			switch site {
			case "cancel":
				expected = nil
				want = context.Canceled
			case "list":
				expected = expected[:1]
				want = unix.EIO
			case "decode":
				expected = expected[:2]
				want = fault
			case "project":
				want = fault
			}
			if !reflect.DeepEqual(plainCalls, expected) || !errors.Is(plainErr, want) || !errors.Is(recordedErr, want) {
				t.Fatalf("pipeline order/error changed: %v; %v / %v", plainCalls, plainErr, recordedErr)
			}
			if execproc.IsCensusSnapshotUnavailable(plainErr) != (site == "list") || execproc.IsCensusSnapshotUnavailable(recordedErr) != (site == "list") {
				t.Fatal("whole-table classification changed")
			}
		})
	}
}

// fetchAttemptDiagnosticProbe exercises the Darwin production census with a
// scripted sysctl seam, then refuses the sample so its initial-sample diagnostic
// is observable through the same evidence path as the native adapter.
type fetchAttemptDiagnosticProbe struct {
	diagnosed *atomic.Bool
	ExecutionProbe
	sysctl   func([]unix.KinfoProc) (uintptr, error)
	returned chan struct{}
}

func (p fetchAttemptDiagnosticProbe) CensusWithDiagnostics(ctx context.Context, r *execproc.CensusDiagnosticRecorder) ([]execproc.ProcessIdentity, error) {
	if p.diagnosed.Swap(true) {
		return p.Census(ctx)
	}
	defer close(p.returned)
	rows, err := darwinCensus(ctx, r, func(ctx context.Context) ([]unix.KinfoProc, error) {
		return fetchDarwinProcessList(ctx, p.sysctl, r)
	}, darwinProcessSnapshot, darwinProcessProjection)
	if err != nil {
		return nil, err
	}
	return rows, errors.New("fixture refuses completed census")
}

// runFetchAttemptDiagnostic freezes the initial-sample report while an optional
// sysctl call is blocked. release joins the census after callers inspect it.
func runFetchAttemptDiagnostic(t *testing.T, blocked bool, sysctl func([]unix.KinfoProc, func()) (uintptr, error)) (*execproc.InitialSampleDiagnostic, func(), error) {
	t.Helper()
	// Cleanup must release and join the census before cancelling its context.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 8*time.Second)
	t.Cleanup(cancel)
	entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(func() {
		unblock()
		select {
		case <-returned:
		case <-ctx.Done():
			t.Error("fetch did not return after release")
		}
	})
	p := fetchAttemptDiagnosticProbe{diagnosed: &atomic.Bool{}, returned: returned, sysctl: func(buf []unix.KinfoProc) (uintptr, error) {
		return sysctl(buf, func() { close(entered); <-release })
	}}
	o := &hostDiagnosticObserver{}
	ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, o), p)
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rd.Close(); _ = wr.Close() })
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "read finish")
	cmd.Stdin = rd
	execproc.ConfigureCommand(cmd)
	started := make(chan error, 1)
	go func() { started <- execproc.StartObserved(ctx, cmd) }()
	if blocked {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_ = wr.Close()
	err = execproc.WaitObserved(ctx, cmd)
	var observed *execproc.ProcessObservationError
	if !errors.As(err, &observed) || observed.InitialSample == nil {
		t.Fatalf("missing initial sample report: %v", err)
	}
	return observed.InitialSample, func() {
		unblock()
		select {
		case <-returned:
		case <-ctx.Done():
			t.Fatal("fetch did not return after release")
		}
	}, err
}

func TestDarwinCensusDiagnosticFetchAttempts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		retry     uint64
		suffix    string
		failFirst bool
		blocked   bool
	}{
		{"retry_after_enomem", 1, ",r=1", true, false},
		{"clean_fetch", 0, ",r=0", false, false},
		{"blocked_second_size_query", 1, ",r=1", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetches, sizes := 0, 0
			d, _, err := runFetchAttemptDiagnostic(t, tc.blocked, func(buf []unix.KinfoProc, block func()) (uintptr, error) {
				if buf == nil {
					sizes++
					if tc.blocked && sizes == 2 {
						block()
					}
					return unix.SizeofKinfoProc, nil
				}
				fetches++
				if tc.failFirst && fetches == 1 {
					return 0, unix.ENOMEM
				}
				return unix.SizeofKinfoProc, nil
			})
			if d.RetryCount == nil || *d.RetryCount != tc.retry {
				t.Fatalf("retry_count=%v want=%d", d.RetryCount, tc.retry)
			}
			text := fmt.Sprintf("fixture process: %+v", execproc.Result{Err: err})
			if !strings.Contains(text, tc.suffix) {
				t.Fatalf("suffix %q missing: %s", tc.suffix, text)
			}
		})
	}
}

func TestDarwinCensusDiagnosticAcquisitionSubspans(t *testing.T) {
	for _, tc := range []struct {
		name      string
		retry     uint64
		suffix    string
		failFirst bool
		blocked   bool
		blockRead bool
	}{
		{"query", 0, ",r=0", false, true, false},
		{"read", 0, ",r=0", false, true, true},
		{"retry_query", 1, ",r=1", true, true, false},
		{"retry_read", 1, ",r=1", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetches, sizes := 0, 0
			if tc.retry > math.MaxInt-1 {
				t.Fatal("retry count overflows size-query attempt")
				return
			}
			retry := int(tc.retry)
			d, release, err := runFetchAttemptDiagnostic(t, tc.blocked, func(buf []unix.KinfoProc, block func()) (uintptr, error) {
				if buf == nil {
					sizes++
					if !tc.blockRead && sizes == 1+retry {
						block()
					}
					return unix.SizeofKinfoProc, nil
				}
				fetches++
				if tc.failFirst && fetches == 1 {
					return 0, unix.ENOMEM
				}
				if tc.blockRead {
					block()
				}
				return unix.SizeofKinfoProc, nil
			})
			if d.Probe == nil || len(d.Probe.Spans) != 5 {
				t.Fatalf("missing acquisition query/read spans: %+v", d.Probe)
			}
			// Appended domain-neutral phases: query=3, read=4.
			queryBits := (d.Probe.PhaseValid >> 6) & 3
			readBits := (d.Probe.PhaseValid >> 8) & 3
			wantQuery, wantRead := uint16(1), uint16(0)
			if tc.blockRead {
				wantQuery, wantRead = 3, 1
			}
			if uint16(queryBits) != wantQuery || uint16(readBits) != wantRead {
				t.Fatalf("query=%d read=%d want=%d/%d", queryBits, readBits, wantQuery, wantRead)
			}
			before, marshalErr := json.Marshal(d)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			textBefore := fmt.Sprintf("fixture process: %+v", execproc.Result{Err: err})
			for _, marker := range []string{",q=", ",rd="} {
				if !strings.Contains(textBefore, marker) {
					t.Fatalf("missing %s: %s", marker, textBefore)
				}
			}
			// Release the syscall only after the report has frozen.
			release()
			after, _ := json.Marshal(d)
			if string(before) != string(after) || textBefore != fmt.Sprintf("fixture process: %+v", execproc.Result{Err: err}) {
				t.Fatal("late syscall changed frozen JSON/suffix")
			}
			if d.RetryCount == nil || *d.RetryCount != tc.retry {
				t.Fatalf("retry_count=%v want=%d", d.RetryCount, tc.retry)
			}
			text := fmt.Sprintf("fixture process: %+v", execproc.Result{Err: err})
			if !strings.Contains(text, tc.suffix) {
				t.Fatalf("suffix %q missing: %s", tc.suffix, text)
			}
		})
	}
}
