package e2eutil

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Harness watchdog: an out-of-band reaper for daemon process groups.
//
// The defect this exists to close: a `go test -timeout` panic kills the test
// binary WITHOUT running t.Cleanup (measured), so a daemon the harness started —
// and any grandchild that escaped into its own process group, the shape
// core/execproc gives engine children — is left running and reparented to pid 1.
// Such an orphan is what held `make check`'s machine-wide flock for 24 minutes.
//
// The mechanism is a parent-death pipe, held by the HARNESS rather than by the
// daemon (so no production code changes): RunTests re-execs the test binary as a
// detached watchdog whose stdin is a pipe the test process keeps open. Every
// daemon group the harness starts is appended to a per-run registry file. When
// the test process dies — cleanly or by a timeout kill — the pipe's write end
// closes, the watchdog reads EOF, snapshots the process tree, and SIGKILLs each
// recorded group AND every descendant group that escaped it.
//
// The watchdog must not outlive its job: on a clean run RunTests stops it after
// m.Run(); after reaping it exits. It kills only groups the harness recorded (or
// groups descended from them), never anything else.

const (
	// watchdogSentinelEnv marks the re-exec'd watchdog process. RunTests checks
	// it before any flag handling or host build, so the watchdog does no work
	// beyond reaping.
	watchdogSentinelEnv = "WEFT_E2E_WATCHDOG"
	// daemonRegistryEnv names the per-run registry file of daemon process-group
	// ids. recordDaemonGroup appends to it; unrecordDaemonGroup appends a
	// tombstone; the watchdog reads it.
	daemonRegistryEnv = "WEFT_E2E_DAEMON_REGISTRY"
)

// watchdogStdin is the write end of the parent-death pipe, kept open for the
// life of the test process so the watchdog blocks until the process dies.
var watchdogStdin *os.File

// RecordDaemonGroup appends a daemon process-group id to the per-run registry so
// the watchdog can reap it if this process dies without running t.Cleanup.
// Invalid group IDs (<= 1) panic before any registry access, even without a
// watchdog. A valid ID is a no-op ONLY when no watchdog was set up (a unit test, or a process not going
// through RunTests): in that case there is no registry, so there is nothing to
// record and no protection to lose. A live registry that cannot be appended to is
// NOT silently ignored here — UnrecordDaemonGroup and the watchdog fail loudly
// instead, so a lost write cannot read as "recorded". Exported because capstone
// helpers outside this package record the groups they start directly
// (asSchedulerStart, the AS worker start).
func RecordDaemonGroup(pgid int) {
	if err := validateOwnedID("watchdog process group", pgid); err != nil {
		panic(err)
	}
	appendRegistryLine(fmt.Sprintf("%d", pgid), pgid)
}

// UnrecordDaemonGroup appends a tombstone for a group that was stopped NORMALLY
// (t.Cleanup ran), so the watchdog does not reap it. This matters on a busy
// shared machine: a long e2e run records many groups, a normally-stopped group's
// pgid can later be RECYCLED by an unrelated process, and an unrecorded tombstone
// would let a timeout-kill watchdog SIGKILL a group this run never started. The
// reap set is the replay of the registry in order (see reapSetFromRegistry). Concurrency-safe: parallel
// tests may append at the same instant a goroutine scans, so the tombstone is a
// single unbuffered append (each RegistryLines call sees whole lines).
func UnrecordDaemonGroup(pgid int) {
	if err := validateOwnedID("watchdog process group", pgid); err != nil {
		panic(err)
	}
	appendRegistryLine(fmt.Sprintf("-%d", pgid), pgid)
}

// appendRegistryLine appends one line to the registry when a watchdog is active.
// A live registry that cannot be appended to panics: losing a write would
// silently widen the reap set (a never-unrecorded group can be recycled and
// killed) or shrink it (a missing record leaves a daemon unreaped), and neither
// may read as success.
func appendRegistryLine(line string, pgid int) {
	if err := validateOwnedID("watchdog process group", pgid); err != nil {
		panic(err)
	}
	path := os.Getenv(daemonRegistryEnv)
	if path == "" {
		return // no watchdog set up: nothing to protect, nothing to record
	}
	// #nosec G703 -- path is the registry startWatchdog created in its own MkdirTemp dir and published via env to this process tree.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		panic("e2e watchdog: cannot append to the daemon registry " + path + ": " + err.Error())
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(line + "\n"); err != nil {
		panic("e2e watchdog: cannot write to the daemon registry " + path + ": " + err.Error())
	}
}

// reapSetFromRegistry computes the process-group ids the watchdog must reap by
// REPLAYING the registry in order: a record marks a group live, a tombstone marks
// it stopped, and the LAST line for a pgid wins. Order matters because a pgid can
// be reused: record 500, tombstone 500 (stopped normally), then record 500 again
// means this run started a NEW daemon that inherited the recycled id, and it must
// be reaped. A set difference would drop it and leave that daemon running. The
// order of one group's lines is reliable: its record is written after Start and
// its tombstone only when the same test stops it, each as a single O_APPEND
// write. It is pure so a unit test can assert the set without spawning or killing
// real processes. Stopped groups are reported separately for diagnosability.
func reapSetFromRegistry(data string) (recorded, unrecorded []int) {
	live := map[int]bool{}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		tombstone := strings.HasPrefix(line, "-")
		g, err := strconv.Atoi(strings.TrimPrefix(line, "-"))
		if err != nil || g <= 1 {
			continue
		}
		live[g] = !tombstone
	}
	recordedSet := map[int]bool{}
	unrecordedSet := map[int]bool{}
	for g, isLive := range live {
		if isLive {
			recordedSet[g] = true
		} else {
			unrecordedSet[g] = true
		}
	}
	return sortedInts(recordedSet), sortedInts(unrecordedSet)
}

func sortedInts(set map[int]bool) []int {
	out := make([]int, 0, len(set))
	for g := range set {
		out = append(out, g)
	}
	sort.Ints(out)
	return out
}

// startWatchdog re-execs this test binary as a detached watchdog and returns a
// stop function RunTests calls after m.Run() on the clean path. The watchdog
// holds a read end of a pipe whose write end this process keeps open; when this
// process dies the watchdog reads EOF and reaps.
//
// It FAILS CLOSED: any setup error panics with the cause, exactly as RunTests
// treats a failed host build. A harness that silently lost its protection would
// read as protected and let a timeout-kill orphan wedge the machine-wide lock
// again — the very defect this watchdog exists to close.
func startWatchdog() func() {
	dir, err := os.MkdirTemp("", "weft-e2e-watchdog-*")
	if err != nil {
		panic("e2e watchdog: cannot create its working directory: " + err.Error())
	}
	registry := filepath.Join(dir, "daemon-groups")
	if err := os.WriteFile(registry, nil, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		panic("e2e watchdog: cannot create the daemon registry " + registry + ": " + err.Error())
	}
	if err := os.Setenv(daemonRegistryEnv, registry); err != nil {
		_ = os.RemoveAll(dir)
		panic("e2e watchdog: cannot publish the daemon registry path: " + err.Error())
	}

	r, w, err := os.Pipe()
	if err != nil {
		_ = os.RemoveAll(dir)
		panic("e2e watchdog: cannot create the parent-death pipe: " + err.Error())
	}
	cmd := exec.Command(os.Args[0]) // #nosec G204 G702 -- re-exec of this own test binary, no arguments.
	cmd.Env = append(os.Environ(), watchdogSentinelEnv+"=1")
	cmd.Stdin = r
	configureWatchdog(cmd)
	if err := cmd.Start(); err != nil {
		_ = r.Close()
		_ = w.Close()
		_ = os.RemoveAll(dir)
		panic("e2e watchdog: cannot start the watchdog process: " + err.Error())
	}
	_ = r.Close()
	watchdogStdin = w

	return func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		if watchdogStdin != nil {
			_ = watchdogStdin.Close()
			watchdogStdin = nil
		}
		_ = os.RemoveAll(dir)
	}
}

// watchdogMain runs in the re-exec'd watchdog. It blocks on stdin until the test
// process dies (EOF on the parent-death pipe), reaps, and exits. It never
// returns to RunTests' normal path.
func watchdogMain() {
	_, _ = io.Copy(io.Discard, os.Stdin) // blocks until the write end closes
	reapRecordedDaemons()
	os.Exit(0)
}

// reapRecordedDaemons kills every recorded daemon group and each descendant
// group that escaped into its own process group (core/execproc starts engine
// children with Setpgid). The tree is snapshotted ONCE, BEFORE any signal, so a
// descendant is not lost when killing its parent reparents it to pid 1 and the
// parent edge disappears.
func reapRecordedDaemons() {
	path := os.Getenv(daemonRegistryEnv)
	if path == "" {
		return
	}
	// #nosec G703 -- path is the registry startWatchdog created in its own MkdirTemp dir and published via env to this process tree.
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	roots, _ := reapSetFromRegistry(string(data))
	if len(roots) == 0 {
		return
	}

	groups := map[int]bool{}
	if table, tableErr := processTable(); tableErr == nil {
		for _, root := range roots {
			groups[root] = true
			for _, g := range processGroupDescendantsIn(table, root) {
				groups[g] = true
			}
		}
	} else {
		// No process table: still reap the groups we recorded, without the
		// descendant walk. Inability to walk is reported by the caller's own
		// survivor assertion, never read as "nothing survived".
		for _, root := range roots {
			groups[root] = true
		}
	}

	ordered := make([]int, 0, len(groups))
	for g := range groups {
		ordered = append(ordered, g)
	}
	sort.Ints(ordered)
	for _, g := range ordered {
		_ = processGroupKill(g)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		alive := false
		for _, g := range ordered {
			if processGroupAlive(g) {
				alive = true
				break
			}
		}
		if !alive {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
