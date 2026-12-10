//go:build darwin

package procidentity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
)

// Opt in for counted kernel stress; ordinary and short test runs stay bounded.
func TestExecutionCaptureFastExitStress(t *testing.T) {
	if testing.Short() || os.Getenv("WEFT_PROCESS_STRESS") != "1" {
		t.Skip("set WEFT_PROCESS_STRESS=1 for bounded fast-exit capture stress")
	}
	const workers = 4
	runs := recoveryTrialCount(t, "WEFT_PROCESS_CAPTURE_RUNS", 100, 10000)
	if runs%workers != 0 {
		t.Fatal("capture run count must be divisible by four")
	}
	perWorker := runs / workers
	if perWorker == 0 {
		t.Fatal("capture run count must be at least four")
	}
	var started, failures, eioReads, eioFailures atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range perWorker {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "/usr/bin/true & /usr/bin/true & wait")
				execproc.ConfigureCommand(cmd)
				if err := cmd.Start(); err != nil {
					cancel()
					t.Errorf("start: %v", err)
					continue
				}
				started.Add(1)
				reader := systemDarwinReader()
				readArgs := reader.args
				reader.args = func(pid int) ([]byte, error) {
					args, err := readArgs(pid)
					if errors.Is(err, unix.EIO) {
						eioReads.Add(1)
					}
					return args, err
				}
				_, err := executionCaptureDarwin(ctx, cmd.Process.Pid, reader, watchDarwinProcess)
				if err != nil {
					failures.Add(1)
					if errors.Is(err, unix.EIO) {
						eioFailures.Add(1)
					}
					t.Logf("capture failure: %v", err)
				}
				if err := cmd.Wait(); err != nil {
					t.Errorf("wait: %v", err)
				}
				cancel()
			}
		}()
	}
	wg.Wait()
	t.Logf("natural: starts=%d captures_failed=%d args_EIO_reads=%d EIO_capture_failures=%d workers=%d descendants_per_leader=2", started.Load(), failures.Load(), eioReads.Load(), eioFailures.Load(), workers)
	if failures.Load() != 0 {
		t.Errorf("natural capture failures=%d/%d", failures.Load(), started.Load())
	}
}

func recoveryTrialCount(t *testing.T, key string, fallback, limit int) int {
	t.Helper()
	if value := os.Getenv(key); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > limit {
			t.Fatalf("%s must be between 1 and %d", key, limit)
		}
		return n
	}
	return fallback
}

func TestCaptureDarwinTransientEIORecovery(t *testing.T) {
	for trial := range recoveryTrialCount(t, "WEFT_PROCESS_REPRO_RUNS", 1, 100) {
		t.Run(fmt.Sprint(trial), testCaptureDarwinTransientEIORecovery)
	}
}

func TestObservedCaptureTransientEIORecovery(t *testing.T) {
	if testing.Short() {
		t.Skip("observed owned-child integration")
	}
	for trial := range recoveryTrialCount(t, "WEFT_PROCESS_REPRO_RUNS", 1, 100) {
		t.Run(fmt.Sprint(trial), func(t *testing.T) {
			cmd, ready, release := captureCommand(t, false)
			observer := &captureObserver{}
			reads := 0
			probe := captureProbe{census: (ExecutionProbe{}).Census, capture: func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
				if _, err := ready.ReadString('\n'); err != nil {
					return execproc.ProcessIdentity{}, err
				}
				reader := systemDarwinReader()
				read := reader.args
				reader.args = func(pid int) ([]byte, error) {
					reads++
					if reads == 1 {
						return nil, unix.EIO
					}
					return read(pid)
				}
				return executionCaptureDarwin(ctx, pid, reader, watchDarwinProcess)
			}}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, observer), probe)
			if err := execproc.StartObserved(ctx, cmd); err != nil {
				t.Fatal(err)
			}
			_ = release.Close()
			if err := execproc.WaitObserved(ctx, cmd); err != nil || !observer.finished.DrainKnown || reads < 2 {
				t.Fatalf("owned argv recovery failed: reads=%d err=%v evidence=%+v", reads, err, observer.finished)
			}
		})
	}
}

func TestObservedUnverifiableRowStaysUncertainAfterSuccessfulCensus(t *testing.T) {
	cmd, ready, release := captureCommand(t, false)
	observer := &captureObserver{}
	var calls atomic.Int64
	probe := captureProbe{capture: func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
		if _, err := ready.ReadString('\n'); err != nil {
			return execproc.ProcessIdentity{}, err
		}
		return (ExecutionProbe{}).Capture(ctx, pid)
	}, census: func(ctx context.Context) ([]execproc.ProcessIdentity, error) {
		if calls.Add(1) == 1 {
			scope, _ := execproc.CensusScopeFromContext(ctx)
			pid, group := scope.Leader.PID, scope.Leader.Group
			if pid <= 1 || pid > 1<<31-1 || group <= 1 || group > 1<<31-1 {
				return nil, errors.New("unsafe fixture identity")
			}
			row := *fixtureKinfo(darwinSIDL, 0)
			row.Proc.P_pid = int32(pid)
			row.Eproc.Pgid = int32(group)
			return darwinCensusRows(ctx, []unix.KinfoProc{row}, func(int, *unix.KinfoProc) (time.Time, error) { return time.Time{}, unix.EIO }, func(int) error { return nil })
		}
		return (ExecutionProbe{}).Census(ctx)
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, observer), probe)
	if err := execproc.StartObserved(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	_ = release.Close()
	if err := execproc.WaitObserved(ctx, cmd); err == nil || observer.finished.DrainKnown || !strings.Contains(observer.finished.Reason, "initial_sample_error=1") || calls.Load() < 2 {
		t.Fatalf("later census erased known unreadable identity: err=%v evidence=%+v", err, observer.finished)
	}
}

func testCaptureDarwinTransientEIORecovery(t *testing.T) {
	kp := fixtureKinfo(2, darwinEXEC)
	kp.Eproc.Ucred.Uid = 501
	reader := fixtureReader(kp)
	reads := 0
	reader.args = func(int) ([]byte, error) {
		reads++
		if reads == 1 {
			return nil, unix.EIO
		}
		return []byte("\x01\x00\x00\x00/bin/child\x00"), nil
	}
	events := &fixtureEvents{wait: func(context.Context, bool) error { return nil }}
	id, err := captureDarwin(t.Context(), 42, reader, func(int) (darwinEvents, error) { return events, nil })
	if err != nil || id.Exe != "/bin/child" {
		t.Fatalf("injected first-read EIO followed by coherent readable args must recover: reads=%d err=%v", reads, err)
	}
}

func TestObservedCensusOutageRecovery(t *testing.T) {
	if testing.Short() {
		t.Skip("observed child-churn integration")
	}
	for trial := range recoveryTrialCount(t, "WEFT_PROCESS_REPRO_RUNS", 1, 100) {
		t.Run(fmt.Sprint(trial), testObservedCensusOutageRecovery)
	}
}

func testObservedCensusOutageRecovery(t *testing.T) {
	for _, failAt := range []int64{0, 1, 2} {
		t.Run(fmt.Sprintf("sample_%d", failAt), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd, ready, release := captureCommand(t, false)
			// At most two children at once, 40 total. The final read keeps the
			// leader alive until the periodic fault has definitely been observed.
			script := "printf 'ready\\n' >&3; IFS= read -r start <&4; i=0; while [ $i -lt 20 ]; do /usr/bin/true & /usr/bin/true & wait; i=$((i+1)); done; printf 'churned\\n' >&3; IFS= read -r finish <&4; exit 0"
			cmd.Args = []string{"/bin/sh", "-c", script}
			observer := &captureObserver{}
			var calls, successful, lastObstructions, naturalErrors atomic.Int64
			fault := make(chan struct{})
			probe := captureProbe{capture: func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
				if _, err := ready.ReadString('\n'); err != nil {
					return execproc.ProcessIdentity{}, err
				}
				return (ExecutionProbe{}).Capture(ctx, pid)
			}, census: func(ctx context.Context) ([]execproc.ProcessIdentity, error) {
				if calls.Add(1) == failAt {
					close(fault)
					// Drive the production whole-table error boundary so a future
					// classification is exercised rather than forged by this test.
					return darwinCensus(ctx, nil, func(context.Context) ([]unix.KinfoProc, error) {
						return nil, unix.EIO
					}, darwinProcessSnapshot, darwinProcessProjection)
				}
				rows, err := (ExecutionProbe{}).Census(ctx)
				if err != nil && ctx.Err() == nil {
					naturalErrors.Add(1)
					t.Logf("natural census failure: injection=%d sample=%d cause=%v", failAt, calls.Load(), err)
				}
				if err == nil {
					successful.Add(1)
					scope, _ := execproc.CensusScopeFromContext(ctx)
					var obstructions int64
					for _, row := range rows {
						if row.Zombie {
							continue
						}
						owned := row.Group == scope.Leader.Group
						for _, retained := range scope.Owned {
							owned = owned || (retained.PID == row.PID && retained.Birth == row.Birth)
						}
						if owned {
							obstructions++
						}
					}
					lastObstructions.Store(obstructions)
				}
				return rows, err
			}}
			ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, observer), probe)
			if err := execproc.StartObserved(ctx, cmd); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					if err := killOwnedTestGroup(cmd.Process.Pid); err != nil {
						t.Errorf("fixture group cleanup: %v", err)
					}
					cancel()
					_ = execproc.WaitObserved(ctx, cmd)
				}
			}()
			_, _ = release.WriteString("start\n")
			if failAt != 0 {
				select {
				case <-fault:
				case <-ctx.Done():
					t.Fatal("fault not sampled")
				}
			}
			if _, err := ready.ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			_ = release.Close()
			err := execproc.WaitObserved(ctx, cmd)
			t.Logf("census: failAt=%d calls=%d successful=%d natural_errors=%d last_obstructions=%d wait=%v joined=%v drain=%v owned=%d reason=%q", failAt, calls.Load(), successful.Load(), naturalErrors.Load(), lastObstructions.Load(), err, observer.finished.Joined, observer.finished.DrainKnown, len(observer.finished.Owned), observer.finished.Reason)
			if err != nil || !observer.finished.DrainKnown {
				t.Fatalf("completed churn plus later successful census still refused")
			}
			if failAt != 0 {
				site := "initial_sample_unavailable=1"
				if failAt == 2 {
					site = "periodic_sample_unavailable=1"
				}
				if !strings.Contains(observer.finished.Reason, "process census recovered; outages=1") || !strings.Contains(observer.finished.Reason, site) {
					t.Fatalf("recovery provenance missing: %q", observer.finished.Reason)
				}
			}
		})
	}
}
