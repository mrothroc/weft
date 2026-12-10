package e2eutil

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

func lifecycleTree() *OwnedProcessTree {
	return &OwnedProcessTree{root: 10, identities: map[int]runtimeregistry.Entry{}, groups: map[int]bool{}, record: func(int) {}, unrecord: func(int) {}}
}

func testOwnedCaptureLifecycle(t *testing.T) {
	t.Run("launch-observation-args-unavailable", func(t *testing.T) {
		for _, arm := range []string{"resolved", "pending", "exhausted", "independent-error"} {
			t.Run(arm, func(t *testing.T) {
				tree := lifecycleTree()
				started := time.Unix(1_700_000_000, 0)
				pending := &procidentity.ProcessStateError{PID: 12, Kind: procidentity.ErrProcessArgsUnavailable, Identity: procidentity.Identity{StartedAt: started}, Cause: errors.New("argv unavailable")}
				exhausted := &procidentity.ReadError{PID: 12, Op: "capture arguments unavailable", Err: pending}
				independent := errors.New("independent capture failure")
				tree.capture = func(_ context.Context, pid int) (procidentity.Identity, error) {
					if pid == 10 || arm == "resolved" {
						return procidentity.Identity{StartedAt: started, Exe: "/ready"}, nil
					}
					switch arm {
					case "pending":
						return procidentity.Identity{}, pending
					case "exhausted":
						return procidentity.Identity{}, exhausted
					default:
						return procidentity.Identity{}, errors.Join(pending, independent)
					}
				}
				tree.readTable = func() (map[int]processInfo, error) {
					return map[int]processInfo{10: {ppid: 1, pgid: 10, state: "S"}, 12: {ppid: 10, pgid: 10, state: "S"}}, nil
				}
				done := make(chan struct{})
				close(done)
				waits, recoveries := 0, 0
				_, err := runObservedLaunch(t.Context(), func(func()) {}, func() (int, <-chan struct{}, func() error, error) {
					return 10, done, func() error { waits++; return nil }, nil
				}, func(int) (*OwnedProcessTree, error) { return tree, nil }, func(int) {}, func(*OwnedProcessTree) error { recoveries++; return nil })
				if waits != 1 {
					t.Fatalf("launcher acknowledgement count=%d", waits)
				}
				if arm == "resolved" {
					if err != nil || recoveries != 0 || tree.identities[12].Exe != "/ready" {
						t.Fatalf("resolved unavailable capture aborted launch: %v", err)
					}
				} else {
					if !errors.Is(err, procidentity.ErrProcessArgsUnavailable) || recoveries != 1 {
						t.Fatalf("unresolved capture erased/finalization skipped: %v recoveries=%d", err, recoveries)
					}
					if arm == "exhausted" && !errors.Is(err, procidentity.ErrReadError) {
						t.Fatalf("exhaustion not fatal: %v", err)
					}
					if arm == "independent-error" && !errors.Is(err, independent) {
						t.Fatalf("lost independent error: %v", err)
					}
					if _, retained := tree.identities[12]; retained {
						t.Fatal("retained unresolved identity")
					}
				}
			})
		}
	})

	t.Run("launch-observation-terminal-capture", func(t *testing.T) {
		for _, result := range []string{"Exited", "Gone", "ReadError", "ExitedWithReadError", "GoneWithReadError", "ExitedWithOtherError"} {
			t.Run(result, func(t *testing.T) {
				tree := lifecycleTree()
				started := time.Unix(1_700_000_000, 0)
				readErr := &procidentity.ReadError{PID: 12, Op: "sysctl", Err: errors.New("unreadable")}
				calls := 0
				otherErr := errors.New("independent capture error")
				tree.capture = func(_ context.Context, pid int) (procidentity.Identity, error) {
					if pid == 10 {
						return procidentity.Identity{StartedAt: started, Exe: "/launcher"}, nil
					}
					calls++
					// Capture waits for Exiting to resolve before returning this terminal evidence.
					exited := &procidentity.ProcessStateError{PID: pid, Kind: procidentity.ErrProcessExited, Identity: procidentity.Identity{StartedAt: started}}
					switch result {
					case "ExitedWithOtherError":
						return procidentity.Identity{}, errors.Join(exited, otherErr)
					case "Exited":
						return procidentity.Identity{}, exited
					case "Gone":
						return procidentity.Identity{}, procidentity.ErrProcessGone
					case "ExitedWithReadError":
						return procidentity.Identity{}, errors.Join(exited, readErr)
					case "GoneWithReadError":
						return procidentity.Identity{}, errors.Join(procidentity.ErrProcessGone, readErr)
					default:
						return procidentity.Identity{}, readErr
					}
				}
				ack := make(chan struct{})
				close(ack)
				tree.readTable = func() (map[int]processInfo, error) {
					return map[int]processInfo{10: {ppid: 1, pgid: 10, state: "S"}, 12: {ppid: 10, pgid: 10, state: "S"}}, nil
				}
				_, err := runObservedLaunch(t.Context(), func(func()) {}, func() (int, <-chan struct{}, func() error, error) {
					return 10, ack, func() error { return nil }, nil
				}, func(int) (*OwnedProcessTree, error) { return tree, nil }, func(int) {})
				if result == "Exited" || result == "Gone" {
					if err != nil {
						t.Fatalf("terminal member aborted launch: %v", err)
					}
					entry, retained := tree.identities[12]
					if result == "Exited" && (!retained || !entry.StartedAt.Equal(started) || entry.Exe != "") {
						t.Fatalf("lost start-only identity: %+v", entry)
					}
					if result == "Gone" && retained {
						t.Fatal("retained vanished member")
					}
				} else if result == "ExitedWithOtherError" {
					if !errors.Is(err, otherErr) {
						t.Fatalf("lost independent error: %v", err)
					}
				} else if !errors.Is(err, readErr) {
					t.Fatalf("read error did not abort launch: %v", err)
				}
				if calls != 1 {
					t.Fatalf("capture calls=%d", calls)
				}
			})
		}
	})

	t.Run("terminal-recovery-cleanup-still-proves-tree", func(t *testing.T) {
		for _, arm := range []string{"drained", "live-descendant", "independent-error"} {
			t.Run(arm, func(t *testing.T) {
				tree := lifecycleTree()
				started := time.Now()
				alive := true
				tree.probe = func(pid int) (procidentity.Identity, error) {
					if pid == 10 {
						return procidentity.Identity{}, &procidentity.ProcessStateError{PID: pid, Kind: procidentity.ErrProcessExited, Identity: procidentity.Identity{StartedAt: started}}
					}
					return procidentity.Identity{StartedAt: started}, nil
				}
				tree.readTable = func() (map[int]processInfo, error) {
					state := "Z"
					if alive {
						state = "S"
					}
					return map[int]processInfo{10: {ppid: 1, pgid: 10, state: "Z"}, 12: {ppid: 10, pgid: 10, state: state}}, nil
				}
				recovery := DetachedWorkerRecovery{Entry: runtimeregistry.Entry{WorkerID: "owned", PID: 10, StartedAt: started}}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				independent := errors.New("independent barrier failure")
				err := tree.CleanupThrough(ctx, func() error {
					terminal := recovery.Recover(tree)
					if arm == "live-descendant" {
						cancel()
					} else {
						alive = false
					}
					if arm == "independent-error" {
						return errors.Join(terminal, independent)
					}
					return terminal
				})
				if arm == "drained" && err != nil {
					t.Fatalf("terminal worker made proven drained cleanup fail: %v", err)
				}
				if arm == "live-descendant" && !errors.Is(err, context.Canceled) {
					t.Fatalf("terminal worker erased live descendant: %v", err)
				}
				if arm == "independent-error" && !errors.Is(err, independent) {
					t.Fatalf("lost independent failure: %v", err)
				}
				if recovery.Retained {
					t.Fatal("exited worker marked live retained")
				}
			})
		}
	})
	t.Run("capture-wait-does-not-hold-tree-lock", func(t *testing.T) {
		tree := lifecycleTree()
		tree.capture = func(context.Context, int) (procidentity.Identity, error) {
			if !tree.mu.TryLock() {
				t.Fatal("capture wait holds accumulator lock")
			}
			tree.mu.Unlock()
			return procidentity.Identity{StartedAt: time.Now()}, nil
		}
		if err := tree.captureObservation(map[int]processInfo{10: {ppid: 1, pgid: 10, state: "S"}}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("recovery-caller-cancellation", func(t *testing.T) {
		tree := lifecycleTree()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		recovery := DetachedWorkerRecovery{List: func() ([]runtimeregistry.Entry, error) { t.Fatal("discovery after cancellation"); return nil, nil }}
		if err := recovery.RecoverContext(ctx, tree); !errors.Is(err, context.Canceled) || recovery.Retained {
			t.Fatalf("lost recovery cancellation: %v", err)
		}
	})
	t.Run("live-snapshot-exited-capture", func(t *testing.T) {
		tree := lifecycleTree()
		started := time.Unix(1_700_000_000, 0)
		tree.probe = func(pid int) (procidentity.Identity, error) {
			return procidentity.Identity{}, &procidentity.ProcessStateError{PID: pid, Kind: procidentity.ErrProcessExited, Identity: procidentity.Identity{StartedAt: started}}
		}
		if err := tree.captureObservation(map[int]processInfo{10: {ppid: 1, pgid: 10, state: "S"}}); err != nil {
			t.Fatalf("stale live snapshot made exited capture fail: %v", err)
		}
		if entry := tree.identities[10]; !entry.StartedAt.Equal(started) || entry.Exe != "" {
			t.Fatalf("lost terminal start evidence: %+v", entry)
		}
		tree.killPID = func(int) error { t.Fatal("signalled exited child"); return nil }
		tree.killGroup = func(int) error { t.Fatal("signalled exited group"); return nil }
		tree.readTable = func() (map[int]processInfo, error) {
			return map[int]processInfo{10: {ppid: 1, pgid: 10, state: "S"}}, nil
		}
		if err := tree.KillOwned(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("other-capture-error-preserved", func(t *testing.T) {
		tree := lifecycleTree()
		readErr := &procidentity.ReadError{PID: 10, Op: "sysctl", Err: errors.New("live unreadable")}
		tree.probe = func(int) (procidentity.Identity, error) { return procidentity.Identity{}, readErr }
		err := tree.captureObservation(map[int]processInfo{10: {ppid: 1, pgid: 10, state: "S"}})
		if !errors.Is(err, readErr) {
			t.Fatalf("capture lost typed cause: %v", err)
		}
	})
	t.Run("mid-launch-error-finalizes", func(t *testing.T) {
		tree := lifecycleTree()
		observationErr := errors.New("mid-launch ps failure")
		launcherErr := errors.New("launcher status")
		recoveryErr := errors.New("independent recovery")
		ack := make(chan struct{})
		reads, waits, recoveries := 0, 0, 0
		tree.readTable = func() (map[int]processInfo, error) { reads++; close(ack); return nil, observationErr }
		_, err := runObservedLaunch(t.Context(), func(func()) {}, func() (int, <-chan struct{}, func() error, error) {
			return 10, ack, func() error { waits++; return launcherErr }, nil
		}, func(int) (*OwnedProcessTree, error) { return tree, nil }, func(int) {}, func(*OwnedProcessTree) error { recoveries++; return recoveryErr })
		if !errors.Is(err, observationErr) || !errors.Is(err, launcherErr) || !errors.Is(err, recoveryErr) || reads != 1 || waits != 1 || recoveries != 1 {
			t.Fatalf("lost finalization: %v reads=%d waits=%d recoveries=%d", err, reads, waits, recoveries)
		}
	})
	t.Run("recovery-terminal-not-retried", func(t *testing.T) {
		tree := lifecycleTree()
		probes := 0
		tree.probe = func(int) (procidentity.Identity, error) {
			probes++
			return procidentity.Identity{}, procidentity.ErrProcessExited
		}
		recovery := DetachedWorkerRecovery{Entry: runtimeregistry.Entry{WorkerID: "owned", PID: 12, StartedAt: time.Now()}, RetryTimeout: time.Millisecond}
		err := recovery.Recover(tree)
		if !errors.Is(err, procidentity.ErrProcessExited) || recovery.Retained || probes != 1 {
			t.Fatalf("terminal identity retried/retained: %v retained=%v probes=%d", err, recovery.Retained, probes)
		}
	})
	t.Run("recovery-read-error-not-retried", func(t *testing.T) {
		tree := lifecycleTree()
		probes := 0
		readErr := &procidentity.ReadError{PID: 12, Op: "sysctl", Err: errors.New("permission denied")}
		tree.probe = func(int) (procidentity.Identity, error) { probes++; return procidentity.Identity{}, readErr }
		recovery := DetachedWorkerRecovery{Entry: runtimeregistry.Entry{WorkerID: "owned", PID: 12, StartedAt: time.Now()}, RetryTimeout: time.Millisecond}
		if err := recovery.Recover(tree); !errors.Is(err, readErr) || recovery.Retained || probes != 1 {
			t.Fatalf("unknown error retried/retained: %v retained=%v probes=%d", err, recovery.Retained, probes)
		}
	})
	t.Run("exiting-parent-keeps-descendant-proof", func(t *testing.T) {
		tree := lifecycleTree()
		started := time.Now()
		tree.probe = func(pid int) (procidentity.Identity, error) {
			if pid == 10 {
				return procidentity.Identity{}, procidentity.ErrProcessExited
			}
			return procidentity.Identity{StartedAt: started}, nil
		}
		tree.readTable = func() (map[int]processInfo, error) {
			return map[int]processInfo{10: {ppid: 1, pgid: 10, state: "Z"}, 12: {ppid: 10, pgid: 10, state: "S"}}, nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := tree.WaitStopped(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("exited parent erased live descendant: %v", err)
		}
	})
}
