package e2eutil

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"testing"
	"time"
)

// Process-group lifecycle for e2e fixtures.
//
// The problem this exists to solve: exec.CommandContext's default cancel is
// Process.Kill(), which signals ONLY the direct child. A fixture binary that
// spawns descendants (weft worker -> plugin child + engine child -> shell
// grandchildren) has those descendants reparented to launchd/init when the
// leader dies, and they keep running — and keep writing to the fixture's files
// and pipes — AFTER the test believed the process was stopped. That makes the
// "worker stopped" barrier a lie and produces exactly the flakes this lane
// exists to remove.
//
// Two independent escape routes have to be closed, and closing only one is not
// enough:
//
//   - The leader's own process group (created by StartInProcessGroup's Setpgid)
//     contains the plugin child and anything else that did not change group.
//     A SIGTERM/SIGKILL to -pgid reaches all of it.
//   - CLI engine children are deliberately started in a FRESH process group by
//     production (core/execproc/execproc_unix.go sets Setpgid so it can
//     group-kill them on cancel). That group is NOT reachable by a signal to
//     the leader's group, so the engine child and everything it forks must be
//     discovered by walking the process tree and stopped separately.
//
// StopProcessGroup fails CLOSED: if it cannot evaluate the process table it
// reports an error rather than returning success having proven nothing.
//
// Honest reach: a descendant that escapes both the tree and every group it
// inherited (a deliberate setsid/double-fork daemon) is not covered, and
// neither is a platform with no process groups. Those limits are reported, not
// claimed.

const (
	// processGroupTermTimeout bounds the graceful SIGTERM phase: how long the
	// leader gets to run its own teardown before the group is SIGKILLed.
	processGroupTermTimeout = 5 * time.Second
	// processGroupKillTimeout bounds the wait for the leader to be reaped after
	// the group SIGKILL.
	processGroupKillTimeout = 5 * time.Second
	// processGroupDrainTimeout bounds how long StopProcessGroup waits for every
	// group to become empty (kill(-pgid, 0) == ESRCH) after the signals. A
	// surviving descendant is a real failure, so the deadline is generous; it is
	// bounded, never an unbounded sleep.
	processGroupDrainTimeout = 10 * time.Second
	// processGroupPollInterval is the emptiness poll cadence.
	processGroupPollInterval = 25 * time.Millisecond
)

// processInfo is one row of the ps table, reduced to the fields the process-tree
// walk and the survivor report need. Shared across platforms so the tree walk and
// the zombie classification have one definition.
type processInfo struct {
	ppid    int
	pgid    int
	state   string
	command string
}

// zombie reports whether this process has exited and is only awaiting reaping.
// ps reports those with a Z state and a `<defunct>` command; such a process
// cannot run, write, or hold a pipe open, so it must not be counted as a
// survivor. Measured on macOS: a killed-but-unreaped child shows as
// `state=ZN command=<defunct>` and still answers kill(pid, 0).
func (p processInfo) zombie() bool { return strings.HasPrefix(p.state, "Z") }

// errProcessGroupsUnsupported reports that this platform has no process-group
// concept at all (as opposed to a process table that is temporarily
// unavailable). The distinction matters: a failed evaluation is an error, while
// a platform limitation is documented and reported as a limitation.
var errProcessGroupsUnsupported = errors.New("process groups unsupported on this platform")

// StartInProcessGroup starts cmd in its own process group and begins reaping it.
// Stdout/Stderr/Env/Dir must already be set on cmd.
//
// If a watchdog is active for this test process (see watchdog.go), the new
// group is recorded there so an out-of-band kill (a `go test -timeout` panic
// that skips t.Cleanup) still reaps it and its descendants.
//
// It returns:
//   - exited: closed when cmd.Wait returns (a CLOSED channel, not a send, so a
//     caller that already observed the exit cannot deadlock on a second read);
//   - waitErr: reports cmd.Wait's error, safe to call after <-exited;
//   - err: any Start error.
//
// On platforms without process groups the returned stopper still works, but it
// kills only the direct child — the descendant guarantee is a Unix property and
// StopProcessGroup reports that rather than pretending otherwise.
func StartInProcessGroup(cmd *exec.Cmd) (exited <-chan struct{}, waitErr func() error, err error) {
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	if err := validateOwnedID("spawned process PID/group", cmd.Process.Pid); err != nil {
		return nil, nil, err
	}
	RecordDaemonGroup(cmd.Process.Pid)
	done := make(chan struct{})
	var waitResult error
	waited := make(chan struct{})
	go func() {
		waitResult = cmd.Wait()
		close(waited)
		close(done)
	}()
	return done, func() error { <-waited; return waitResult }, nil
}

// StopProcessGroup stops cmd's whole process tree and returns only once nothing
// it spawned is left alive. It is idempotent at the call site (callers guard
// with sync.Once); it must not be called before StartInProcessGroup.
//
// Phase 1 SIGTERMs the leader's process group (graceful: the fixture reaches its
// own signal handling, e.g. weft's SIGTERM -> pluginMgr.Close path), waits a
// bounded 5s, then SIGKILLs that group. If the leader is STILL alive when that
// grace expires the tree is re-walked immediately before the SIGKILL and any
// groups spawned in the meantime are unioned in — a single pre-signal snapshot
// would miss descendants created during the grace.
//
// Phase 2 stops the escaped groups discovered by the walk: SIGTERM all, bounded
// grace, then SIGKILL whatever remains.
//
// Phase 3 is the proof: poll until the leader's group and every escaped group
// are empty (kill(-pgid, 0) == ESRCH). If any survives the deadline it
// t.Errorf's, naming the survivors with their command lines. If the process
// table cannot be read at either walk, the escaped groups are unknown and
// StopProcessGroup t.Errorf's — inability to evaluate is not a pass.
func StopProcessGroup(t *testing.T, cmd *exec.Cmd, exited <-chan struct{}) {
	t.Helper()
	if cmd.Process == nil {
		return
	}
	leaderPid := cmd.Process.Pid // == pgid because StartInProcessGroup used Setpgid
	if err := validateOwnedID("stop process PID/group", leaderPid); err != nil {
		t.Error(err)
		return
	}

	escapedGroups, err := processGroupDescendants(leaderPid)
	if err != nil {
		reportEscapedGroupDiscoveryFailure(t, leaderPid, "before stop", err)
		escapedGroups = nil
	}

	// Phase 1: graceful stop of the leader's group.
	if termErr := processGroupTerminate(leaderPid); termErr != nil {
		// Signals unavailable on this platform, or the group is already gone.
		// Fall back to the direct child so non-Unix callers keep today's
		// behavior.
		if killErr := cmd.Process.Kill(); killErr != nil {
			t.Logf("stop process tree %d: group terminate: %v; direct kill: %v", leaderPid, termErr, killErr)
		}
	}
	select {
	case <-exited:
	case <-time.After(processGroupTermTimeout):
		// The leader outlived the grace, so it may have spawned more
		// descendants since the first walk. Re-walk RIGHT BEFORE the SIGKILL
		// and union, so those groups are not silently missed.
		if more, walkErr := processGroupDescendants(leaderPid); walkErr != nil {
			reportEscapedGroupDiscoveryFailure(t, leaderPid, "after SIGTERM grace", walkErr)
		} else {
			escapedGroups = unionGroups(escapedGroups, more)
		}
		if killErr := processGroupKill(leaderPid); killErr != nil {
			t.Logf("stop process tree %d: group SIGKILL: %v", leaderPid, killErr)
		}
		select {
		case <-exited:
		case <-time.After(processGroupKillTimeout):
			t.Logf("stop process tree %d: leader not reaped %s after group SIGKILL", leaderPid, processGroupKillTimeout)
		}
	}

	// Phase 2: the escaped descendant groups. SIGTERM all, give them the same
	// bounded grace, then SIGKILL whatever is left.
	for _, g := range escapedGroups {
		_ = processGroupTerminate(g)
	}
	// The SIGKILL sweep covers the leader's group too: a leader that exited
	// within its grace never reached the phase-1 SIGKILL, so a member of its
	// group that ignored SIGTERM would otherwise only be waited on, never killed.
	allGroups := append([]int{leaderPid}, escapedGroups...)
	graceDeadline := time.Now().Add(processGroupTermTimeout)
	for time.Now().Before(graceDeadline) && anyProcessGroupAlive(allGroups) {
		time.Sleep(processGroupPollInterval)
	}
	for _, g := range allGroups {
		if processGroupAlive(g) {
			_ = processGroupKill(g)
		}
	}

	// Phase 3: prove the tree is empty.
	deadline := time.Now().Add(processGroupDrainTimeout)
	for {
		if !anyProcessGroupAlive(allGroups) {
			// The group is provably stopped, so UNRECORD it: the watchdog must
			// not reap a pgid this run already cleaned up. On a busy shared
			// machine that id can be recycled by an unrelated process before a
			// later timeout kill, and reaping it would kill a group we never
			// started. Survivors stay recorded (the t.Errorf branch below), so
			// the watchdog still covers a group that outlives this stop.
			UnrecordDaemonGroup(leaderPid)
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("stop process tree %d: group(s) still live %s after SIGTERM+SIGKILL; survivors: %s",
				leaderPid, processGroupDrainTimeout, processGroupSurvivorsDesc(allGroups))
			return
		}
		time.Sleep(processGroupPollInterval)
	}
}

// reportEscapedGroupDiscoveryFailure distinguishes a platform that has no
// process groups (documented as a limitation) from a process table we could not
// read (an error: the escaped-group stop did not run and nothing about those
// groups was proven).
func reportEscapedGroupDiscoveryFailure(t *testing.T, leaderPid int, when string, err error) {
	t.Helper()
	if errors.Is(err, errProcessGroupsUnsupported) {
		t.Logf("stop process tree %d: %s: %v; only the direct child was signalled", leaderPid, when, err)
		return
	}
	t.Errorf("stop process tree %d: %s: cannot enumerate escaped descendant groups: %v — the escaped-group stop could not run and no descendant was proven gone",
		leaderPid, when, err)
}

func unionGroups(a, b []int) []int {
	seen := make(map[int]bool, len(a)+len(b))
	out := make([]int, 0, len(a)+len(b))
	for _, g := range append(append([]int(nil), a...), b...) {
		if seen[g] {
			continue
		}
		seen[g] = true
		out = append(out, g)
	}
	sort.Ints(out)
	return out
}

func anyProcessGroupAlive(groups []int) bool {
	for _, g := range groups {
		if processGroupAlive(g) {
			return true
		}
	}
	return false
}

// processGroupDescendants returns the distinct process-group ids of every
// process-tree descendant of root, excluding root's own group. These are the
// escaped groups (a CLI engine child started with Setpgid lands here) and must be
// discovered BEFORE root is signalled, because the tree is only walkable while
// the leader lives.
//
// An unreadable process table is returned as an error, never as an empty list:
// "no escaped groups" and "could not look" must not be the same answer.
func processGroupDescendants(root int) ([]int, error) {
	if err := validateOwnedID("descendant root PID", root); err != nil {
		return nil, err
	}
	table, err := processTable()
	if err != nil {
		return nil, err
	}
	return processGroupDescendantsIn(table, root), nil
}

// processGroupDescendantsIn is processGroupDescendants over an ALREADY-SNAPSHOTTED
// table. The watchdog walks several roots against one snapshot so a descendant is
// not lost when killing one root reparents its children and the parent edge
// disappears before a later root's walk.
func processGroupDescendantsIn(table map[int]processInfo, root int) []int {
	if err := validateOwnedID("descendant root PID", root); err != nil {
		panic(err)
	}
	ownGroup := table[root].pgid
	if ownGroup == 0 {
		ownGroup = root
	}
	seen := map[int]bool{ownGroup: true}
	var groups []int
	for _, pid := range descendantPids(table, root) {
		g := table[pid].pgid
		if g <= 1 || seen[g] {
			continue
		}
		seen[g] = true
		groups = append(groups, g)
	}
	sort.Ints(groups)
	return groups
}

// processGroupSurvivorsDesc lists the live members of the given groups, for the
// failure message. Best-effort: it runs only after emptiness has already been
// disproven by kill(-pgid, 0), so a ps failure here is reported inline rather
// than masking the primary emptiness error.
func processGroupSurvivorsDesc(groups []int) string {
	table, err := processTable()
	if err != nil {
		return fmt.Sprintf("(ps failed: %v)", err)
	}
	var out []string
	for _, g := range groups {
		for pid, info := range table {
			if info.pgid == g && !info.zombie() {
				out = append(out, fmt.Sprintf("pgid=%d pid=%d ppid=%d cmd=%q", g, pid, info.ppid, info.command))
			}
		}
	}
	if len(out) == 0 {
		return "(none found by ps; the group may have just drained)"
	}
	sort.Strings(out)
	return strings.Join(out, "; ")
}

// PidAlive reports whether a single pid still exists. Use this — not a
// process-group probe — to ask "did this specific descendant survive?"; a
// group check takes a GROUP id and answers a different question for a
// non-leader pid.
func PidAlive(pid int) bool { return pidAlive(pid) }

// ProcessCommand returns the full command line of pid. found is false when the
// pid is not in the process table (it exited), which is distinct from an empty
// command line; err reports an unreadable process table. Callers that guard
// against pid reuse must compare the returned command against what they
// observed earlier, and must treat err as a failed check rather than a pass.
func ProcessCommand(pid int) (command string, found bool, err error) {
	table, tableErr := processTable()
	if tableErr != nil {
		return "", false, tableErr
	}
	info, ok := table[pid]
	if !ok {
		return "", false, nil
	}
	return info.command, true, nil
}

// crashProcessTree SIGKILLs a leader's process group and every group its
// descendants moved into, from one process-table snapshot, with no grace. The
// caller's own group is never signalled.
func crashProcessTree(leader int) error {
	table, err := processTable()
	if err != nil {
		return err
	}
	own := table[os.Getpid()].pgid
	groups := []int{leader}
	for _, pid := range descendantPids(table, leader) {
		if g := table[pid].pgid; g > 1 && g != own {
			groups = append(groups, g)
		}
	}
	var errs error
	for _, g := range unionGroups(groups, nil) {
		errs = errors.Join(errs, processGroupKill(g))
	}
	return errs
}

// DescendantPids returns every process-tree descendant of root, sorted, or an
// error when the process table could not be read (never an empty list, which a
// caller would read as "nothing survived").
//
// It is the world-agnostic probe for "did anything the fixture spawned
// survive?": it reads live parent links, so it works on an UNFIXED fixture too
// (whose descendants sit in the test's group, not a fixture group). After the
// leader dies its survivors are reparented, so a post-stop snapshot is expected
// to be empty — pair this with a PRE-stop snapshot and liveness checks on those
// pids.
func DescendantPids(root int) ([]int, error) {
	table, err := processTable()
	if err != nil {
		return nil, err
	}
	out := descendantPids(table, root)
	sort.Ints(out)
	return out, nil
}

// descendantPids walks the parent links in a ps table from root. Kept separate
// from DescendantPids so the group-discovery path can reuse one snapshot instead
// of racing a fresh ps.
func descendantPids(table map[int]processInfo, root int) []int {
	children := make(map[int][]int, len(table))
	for pid, info := range table {
		children[info.ppid] = append(children[info.ppid], pid)
	}
	var out []int
	stack := []int{root}
	seen := map[int]bool{root: true}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, child := range children[cur] {
			if seen[child] {
				continue
			}
			seen[child] = true
			out = append(out, child)
			stack = append(stack, child)
		}
	}
	return out
}
