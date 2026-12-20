//go:build darwin || linux

package processtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

const adhocDispatchRecoveryWorkflow = `process: {name: cli-fixture}
initial: first
states:
 - {name: first, executor_action: implement}
 - {name: second, executor_action: implement}
 - {name: in_progress}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: first, to: [second]}
 - {from: second, to: [done]}
 - {from: done, to: [in_progress]}
 - {from: in_progress, to: [done]}
gate_bindings:
 - {transition: {from: first, to: second}, gate: fixture_check, auto: true, on_unavailable: fail}
 - {transition: {from: second, to: done}, gate: fixture_check, auto: true, on_unavailable: fail}
gates: {fixture_check: {}}
`

// TestAdhocDispatchRecoveryRace proves the actual-use admission bootstrap can
// refuse a healthy dispatch because a read-only peer holds the WAL recovery
// locks while it rebuilds daemon.db's WAL index. The interleaving is a pipe
// rendezvous throughout: no test synchronization is a sleep.
//
// Current production is red: the zero-wait eligibility SELECT returns
// SQLITE_BUSY_RECOVERY (261) and the foreground CLI reports outcome=refused
// exit_code=2 with "database is locked (261)". The desired behaviour is that
// the dispatch completes once the peer's rebuild finishes.
func TestAdhocDispatchRecoveryRace(t *testing.T) {
	cliartifact.ParallelProcessParent(t)
	binary := buildEnrollmentWALOverlay(t)
	f := newEnrollmentFixtureExplicit(t)
	f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
	f.setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	f.setenv("GIT_CONFIG_NOSYSTEM", "1")
	f.setenv("WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS", "1")
	counterTrace := filepath.Join(t.TempDir(), "counter-trace")
	root := f.root

	// A real project fixture: git worktree plus the served workflow the
	// foreground service resolves. The engine and gate are the same synthetic
	// collaborators the enrollment overlays already drive.
	cliFixtureGit(t, root, "init", "-q", "-b", "main")
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	settingsWrite(t, filepath.Join(root, ".weft", "process.yaml"), adhocDispatchRecoveryWorkflow)
	settingsWrite(t, filepath.Join(root, "result.txt"), "initial\n")
	settingsWrite(t, filepath.Join(root, ".gitignore"), ".weft/\n")
	cliFixtureGit(t, root, "add", ".")
	cliFixtureGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "dispatch recovery fixture")

	// Seed a completed actual-use enrollment, then leave committed WAL behind a
	// child that is killed before it can checkpoint. No task or lease rows are
	// injected.
	f.seed(t)
	publisher := enrollmentChildExplicit(t, f.inputs, "enroll-wal-writer", root)
	pipe, err := publisher.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	input, err := publisher.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var publisherDiag bytes.Buffer
	publisher.Stderr = &publisherDiag
	if err = publisher.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = publisher.Process.Kill()
		_ = publisher.Wait()
		_ = input.Close()
	})
	var snapshot json.RawMessage
	if err = json.NewDecoder(pipe).Decode(&snapshot); err != nil {
		_ = publisher.Process.Kill()
		_ = publisher.Wait()
		t.Fatalf("committed WAL readiness: %v %s", err, publisherDiag.Bytes())
	}
	if err = publisher.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = publisher.Wait()
	_ = input.Close()
	dbPath := filepath.Join(root, ".weft", "daemon.db")
	if info, statErr := os.Stat(dbPath + "-wal"); statErr != nil || info.Size() == 0 {
		t.Fatalf("no committed WAL before dispatch: %v", statErr)
	}

	// (2) The real foreground ad hoc dispatch pauses after the wait-enabled
	// provenance probe closed and immediately before the zero-wait eligibility
	// read at admissionstore/bootstrapAdhocAuthority.
	dispatch := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALDispatchRecovery, Role: enrollmenttest.WALDispatch, CounterTrace: counterTrace})
	var openReport [2]byte
	if _, err = io.ReadFull(dispatch.Ready, openReport[:]); err != nil {
		t.Fatalf("dispatch open-connection report: %v", err)
	}
	openCount, openReadTx := int(openReport[0]), int(openReport[1])
	dispatch.expect(t, 'D')
	if openReadTx != 0 {
		t.Fatalf("dispatch held %d open read transaction(s) at the eligibility pause", openReadTx)
	}
	if openCount != 0 && openCount != 1 {
		t.Fatalf("dispatch held %d daemon.db connection(s) at the eligibility pause; want 0 (base) or 1 (pinned actual-use)", openCount)
	}

	// (3) Base production is proven, not assumed: the dispatching process
	// reported zero live daemon.db driver connections at its pause, the WAL
	// publisher is reaped, and no process on this host holds daemon.db,
	// daemon.db-wal or daemon.db-shm open. With no open handle, a missing or
	// stale -shm is a state SQLite legitimately meets on the next open and
	// rebuilds the index; removing it here cannot manufacture the recovery.
	// Reaped means Wait() completed: ProcessState is set. The publisher is
	// terminated with Process.Kill (SIGKILL on unix), so Exited() would never be
	// true; require the expected signal instead, which also catches an
	// unexpected normal exit.
	state := publisher.ProcessState
	if state == nil {
		t.Fatal("WAL publisher was not reaped before the handle-closure proof: Wait() did not complete")
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("WAL publisher was reaped but not by SIGKILL: state=%v sys=%v", state, state.Sys())
	}
	if openCount == 0 {
		assertNoDaemonDBHandles(t, dbPath)
		if err = os.Remove(dbPath + "-shm"); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	// The pinned actual-use connection keeps the peer from rebuilding; accept
	// either the recovery park ('R') or a plain exit (EOF).
	reader := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALHealthyRecovery, Role: enrollmenttest.WALRecoveryPeer})
	readerPaused := reader.event(t) == 'R'

	// (4) Resume the dispatch while the rebuild is in progress.
	dispatch.resume(t)

	// (6) Release the peer on the recorded dispatch event, never on elapsed
	// time. Current production exits immediately with the recorded 261; a fixed
	// wait-enabled reader first acknowledges the SQLite busy handler once.
	for {
		event := dispatch.event(t)
		if event == 0 {
			break
		}
		if event == 'H' {
			if readerPaused {
				reader.resume(t)
				readerPaused = false
			}
			dispatch.resume(t)
			continue
		}
		if event == 'D' {
			// A fixed bootstrap may re-enter the eligibility boundary; release it.
			dispatch.resume(t)
			continue
		}
		t.Fatalf("unexpected dispatch barrier event %q", event)
	}
	if readerPaused {
		reader.resume(t)
		reader.expect(t, 0)
	}
	if waitErr := reader.cmd.Wait(); waitErr != nil {
		t.Fatalf("recovery peer failed: %v %s", waitErr, reader.diag.Bytes())
	}
	dispatchErr := dispatch.cmd.Wait()
	cause := string(dispatch.cause())
	out := append([]byte(nil), dispatch.out.Bytes()...)
	stderr := append([]byte(nil), dispatch.diag.Bytes()...)
	if openCount == 1 {
		// Fixed behaviour: the pinned actual-use connection carries the
		// eligibility read and authority open; the dispatch must complete.
		if dispatchErr != nil {
			t.Fatalf("fixed bootstrap must complete with the pinned actual-use connection: err=%v cause=%q out=%q stderr=%q", dispatchErr, cause, out, stderr)
		}
		assertOwnershipTrace(t, counterTrace)
		t.Run("error_path_release", func(t *testing.T) {
			cliartifact.ParallelProcess(t)
			runDispatchFaultRelease(t, binary)
		})
		t.Run("after_eligibility_release", func(t *testing.T) {
			cliartifact.ParallelProcess(t)
			runDispatchFaultReleaseAt(t, binary, enrollmenttest.DispatchAfterEligibility, "eligibility")
		})
		t.Run("qualified_writer_start", func(t *testing.T) {
			cliartifact.ParallelProcess(t)
			runDispatchQualified(t, binary)
		})
		t.Run("guard_fd_controls", func(t *testing.T) {
			for _, mode := range []string{"live_other", "concurrent", "authority_open", "authority_closed", "closed_pending"} {
				t.Run(mode, func(t *testing.T) {
					cliartifact.ParallelProcess(t)
					probe := newEnrollmentFixtureExplicit(t)
					probe.seed(t)
					runGuardFDProbe(t, binary, mode, probe)
				})
			}
		})
		return
	}
	if dispatchErr == nil {
		// Desired behaviour: the dispatch completed once the rebuild finished.
		return
	}

	// (5) The refusal must be the specific eligibility read under WAL recovery,
	// not an unrelated fixture failure. The captured SQL leaf stack names the
	// metadata SELECT's caller and the actual-use bootstrap.
	if !strings.Contains(cause, "sqlite: 261") ||
		!strings.Contains(cause, "enrollmentEligibleQuery") ||
		!strings.Contains(cause, "bootstrapAdhocAuthority") {
		t.Fatalf("dispatch failed outside the eligibility WAL-recovery boundary: err=%v cause=%q out=%q stderr=%q", dispatchErr, cause, out, stderr)
	}
	if !bytes.Contains(out, []byte("outcome=refused")) ||
		!bytes.Contains(stderr, []byte("database is locked (261)")) {
		t.Fatalf("dispatch refusal did not surface through the CLI: out=%q stderr=%q cause=%q", out, stderr, cause)
	}
	// (7) Desired behaviour fails today.
	t.Fatalf("desired: ad hoc dispatch must complete once the peer WAL-index rebuild finishes; current production refused with database is locked (261) from enrollmentEligibleQuery reached via bootstrapAdhocAuthority; out=%q stderr=%q cause=%q", out, stderr, cause)
}

// runDispatchFaultRelease drives a deterministic error return after
// RetainEnrollmentReader succeeded: the overlay's GO_WEFT_DISPATCH_FAULT switch
// returns a synthetic error immediately after the provenance pre-step. The
// dispatch must fail with that sentinel (not the 261 defect), and the retained
// reader must be closed with no negative counter and no double close.
func runDispatchFaultRelease(t *testing.T, binary string) {
	t.Helper()
	runDispatchFaultReleaseAt(t, binary, enrollmenttest.DispatchAfterProvenance, "provenance")
}

func runDispatchFaultReleaseAt(t *testing.T, binary string, fault enrollmenttest.DispatchFault, boundary string) {
	t.Helper()
	f := newEnrollmentFixtureExplicit(t)
	f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
	f.setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	f.setenv("GIT_CONFIG_NOSYSTEM", "1")
	f.setenv("WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS", "1")
	counterTrace := filepath.Join(t.TempDir(), "fault-counter-trace")
	root := f.root
	cliFixtureGit(t, root, "init", "-q", "-b", "main")
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	settingsWrite(t, filepath.Join(root, ".weft", "process.yaml"), adhocDispatchRecoveryWorkflow)
	settingsWrite(t, filepath.Join(root, "result.txt"), "initial\n")
	settingsWrite(t, filepath.Join(root, ".gitignore"), ".weft/\n")
	cliFixtureGit(t, root, "add", ".")
	cliFixtureGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fault fixture")
	f.seed(t)
	dispatch := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALDispatchRecovery, Role: enrollmenttest.WALDispatch, CounterTrace: counterTrace, Dispatch: fault})
	if fault == enrollmenttest.DispatchAfterEligibility {
		var counters [2]byte
		if _, err := io.ReadFull(dispatch.Ready, counters[:]); err != nil {
			t.Fatalf("eligibility rendezvous counters: %v", err)
		}
		dispatch.expect(t, 'D')
		dispatch.resume(t)
	}
	_ = dispatch.cmd.Wait()
	if dispatch.cmd.ProcessState == nil || dispatch.cmd.ProcessState.Success() {
		t.Fatalf("fault dispatch should have failed: state=%v stderr=%q", dispatch.cmd.ProcessState, dispatch.diag.Bytes())
	}
	failure := string(dispatch.cause()) + dispatch.diag.String()
	if !strings.Contains(failure, "adhoc dispatch recovery fault after "+boundary) {
		t.Fatalf("fault dispatch did not fail with the injected sentinel: cause=%q stderr=%q", dispatch.cause(), dispatch.diag.Bytes())
	}
	if strings.Contains(failure, "database is locked (261)") || strings.Contains(failure, "sqlite: 261") {
		t.Fatalf("fault dispatch surfaced the 261 defect instead of the injected fault: cause=%q stderr=%q", dispatch.cause(), dispatch.diag.Bytes())
	}
	assertOwnershipErrorClosed(t, counterTrace)
}

// runDispatchQualified drives the actual-use qualified branch deterministically:
// the overlay's GO_WEFT_DISPATCH_QUALIFIED switch makes the `:49` locator probe
// return a qualified *adhocBootstrapProbeError, so the retained reader exists
// and initializeAdhocAttached runs. It asserts the pre-initializer qualified
// release marker precedes writer_start, the retained reader is gone at the
// writer start, and the dispatch completes (the qualified initializer is an
// idempotent recheck of an already-enrolled journal, so success is the expected
// end state).
func runDispatchQualified(t *testing.T, binary string) {
	t.Helper()
	f := newEnrollmentFixtureExplicit(t)
	f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
	f.setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	f.setenv("GIT_CONFIG_NOSYSTEM", "1")
	f.setenv("WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS", "1")
	counterTrace := filepath.Join(t.TempDir(), "qualified-counter-trace")
	root := f.root
	cliFixtureGit(t, root, "init", "-q", "-b", "main")
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	settingsWrite(t, filepath.Join(root, ".weft", "process.yaml"), adhocDispatchRecoveryWorkflow)
	settingsWrite(t, filepath.Join(root, "result.txt"), "initial\n")
	settingsWrite(t, filepath.Join(root, ".gitignore"), ".weft/\n")
	cliFixtureGit(t, root, "add", ".")
	cliFixtureGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "qualified fixture")
	f.seed(t)
	dispatch := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALDispatchRecovery, Role: enrollmenttest.WALDispatch, CounterTrace: counterTrace, Dispatch: enrollmenttest.DispatchQualified})
	// The qualified path releases the retained reader and goes straight to the
	// writer. The unqualified eligibility path sends two counters and then D.
	var rendezvous [3]byte
	n, readErr := io.ReadFull(dispatch.Ready, rendezvous[:])
	if n == len(rendezvous) && rendezvous[2] == 'D' {
		t.Fatal("qualified dispatch entered the unqualified eligibility rendezvous")
	}
	if n != 0 || !errors.Is(readErr, io.EOF) {
		t.Fatalf("unexpected qualified dispatch barrier: read=%d frame=%q err=%v", n, rendezvous, readErr)
	}
	_ = dispatch.cmd.Wait()
	if dispatch.cmd.ProcessState == nil || !dispatch.cmd.ProcessState.Success() {
		t.Fatalf("qualified dispatch must complete: state=%v stdout=%q stderr=%q cause=%q", dispatch.cmd.ProcessState, dispatch.out.Bytes(), dispatch.diag.Bytes(), dispatch.cause())
	}
	if !bytes.Contains(dispatch.out.Bytes(), []byte("outcome=completed")) {
		t.Fatalf("qualified dispatch did not report completion: stdout=%q stderr=%q", dispatch.out.Bytes(), dispatch.diag.Bytes())
	}
	stages := counterTraceStages(t, counterTrace)
	released, start := -1, -1
	for i, stage := range stages {
		if stage == "retained_released_qualified" && released < 0 {
			released = i
		}
		if stage == "writer_start" && start < 0 {
			start = i
		}
	}
	if released < 0 || start < 0 {
		t.Fatalf("qualified trace missing retained_released_qualified/writer_start: %v", stages)
	}
	if released >= start {
		t.Fatalf("retained_released_qualified (%d) must precede writer_start (%d): %v", released, start, stages)
	}
	samples := parseCounterTrace(t, counterTrace)
	if samples["writer_start"].retained != 0 {
		t.Fatalf("retained reader live at the qualified writer start: %+v", samples)
	}
	if samples["writer_start"].tx != 0 {
		t.Fatalf("open read transaction at the qualified writer start: %+v", samples)
	}
	if authority := guardAuthorityCount(t, counterTrace); authority < 1 {
		t.Fatalf("guard saw no authority-owned daemon.db connection; attribution failed: authority=%d", authority)
	}
}

// runGuardFDProbe spawns the overlay binary's TestAdhocGuardFDProbe and asserts
// each mode's distinct outcome. The probe records capture/guard traces so the
// parent can check which fd and state the guard acted on.
func runGuardFDProbe(t *testing.T, binary, mode string, f explicitEnrollmentFixture) {
	t.Helper()
	ready, readyChild, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	releaseChild, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ready.Close()
		_ = release.Close()
		_ = readyChild.Close()
		_ = releaseChild.Close()
	})
	trace := filepath.Join(t.TempDir(), "guard-trace")
	capture := filepath.Join(t.TempDir(), "capture-trace")
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestAdhocGuardFDProbe$")
	cmd.Dir = f.root
	cmd.Env = f.inputs.Environ()
	cmd.ExtraFiles = []*os.File{readyChild, releaseChild}
	enrollmenttest.ApplyWALFault(t, cmd, enrollmenttest.WALFault{
		Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALDispatchRecovery,
		FDGuard: enrollmenttest.FDGuardMode(mode), GuardDB: filepath.Join(f.root, ".weft", "daemon.db"),
		CounterTrace: trace, CaptureTrace: capture,
	})
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = readyChild.Close()
	_ = releaseChild.Close()
	if err = ready.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if mode == "concurrent" {
		var b [1]byte
		if _, err = io.ReadFull(ready, b[:]); err != nil {
			t.Fatalf("concurrent rendezvous: %v stderr=%q", err, stderr.String())
		}
		if b[0] != 'A' {
			t.Fatalf("concurrent rendezvous stage %q", b[0])
		}
		if _, err = release.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	err = cmd.Wait()
	captures := parseCaptureTrace(t, capture)
	authorityFDs := map[int]bool{}
	var rawCaptures []captureEntry
	for _, c := range captures {
		if c.state == "live-authority" {
			authorityFDs[c.fd] = true
		}
		// Select the raw probe connection's OWN capture by its open site, never
		// by its state. Mutation (d) leaves a stale live-authority tag on the
		// reused fd, so a state filter would drop this capture and the control
		// would fail on bookkeeping instead of on what the guard did.
		if mode == "concurrent" {
			if strings.Contains(c.site, "enrollmentGuardProbeRawOpen") {
				rawCaptures = append(rawCaptures, c)
			}
		} else if strings.Contains(c.site, "TestAdhocGuardFDProbe") {
			rawCaptures = append(rawCaptures, c)
		}
	}
	guardTrace := readTrace(t, trace)
	switch mode {
	case "authority_open":
		if err != nil {
			t.Fatalf("authority_open must not panic: %v stderr=%q", err, stderr.String())
		}
		if len(authorityFDs) == 0 {
			t.Fatalf("authority_open captured no authority-owned fd: %v", captures)
		}
		if !strings.Contains(guardTrace, "state=live-authority") {
			t.Fatalf("authority_open guard trace missing live-authority: %s", guardTrace)
		}
		if guardAuthorityCount(t, trace) < 1 {
			t.Fatalf("authority_open guard authority<1: %s", guardTrace)
		}
	case "closed_pending":
		if err != nil {
			t.Fatalf("closed_pending must not panic: %v stderr=%q", err, stderr.String())
		}
		if !strings.Contains(guardTrace, "state=closed-pending") {
			t.Fatalf("closed_pending parked fd not recorded: captures=%v guard=%s", captures, guardTrace)
		}
	case "live_other", "concurrent", "authority_closed":
		// Ordered assertions: identify exactly one raw capture, then (for
		// authority_closed) require it to be the reused authority fd, then
		// require the capture's own state to be live-other, and only then
		// require the guard's live-other panic naming that fd. Under mutation
		// (d) the first two hold and the state assertion fails, so the control
		// reports the stale tag rather than an empty fd set.
		if len(rawCaptures) != 1 {
			t.Fatalf("%s want exactly one raw probe capture, got %v (captures=%v)", mode, rawCaptures, captures)
		}
		raw := rawCaptures[0]
		if mode == "authority_closed" && !authorityFDs[raw.fd] {
			t.Fatalf("authority_closed raw fd %d did not reuse an authority fd %v (captures=%v)", raw.fd, authorityFDs, captures)
		}
		if raw.state != "live-other" {
			t.Fatalf("raw probe capture state=%s, want live-other (raw=%+v captures=%v)", raw.state, raw, captures)
		}
		assertLiveOtherPanic(t, mode, err, stderr.String(), []int{raw.fd}, authorityFDs, mode != "authority_closed")
	default:
		t.Fatalf("unknown guard probe mode %q", mode)
	}
}

func assertLiveOtherPanic(t *testing.T, mode string, err error, stderr string, rawFDs []int, authorityFDs map[int]bool, requireNotAuthority bool) {
	t.Helper()
	if err == nil {
		t.Fatalf("guard probe %s did not panic: stderr=%q", mode, stderr)
	}
	if !strings.Contains(stderr, "state=live-other") {
		t.Fatalf("guard probe %s panic not live-other: stderr=%q", mode, stderr)
	}
	if len(rawFDs) == 0 {
		t.Fatalf("guard probe %s captured no raw live-other fd: stderr=%q", mode, stderr)
	}
	matched := false
	for _, fd := range rawFDs {
		if strings.Contains(stderr, fmt.Sprintf("fd=%d ino=", fd)) {
			matched = true
		}
		if requireNotAuthority && authorityFDs[fd] {
			t.Fatalf("guard probe %s raw fd %d is also an authority fd: %v", mode, fd, authorityFDs)
		}
	}
	if !matched {
		t.Fatalf("guard probe %s panic fd not among raw fds %v: stderr=%q", mode, rawFDs, stderr)
	}
}

type captureEntry struct {
	fd, ino int
	state   string
	site    string
}

func parseCaptureTrace(t *testing.T, path string) []captureEntry {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []captureEntry
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[0] != "capture" {
			continue
		}
		var e captureEntry
		for _, field := range fields[1:] {
			switch {
			case strings.HasPrefix(field, "fd="):
				e.fd, _ = strconv.Atoi(strings.TrimPrefix(field, "fd="))
			case strings.HasPrefix(field, "ino="):
				e.ino, _ = strconv.Atoi(strings.TrimPrefix(field, "ino="))
			case strings.HasPrefix(field, "state="):
				e.state = strings.TrimPrefix(field, "state=")
			case strings.HasPrefix(field, "site="):
				e.site = strings.TrimPrefix(field, "site=")
			}
		}
		out = append(out, e)
	}
	return out
}

func readTrace(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(raw)
}

func counterTraceStages(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("counter trace: %v", err)
	}
	var stages []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		stages = append(stages, fields[0])
	}
	return stages
}

type counterSample struct{ conn, tx, retained int }

// guardAuthorityCount reads the last guard trace line (the fd guard's O-release
// sample) and returns its authority-owned connection count.
func guardAuthorityCount(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("counter trace: %v", err)
	}
	count := -1
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if !strings.HasPrefix(line, "guard ") {
			continue
		}
		for _, field := range strings.Fields(line) {
			if strings.HasPrefix(field, "authority=") {
				n, convErr := strconv.Atoi(strings.TrimPrefix(field, "authority="))
				if convErr != nil {
					t.Fatalf("bad guard authority field %q", line)
				}
				count = n
			}
		}
	}
	return count
}

func parseCounterTrace(t *testing.T, path string) map[string]counterSample {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("counter trace: %v", err)
	}
	samples := map[string]counterSample{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.HasPrefix(line, "guard ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 4 || !strings.HasPrefix(fields[1], "conn=") || !strings.HasPrefix(fields[2], "tx=") || !strings.HasPrefix(fields[3], "retained=") {
			t.Fatalf("malformed counter sample %q in %s", line, raw)
		}
		conn, connErr := strconv.Atoi(strings.TrimPrefix(fields[1], "conn="))
		tx, txErr := strconv.Atoi(strings.TrimPrefix(fields[2], "tx="))
		retained, retainedErr := strconv.Atoi(strings.TrimPrefix(fields[3], "retained="))
		if connErr != nil || txErr != nil || retainedErr != nil || conn < 0 || tx < 0 || retained < 0 {
			t.Fatalf("invalid counter sample %q in %s", line, raw)
		}
		samples[fields[0]] = counterSample{conn: conn, tx: tx, retained: retained}
	}
	return samples
}

// assertOwnershipTrace proves the pinned actual-use connection from the overlay
// counters sampled by the dispatch child: exactly one retained reader after the
// provenance probe, at the eligibility read, and at the authority open; zero
// open read transactions at every sample; and a retained-release sample with no
// live retained reader. The success path keeps the authority Store writer, so
// the release sample's daemon.db connection count is not required to be zero;
// the retained count is.
func assertOwnershipTrace(t *testing.T, path string) {
	t.Helper()
	samples := parseCounterTrace(t, path)
	for _, stage := range []string{"post_provenance", "eligibility", "authority_open", "retained_released"} {
		if _, ok := samples[stage]; !ok {
			t.Fatalf("missing ownership sample %q", stage)
		}
	}
	for _, stage := range []string{"post_provenance", "eligibility", "authority_open"} {
		if samples[stage].conn < 1 {
			t.Fatalf("%s held no daemon.db connection: %+v", stage, samples)
		}
		if samples[stage].retained != 1 {
			t.Fatalf("%s did not hold exactly one retained reader: %+v", stage, samples)
		}
	}
	if samples["retained_released"].retained != 0 {
		t.Fatalf("retained reader live after release: %+v", samples)
	}
	for stage, sample := range samples {
		if sample.tx != 0 {
			t.Fatalf("open read transaction at %s: %+v", stage, samples)
		}
	}
}

// assertOwnershipErrorClosed requires the error path to leave no daemon.db
// connection open and no live retained reader after the final release.
func assertOwnershipErrorClosed(t *testing.T, path string) {
	t.Helper()
	samples := parseCounterTrace(t, path)
	if samples["post_provenance"].conn < 1 || samples["post_provenance"].retained != 1 {
		t.Fatalf("provenance probe held no pinned connection before the fault: %+v", samples)
	}
	released, ok := samples["retained_released"]
	if !ok {
		t.Fatalf("missing retained_released sample after the fault: %+v", samples)
	}
	if released.conn != 0 {
		t.Fatalf("daemon.db connection not closed after the error return: %+v", samples)
	}
	if released.tx != 0 || released.retained != 0 {
		t.Fatalf("read transaction or retained reader live at the error release: %+v", samples)
	}
}

// assertNoDaemonDBHandles fails when any process holds dbPath or either WAL
// sidecar open. It is an OS-level check, never an assumption from the fixture.
func assertNoDaemonDBHandles(t *testing.T, dbPath string) {
	t.Helper()
	paths := []string{dbPath, dbPath + "-wal", dbPath + "-shm"}
	switch runtime.GOOS {
	case "darwin":
		bin, err := exec.LookPath("lsof")
		if err != nil {
			if _, statErr := os.Stat("/usr/sbin/lsof"); statErr != nil {
				t.Skip("lsof unavailable: OS-level open-handle check cannot run")
			}
			bin = "/usr/sbin/lsof"
		}
		out, runErr := exec.CommandContext(t.Context(), bin, append([]string{"-nP", "-F", "pcn"}, paths...)...).Output()
		if runErr != nil {
			var exitErr *exec.ExitError
			if !errors.As(runErr, &exitErr) || exitErr.ExitCode() != 1 {
				t.Fatalf("lsof open-handle check: %v", runErr)
			}
		}
		if holders := lsofHolders(out); len(holders) > 0 {
			t.Fatalf("daemon.db is open at the eligibility pause: %s", strings.Join(holders, "; "))
		}
	case "linux":
		if _, err := os.Stat("/proc"); err != nil {
			t.Skip("procfs unavailable: OS-level open-handle check cannot run")
		}
		if holders := procHolders(paths); len(holders) > 0 {
			t.Fatalf("daemon.db is open at the eligibility pause: %s", strings.Join(holders, "; "))
		}
	default:
		t.Skip("OS-level open-handle check is unavailable on " + runtime.GOOS)
	}
}

func lsofHolders(out []byte) []string {
	var holders []string
	pid, command := "", ""
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			pid = line[1:]
		case 'c':
			command = line[1:]
		case 'n':
			holders = append(holders, fmt.Sprintf("pid=%s cmd=%s file=%s", pid, command, line[1:]))
		}
	}
	return holders
}

func procHolders(paths []string) []string {
	targets := make(map[string]bool, len(paths))
	for _, path := range paths {
		targets[path] = true
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var holders []string
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		fdDir := filepath.Join("/proc", entry.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			link = strings.TrimSuffix(link, " (deleted)")
			if !targets[link] {
				continue
			}
			command := ""
			if raw, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "comm")); err == nil {
				command = strings.TrimSpace(string(raw))
			}
			holders = append(holders, fmt.Sprintf("pid=%d cmd=%s file=%s", pid, command, link))
		}
	}
	return holders
}
