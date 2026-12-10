package e2eutil

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// Fake observations only: these unit controls never launch a fixture or ps.
func TestOwnedProcessTreeProofControls(t *testing.T) {
	testOwnedCaptureLifecycle(t)
	started := time.Unix(100, 0)
	entry := runtimeregistry.Entry{PID: 10, StartedAt: started, Exe: "weft"}
	newTree := func() *OwnedProcessTree {
		return &OwnedProcessTree{root: 10, identities: map[int]runtimeregistry.Entry{10: entry}, groups: map[int]bool{}, record: func(int) {}, unrecord: func(int) {}}
	}
	t.Run("zombie-capture-without-probe", func(t *testing.T) {
		tree := newTree()
		tree.probe = func(pid int) (procidentity.Identity, error) {
			if pid == 12 {
				t.Error("zombie identity probed")
				return procidentity.Identity{}, errors.New("zombie exe unreadable")
			}
			return procidentity.Identity{StartedAt: started}, nil
		}
		if err := tree.captureObservation(map[int]processInfo{10: {ppid: 1, pgid: 10, state: "S"}, 12: {ppid: 10, pgid: 12, state: "ZN", command: "<defunct>"}}); err != nil {
			t.Fatal(err)
		}
		if _, retained := tree.identities[12]; !retained {
			t.Fatal("zombie was not retained")
		}
	})
	t.Run("zombie-exit-with-live-parent-control", func(t *testing.T) {
		for _, parentAlive := range []bool{false, true} {
			t.Run(fmt.Sprint(parentAlive), func(t *testing.T) {
				tree := newTree()
				tree.groups[10] = true
				tree.identities[12] = runtimeregistry.Entry{PID: 12, StartedAt: started}
				tree.readTable = func() (map[int]processInfo, error) {
					table := map[int]processInfo{12: {ppid: 1, pgid: 10, state: "Z", command: "<defunct>"}}
					if parentAlive {
						table[10] = processInfo{ppid: 1, pgid: 10, state: "S"}
					}
					return table, nil
				}
				tree.probe = func(pid int) (procidentity.Identity, error) {
					if pid == 12 {
						t.Error("zombie identity probed")
						return procidentity.Identity{}, errors.New("zombie exe unreadable")
					}
					if parentAlive {
						return procidentity.Identity{StartedAt: started}, nil
					}
					return procidentity.Identity{}, procidentity.ErrProcessGone
				}
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
				defer cancel()
				err := tree.WaitStopped(ctx)
				if parentAlive && err == nil {
					t.Fatal("live parent counted as exited")
				}
				if !parentAlive && err != nil {
					t.Fatal(err)
				}
			})
		}
	})
	t.Run("graceful-before-launcher-cleanup", func(t *testing.T) {
		tree := newTree()
		alive := true
		tree.readTable = func() (map[int]processInfo, error) {
			if alive {
				return map[int]processInfo{10: {ppid: 1, pgid: 10, state: "S"}}, nil
			}
			return map[int]processInfo{99: {ppid: 1, pgid: 99, state: "S"}}, nil
		}
		tree.probe = func(int) (procidentity.Identity, error) {
			if alive {
				return procidentity.Identity{StartedAt: started}, nil
			}
			return procidentity.Identity{}, procidentity.ErrProcessGone
		}
		tree.killGroup = func(int) error { t.Error("forced group signal before graceful stop"); return nil }
		tree.killPID = func(int) error { t.Error("forced PID signal before graceful stop"); return nil }
		var cleanup func()
		gracefulCalled := false
		done := make(chan struct{})
		close(done)
		_, err := runObservedLaunchWithTeardown(t.Context(), func(f func()) { cleanup = f }, func() (int, <-chan struct{}, func() error, error) { return 10, done, func() error { return nil }, nil }, func(int) (*OwnedProcessTree, error) { return tree, nil }, func(*OwnedProcessTree) error { gracefulCalled = true; alive = false; return nil }, func(int) { t.Error("raw launcher fallback") })
		if err != nil {
			t.Fatal(err)
		}
		cleanup()
		if !gracefulCalled {
			t.Fatal("graceful teardown omitted")
		}
	})
	t.Run("cleanup-signals-only-matching-start", func(t *testing.T) {
		for _, sameStart := range []bool{false, true} {
			t.Run(fmt.Sprint(sameStart), func(t *testing.T) {
				tree := newTree()
				tree.groups[10] = true
				tree.readTable = func() (map[int]processInfo, error) {
					return map[int]processInfo{10: {ppid: 1, pgid: 10, state: "S", command: "changed executable"}}, nil
				}
				tree.probe = func(int) (procidentity.Identity, error) {
					liveStart := started.Add(time.Hour)
					if sameStart {
						liveStart = started
					}
					return procidentity.Identity{StartedAt: liveStart, Exe: "changed executable"}, nil
				}
				groupSignals, pidSignals := 0, 0
				tree.killGroup = func(int) error { groupSignals++; return nil }
				tree.killPID = func(int) error { pidSignals++; return nil }
				if err := tree.KillOwned(); err != nil {
					t.Fatal(err)
				}
				want := 0
				if sameStart {
					want = 1
				}
				if groupSignals != want || pidSignals != want {
					t.Fatalf("signals group=%d pid=%d, want %d (same start=%v)", groupSignals, pidSignals, want, sameStart)
				}
			})
		}
	})
	t.Run("unsafe-ownership-ids", func(t *testing.T) {
		for _, id := range []int{-1, 0, 1} {
			t.Run(fmt.Sprint(id), func(t *testing.T) {
				tree := newTree()
				tree.root = id
				tree.identities = map[int]runtimeregistry.Entry{}
				tree.readTable = func() (map[int]processInfo, error) {
					return map[int]processInfo{id: {ppid: 0, pgid: id, state: "S", command: "init"}, 12: {ppid: id, pgid: 12, state: "S", command: "unrelated"}}, nil
				}
				tree.probe = func(int) (procidentity.Identity, error) { return procidentity.Identity{StartedAt: started}, nil }
				if _, err := observeTree(tree, false); err == nil {
					t.Error("unsafe root observed")
				}
				tree = newTree()
				tree.root = id
				tree.probe = func(int) (procidentity.Identity, error) { return procidentity.Identity{StartedAt: started}, nil }
				if err := tree.captureObservation(map[int]processInfo{10: {ppid: 1, pgid: 10, state: "S", command: "weft"}}); err == nil {
					t.Error("unsafe root captured")
				}
				if err := tree.retainDetachedIdentity(entry); err == nil {
					t.Error("retention accepted unsafe tree root")
				}
				tree = newTree()
				tree.groups = map[int]bool{id: true}
				if err := tree.captureObservation(map[int]processInfo{10: {ppid: 1, pgid: 10, state: "S", command: "weft"}}); err == nil {
					t.Error("unsafe stored group captured")
				}
				tree = newTree()
				tree.probe = func(int) (procidentity.Identity, error) { return procidentity.Identity{StartedAt: started}, nil }
				if err := tree.captureObservation(map[int]processInfo{10: {ppid: 1, pgid: id, state: "S", command: "weft"}}); err == nil {
					t.Error("unsafe observed group captured")
				}
				recorded := false
				tree.record = func(int) { recorded = true }
				if err := tree.recordGroup(id); err == nil || recorded {
					t.Error("unsafe group registered")
				}
				func() {
					defer func() {
						if value := recover(); value == nil || !strings.Contains(fmt.Sprint(value), "refusing") {
							t.Errorf("watchdog silently accepted unsafe group: %v", value)
						}
					}()
					RecordDaemonGroup(id)
				}()
				func() {
					defer func() {
						if value := recover(); value == nil || !strings.Contains(fmt.Sprint(value), "refusing") {
							t.Errorf("descendant ownership accepted unsafe root: %v", value)
						}
					}()
					processGroupDescendantsIn(map[int]processInfo{12: {ppid: id, pgid: 12}}, id)
				}()
				unsafeEntry := entry
				unsafeEntry.PID = id
				if err := newTree().RetainDetachedEntry(unsafeEntry); err == nil || !strings.Contains(err.Error(), "refusing") {
					t.Errorf("unsafe detached entry retained: %v", err)
				}
				tree = newTree()
				tree.groups = map[int]bool{id: true}
				signalled := false
				tree.killGroup = func(int) error { signalled = true; return nil }
				tree.killPID = func(int) error { signalled = true; return nil }
				tree.probe = func(int) (procidentity.Identity, error) { return procidentity.Identity{StartedAt: started}, nil }
				if err := tree.KillOwned(); err == nil || signalled {
					t.Error("invalid tree reached kill hooks")
				}
				recovery := DetachedWorkerRecovery{Entry: runtimeregistry.Entry{WorkerID: "unsafe", PID: id, StartedAt: started}, RetryTimeout: time.Millisecond}
				if err := recovery.Recover(newTree()); err == nil || !strings.Contains(err.Error(), "refusing") {
					t.Errorf("invalid recovery not refused clearly: %v", err)
				}
				called := false
				if processGroupAliveWith(id, func(int) bool { called = true; return true }) || called {
					t.Error("unsafe group reached alive probe")
				}
			})
		}
	})
	t.Run("nil-recovery-tree", func(t *testing.T) {
		defer func() {
			if value := recover(); value != nil {
				t.Errorf("nil recovery panicked: %v", value)
			}
		}()
		recovery := DetachedWorkerRecovery{Entry: runtimeregistry.Entry{WorkerID: "owned", PID: 12, StartedAt: started}}
		if err := recovery.Recover(nil); err == nil {
			t.Error("nil recovery accepted")
		}
	})
	t.Run("unset-env-preserves-input", func(t *testing.T) {
		child := []string{"KEEP=before", "WEFT_RUNTIME_DIR=pool", "KEEP2=after"}
		saved := append([]string(nil), child...)
		unset := WithoutEnv(child, "WEFT_RUNTIME_DIR")
		if !reflect.DeepEqual(child, saved) {
			t.Fatal("filter overwrote original child env")
		}
		if !reflect.DeepEqual(unset, []string{"KEEP=before", "KEEP2=after"}) {
			t.Fatalf("wrong filtered env: %v", unset)
		}
		unset[0] = "CHANGED=yes"
		if !reflect.DeepEqual(child, saved) {
			t.Fatal("filtered env shares input backing array")
		}
	})
	t.Run("malformed-ps", func(t *testing.T) {
		for _, raw := range []string{"", "\n", "not process rows", "10 1 bad S weft", "10 1 10", "bad 1 10 S weft", "10 bad 10 S weft", "-10 1 10 S weft", "10 -1 10 S weft", "10 1 -10 S weft", "10 1 10 S weft\nmalformed", "10 1 10 S weft\n10 1 10 S weft"} {
			if _, err := parseProcessTable([]byte(raw)); err == nil {
				t.Fatalf("malformed ps output accepted: %q", raw)
			}
		}
		if table, err := parseProcessTable([]byte("10 1 10 S weft\n11 10 10 Z <defunct>\n")); err != nil || len(table) != 2 {
			t.Fatalf("valid observation refused: %v %v", table, err)
		}
	})
	t.Run("recovery-retries-through-cleanup", func(t *testing.T) {
		tree := newTree()
		tree.identities = map[int]runtimeregistry.Entry{}
		observationError := errors.New("ps failed during cleanup")
		tree.readTable = func() (map[int]processInfo, error) { return nil, observationError }
		probes := 0
		allowProbe := false
		alive := true
		tree.probe = func(int) (procidentity.Identity, error) {
			probes++
			if !allowProbe {
				return procidentity.Identity{}, errors.New("transient identity failure")
			}
			if !alive {
				return procidentity.Identity{}, procidentity.ErrProcessGone
			}
			return procidentity.Identity{StartedAt: started, Exe: "weft"}, nil
		}
		recovery := DetachedWorkerRecovery{RetryTimeout: time.Millisecond, List: func() ([]runtimeregistry.Entry, error) {
			return []runtimeregistry.Entry{{WorkerID: "owned", PID: 12, StartedAt: started, Exe: "weft"}}, nil
		}}
		if err := recovery.Recover(tree); err == nil || recovery.Retained || recovery.Entry.WorkerID != "owned" {
			t.Fatalf("uncertain identity marked retained: %v %+v", err, recovery)
		}
		allowProbe = true
		stopped := false
		err := tree.CleanupThrough(t.Context(), func() error {
			if err := recovery.Recover(tree); err != nil {
				return err
			}
			if !alive || !recovery.Retained {
				t.Fatal("cleanup did not recover the still-live child")
			}
			stopped = true
			alive = false
			return nil
		})
		if !errors.Is(err, observationError) || !stopped || probes < 2 {
			t.Fatalf("cleanup lost stop or observation failure: %v stopped=%v probes=%d", err, stopped, probes)
		}
	})
	t.Run("observation-and-launcher-errors", func(t *testing.T) {
		observationError := errors.New("independent observation failure")
		launcherError := errors.New("independent launcher failure")
		done := make(chan struct{})
		close(done)
		_, err := runObservedLaunch(t.Context(), func(func()) {}, func() (int, <-chan struct{}, func() error, error) {
			return 10, done, func() error { return launcherError }, nil
		}, func(int) (*OwnedProcessTree, error) { return newTree(), observationError }, func(int) {})
		if !errors.Is(err, observationError) || !errors.Is(err, launcherError) {
			t.Fatalf("lost independent errors: %v", err)
		}
	})
	t.Run("transitional-states-alive", func(t *testing.T) {
		for _, raw := range []string{
			"53453 53447 53437 ?N   (git)",
			"53308 53307 53305 ?N   (xcodebuild)",
			"777 1 777 FUTURE~ (transition)",
			"778 1 778 Sunknown-modifier",
			"779 1 779 ?",
			"780 1 780 INVALID weft",
			"781 1 781 S",
			"0 0 0 S kernel_task",
		} {
			table, err := parseProcessTable([]byte(raw))
			if err != nil {
				t.Errorf("legitimate transition refused: %q: %v", raw, err)
				continue
			}
			if len(table) != 1 {
				t.Fatalf("transition row dropped: %q", raw)
			}
			for pid, info := range table {
				if info.zombie() {
					t.Fatalf("transition treated as zombie: %q", raw)
				}
				if pid <= 1 {
					continue
				} // Valid kernel rows are never ownable fixture roots.
				tree := newTree()
				tree.root = pid
				tree.identities = map[int]runtimeregistry.Entry{pid: {PID: pid, StartedAt: started, Exe: "weft"}}
				tree.readTable = func() (map[int]processInfo, error) { return table, nil }
				tree.probe = func(int) (procidentity.Identity, error) {
					return procidentity.Identity{StartedAt: started, Exe: "weft"}, nil
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
				err := tree.WaitStopped(ctx)
				cancel()
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("present transition did not count as alive: %q: %v", raw, err)
				}
			}
		}
	})
	t.Run("transitional-command-same-start-survives", func(t *testing.T) {
		observed := procidentity.Identity{StartedAt: started, Exe: "/cache/weft-local"}
		for _, row := range []string{"12 1 12 ?N (weft-local)", "12 1 12 S"} {
			table, err := parseProcessTable([]byte(row))
			if err != nil {
				t.Fatal(err)
			}
			live := procidentity.Identity{StartedAt: started, Exe: table[12].command}
			same, err := SameProcessStart(observed, live)
			if err != nil || !same {
				t.Fatalf("transitional command exempted same-start survivor: %q: same=%v err=%v", row, same, err)
			}
		}
		if same, err := SameProcessStart(observed, procidentity.Identity{StartedAt: started.Add(time.Minute)}); err != nil || same {
			t.Fatalf("changed start was not PID reuse: %v %v", same, err)
		}
		if _, err := SameProcessStart(observed, procidentity.Identity{}); err == nil {
			t.Fatal("missing start identity accepted")
		}
	})
	t.Run("macos-states", func(t *testing.T) {
		rows := "10 1 10 SX traced command with spaces\n11 10 11 SV vfork parent\n12 1 12 ZN <defunct>\n13 1 13 S>ASVWX+<ELNs all modifiers\n"
		table, err := parseProcessTable([]byte(rows))
		if err != nil {
			t.Fatal(err)
		}
		if table[10].command != "traced command with spaces" || !table[12].zombie() {
			t.Fatalf("lost command or zombie state: %+v", table)
		}
	})
	t.Run("concurrent-stop-observation", func(t *testing.T) {
		tree := newTree()
		var lock sync.Mutex
		phase := 0
		captured := make(chan struct{})
		var once sync.Once
		tree.record = func(pid int) {
			if pid == 12 {
				once.Do(func() { close(captured) })
			}
		}
		tree.readTable = func() (map[int]processInfo, error) {
			lock.Lock()
			defer lock.Unlock()
			table := map[int]processInfo{99: {ppid: 1, pgid: 99, state: "S", command: "background"}}
			if phase < 2 {
				table[10] = processInfo{ppid: 1, pgid: 10, state: "S", command: "parent"}
			}
			if phase == 1 {
				table[12] = processInfo{ppid: 10, pgid: 12, state: "S", command: "child"}
			}
			if phase == 2 {
				table[12] = processInfo{ppid: 1, pgid: 12, state: "S", command: "reparented"}
			}
			return table, nil
		}
		tree.probe = func(pid int) (procidentity.Identity, error) {
			lock.Lock()
			defer lock.Unlock()
			if pid == 10 && phase >= 2 || pid == 12 && phase >= 3 {
				return procidentity.Identity{}, procidentity.ErrProcessGone
			}
			return procidentity.Identity{StartedAt: started, Exe: "weft"}, nil
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err := tree.ObserveThrough(ctx, func() error {
			lock.Lock()
			phase = 1
			lock.Unlock()
			select {
			case <-captured:
			case <-ctx.Done():
				return errors.New("no observation while stop command blocked")
			}
			// The stop command returns only AFTER the parent disappears and
			// its child is reparented. Sequential post-stop observation misses it.
			lock.Lock()
			phase = 2
			lock.Unlock()
			go func() { time.Sleep(40 * time.Millisecond); lock.Lock(); phase = 3; lock.Unlock() }()
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		tree.mu.Lock()
		_, retained := tree.identities[12]
		tree.mu.Unlock()
		if !retained {
			t.Fatal("concurrent stop lost reparented child")
		}
	})
	t.Run("initial-observation-failure-cleanup", func(t *testing.T) {
		tree := newTree()
		tree.identities = map[int]runtimeregistry.Entry{}
		observationError := errors.New("initial ps unavailable")
		tree.readTable = func() (map[int]processInfo, error) { return nil, observationError }
		tree.probe = func(int) (procidentity.Identity, error) { return procidentity.Identity{StartedAt: started}, nil }
		recorded, cleaned := false, false
		tree.record = func(pid int) {
			if pid == 12 {
				recorded = true
			}
		}
		tree.unrecord = func(pid int) {
			if pid == 12 {
				cleaned = true
			}
		}
		var cleanup func()
		done := make(chan struct{})
		close(done)
		result, err := runObservedLaunch(t.Context(), func(f func()) { cleanup = f }, func() (int, <-chan struct{}, func() error, error) { return 10, done, func() error { return nil }, nil }, func(int) (*OwnedProcessTree, error) { return tree, observationError }, func(int) { t.Error("launcher-only fallback") }, func(tree *OwnedProcessTree) error {
			return tree.RetainDetachedEntry(runtimeregistry.Entry{PID: 12, StartedAt: started, Exe: "weft"})
		})
		if !errors.Is(err, observationError) || result == nil || !recorded {
			t.Fatalf("failed initial ps lost independent detached identity: %v recorded=%v", err, recorded)
		}
		// Successful recovery retained ownership BEFORE the failed ps call.
		// Cleanup must use that retained group once observation is available.
		tree.readTable = func() (map[int]processInfo, error) {
			return map[int]processInfo{99: {ppid: 1, pgid: 99, state: "S", command: "background"}}, nil
		}
		tree.probe = func(int) (procidentity.Identity, error) { return procidentity.Identity{}, procidentity.ErrProcessGone }
		cleanup()
		if !cleaned {
			t.Fatal("cleanup omitted recovered detached worker group")
		}
	})
	t.Run("required-children", func(t *testing.T) {
		tree := newTree()
		if err := tree.RequireChildren("/cache/weft-local", 12); err == nil {
			t.Fatal("missing plugin/executor capture accepted")
		}
		tree.identities[11] = runtimeregistry.Entry{PID: 11, StartedAt: started, Exe: "/cache/weft-local"}
		if err := tree.RequireChildren("/cache/weft-local", 12); err == nil {
			t.Fatal("missing acknowledged executor capture accepted")
		}
		tree.identities[12] = runtimeregistry.Entry{PID: 12, StartedAt: started, Exe: "/bin/sh"}

		tree.probe = func(int) (procidentity.Identity, error) { return procidentity.Identity{}, procidentity.ErrProcessGone }
		if err := tree.RequireChildren("/cache/weft-local", 12); err == nil {
			t.Fatal("already exited bootstrap plugin counted as known worker child")
		}
		tree.probe = func(int) (procidentity.Identity, error) { return procidentity.Identity{StartedAt: started}, nil }
		if err := tree.RequireChildren("/cache/weft-local", 12); err != nil {
			t.Fatal(err)
		}
		prep := newTree()
		prep.probe = tree.probe
		if err := prep.RequireChildren("/cache/weft-local", 0); err == nil {
			t.Fatal("preparation MCP missing plugin accepted")
		}
		prep.identities[11] = tree.identities[11]
		if err := prep.RequireChildren("/cache/weft-local", 0); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("cleanup-before-failed-readiness", func(t *testing.T) {
		registered := false
		recorded := map[int]bool{}
		done := make(chan struct{})
		close(done)
		readinessError := errors.New("readiness timeout")
		register := func(func()) { registered = true }
		start := func() (int, <-chan struct{}, func() error, error) {
			if !registered {
				t.Fatal("cleanup was not installed before launch")
			}
			return 10, done, func() error { return readinessError }, nil
		}
		observe := func(pid int) (*OwnedProcessTree, error) {
			tree := newTree()
			tree.root = pid
			tree.groups[10] = true
			tree.record = func(group int) { recorded[group] = true }
			tree.readTable = func() (map[int]processInfo, error) {
				return map[int]processInfo{10: {ppid: 1, pgid: 10, state: "S", command: "weft start"}, 12: {ppid: 10, pgid: 12, state: "S", command: "weft child"}}, nil
			}
			tree.probe = func(int) (procidentity.Identity, error) {
				return procidentity.Identity{StartedAt: started, Exe: "weft"}, nil
			}
			return tree, nil
		}
		tree, err := runObservedLaunch(t.Context(), register, start, observe, func(int) {})
		if !errors.Is(err, readinessError) || tree == nil || !recorded[12] {
			t.Fatalf("readiness failure lost spawned group: tree=%v err=%v groups=%v", tree, err, recorded)
		}
	})

	t.Run("empty-observation", func(t *testing.T) {
		tree := newTree()
		tree.readTable = func() (map[int]processInfo, error) { return map[int]processInfo{}, nil }
		tree.probe = func(int) (procidentity.Identity, error) { return procidentity.Identity{}, procidentity.ErrProcessGone }
		if err := tree.WaitStopped(t.Context()); err == nil {
			t.Fatal("empty process table proved exit")
		}
	})
	t.Run("unreadable-observation", func(t *testing.T) {
		tree := newTree()
		tree.readTable = func() (map[int]processInfo, error) { return nil, errors.New("ps unreadable") }
		if err := tree.WaitStopped(t.Context()); err == nil {
			t.Fatal("unreadable process table proved exit")
		}
	})
	t.Run("exec-is-not-exit", func(t *testing.T) {
		tree := newTree()
		tree.readTable = func() (map[int]processInfo, error) {
			return map[int]processInfo{10: {ppid: 1, pgid: 5, state: "S", command: "replacement"}}, nil
		}
		tree.probe = func(int) (procidentity.Identity, error) {
			return procidentity.Identity{StartedAt: started, Exe: "replacement"}, nil
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if err := tree.WaitStopped(ctx); err == nil {
			t.Fatal("executable replacement proved exit without a start-time change")
		}
	})
	t.Run("reused-pid-is-exit", func(t *testing.T) {
		tree := newTree()
		tree.readTable = func() (map[int]processInfo, error) {
			return map[int]processInfo{10: {ppid: 1, pgid: 5, state: "S", command: "stranger"}}, nil
		}
		tree.probe = func(int) (procidentity.Identity, error) {
			return procidentity.Identity{StartedAt: started.Add(time.Minute), Exe: "weft"}, nil
		}
		if err := tree.WaitStopped(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("delayed-descendant", func(t *testing.T) {
		tree := newTree()
		tree.groups[10] = true
		reads := 0
		recorded := map[int]bool{}
		tree.record = func(pid int) { recorded[pid] = true }
		tree.readTable = func() (map[int]processInfo, error) {
			reads++
			table := map[int]processInfo{99: {ppid: 1, pgid: 99, state: "S", command: "background"}}
			if reads < 3 {
				table[10] = processInfo{ppid: 1, pgid: 10, state: "S", command: "weft"}
			}
			if reads >= 2 && reads < 4 {
				table[12] = processInfo{ppid: 10, pgid: 12, state: "S", command: "late-executor"}
			}
			return table, nil
		}
		tree.probe = func(pid int) (procidentity.Identity, error) {
			if pid == 10 && reads >= 3 || pid == 12 && reads >= 4 {
				return procidentity.Identity{}, procidentity.ErrProcessGone
			}
			return procidentity.Identity{StartedAt: started, Exe: "weft"}, nil
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := tree.WaitStopped(ctx); err != nil {
			t.Fatal(err)
		}
		if reads < 4 || !recorded[12] {
			t.Fatalf("late descendant was not discovered and waited on: reads=%d recorded=%v", reads, recorded)
		}
	})
}
