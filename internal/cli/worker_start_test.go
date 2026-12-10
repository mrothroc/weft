package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// withTempRuntimeRegistry points newRuntimeRegistry at a temp-dir registry for
// the duration of a test and returns it. Keeps tests off the real
// ~/.weft/runtime/workers.
func withTempRuntimeRegistry(t *testing.T) *runtimeregistry.Registry {
	t.Helper()
	reg, err := runtimeregistry.NewAt(t.TempDir())
	if err != nil {
		t.Fatalf("runtimeregistry.NewAt: %v", err)
	}
	orig := newRuntimeRegistry
	newRuntimeRegistry = func(runtimepath.Inputs) (*runtimeregistry.Registry, error) { return reg, nil }
	t.Cleanup(func() { newRuntimeRegistry = orig })
	return reg
}

// flagArgValue returns the value following name in an argv slice (the child
// re-exec args), or "".
func flagArgValue(args []string, name string) string {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

// TestNewWorkerIdentity_PresetID verifies the preset id becomes the identity's
// WorkerID, while an empty preset keeps the historical random-per-process id.
func TestNewWorkerIdentity_PresetID(t *testing.T) {

	const preset = "worker-preset-abc123"
	if got := capacityTestIdentity(t, "", preset).WorkerID; got != preset {
		t.Fatalf("preset id: WorkerID = %q, want %q", got, preset)
	}

	a := capacityTestIdentity(t, "", "").WorkerID
	b := capacityTestIdentity(t, "", "").WorkerID
	if a == "" {
		t.Fatal("empty preset must still generate a non-empty worker id")
	}
	if a == b {
		t.Fatalf("empty preset must generate distinct random ids, got %q twice", a)
	}
}

// TestDupTo_NoOpOnEqualFds asserts the equal-fd guard: dup3 (linux) returns
// EINVAL for equal fds, so dupTo must short-circuit. darwin tolerates it but we
// keep the guard uniform.
func TestDupTo_NoOpOnEqualFds(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skipf("fd redirect is only supported on darwin/linux (GOOS=%s)", runtime.GOOS)
	}
	if err := dupTo(5, 5); err != nil {
		t.Fatalf("dupTo(5,5) should be a no-op, got %v", err)
	}
}

// TestWriteSelfEntry_RecordsIdentityAndMode checks writeSelfEntry stamps the
// current process's pid + mode and, on a platform with a working identity probe,
// the same-source start-time and exe the roster later verifies against.
func TestWriteSelfEntry_RecordsIdentityAndMode(t *testing.T) {
	reg := withTempRuntimeRegistry(t)

	const id = "worker-self-entry-1"
	if err := writeSelfEntry(reg, id, runtimeregistry.ModeForeground, ""); err != nil {
		t.Fatalf("writeSelfEntry: %v", err)
	}
	e, err := reg.Read(id)
	if err != nil {
		t.Fatalf("read back entry: %v", err)
	}
	if e.PID != os.Getpid() {
		t.Errorf("PID = %d, want %d", e.PID, os.Getpid())
	}
	if e.Mode != runtimeregistry.ModeForeground {
		t.Errorf("Mode = %q, want %q", e.Mode, runtimeregistry.ModeForeground)
	}
	// When the platform can probe identity, both StartedAt and Exe must be
	// recorded from that same source so the roster's exact-exe compare holds.
	if _, probeErr := procidentity.Probe(os.Getpid()); probeErr == nil {
		if e.Exe == "" {
			t.Error("Exe must be recorded from procidentity on a supported platform")
		}
		if e.StartedAt.IsZero() {
			t.Error("StartedAt must be recorded from procidentity on a supported platform")
		}
	}
}

// TestWaitForWorkerEntry covers the readiness handshake in both directions.
// TestRunWorkerStartDetached_PrintsIDAfterEntry stubs the spawn to act as the
// detached child (writing the registry entry the parent polls for) and asserts
// the parent prints the id only after the entry is present, with a headless entry
// carrying the conventional log path.
func TestRunWorkerStartDetached_PrintsIDAfterEntry(t *testing.T) {
	admissionProject(t, "claude", true)
	reg := withTempRuntimeRegistry(t)

	origSpawn := spawnHeadlessWorker
	origAlive := isProcessAliveFn
	t.Cleanup(func() {
		spawnHeadlessWorker = origSpawn
		isProcessAliveFn = origAlive
	})
	const pid = 4242
	isProcessAliveFn = func(got int) bool { return got == pid }
	spawnHeadlessWorker = func(exe string, args []string, dir string, deadline time.Time, inputs runtimepath.ProcessInputs) (*headlessWorkerLaunch, error) {
		id := flagArgValue(args, "--"+flagHeadlessWorkerID)
		logPath := flagArgValue(args, "--"+flagHeadlessLogPath)
		if id == "" || logPath == "" {
			t.Errorf("child re-exec args missing hidden flags: %v", args)
		}
		return fakeHeadlessLaunch(pid, true, nil), reg.Write(runtimeregistry.Entry{
			WorkerID:  id,
			PID:       os.Getpid(),
			Mode:      runtimeregistry.ModeHeadless,
			LogPath:   logPath,
			StartedAt: time.Now(),
		})
	}

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)

	if err := runWorkerStartDetached(cmd, runtimepath.CaptureProcess()); err != nil {
		t.Fatalf("runWorkerStartDetached: %v", err)
	}

	printed := strings.TrimSpace(out.String())
	if printed == "" {
		t.Fatal("expected a worker id printed to stdout")
	}
	e, err := reg.Read(printed)
	if err != nil {
		t.Fatalf("entry for printed id %q must exist: %v", printed, err)
	}
	if e.Mode != runtimeregistry.ModeHeadless {
		t.Errorf("Mode = %q, want headless", e.Mode)
	}
	if !strings.HasSuffix(e.LogPath, printed+".log") {
		t.Errorf("LogPath = %q, want it to end in %s.log", e.LogPath, printed)
	}
}

// TestRunWorkerStartDetached_TimesOutWhenChildNeverReady asserts a child that
// spawns but never publishes an entry surfaces an error rather than a
// printed-but-unconfirmed id.
func TestRunWorkerStartDetached_TimesOutWhenChildNeverReady(t *testing.T) {
	admissionProject(t, "claude", true)
	_ = withTempRuntimeRegistry(t)

	origSpawn := spawnHeadlessWorker
	origTimeout := workerStartReadyTimeout
	t.Cleanup(func() {
		spawnHeadlessWorker = origSpawn
		workerStartReadyTimeout = origTimeout
	})
	workerStartReadyTimeout = 80 * time.Millisecond
	spawnHeadlessWorker = func(exe string, args []string, dir string, deadline time.Time, inputs runtimepath.ProcessInputs) (*headlessWorkerLaunch, error) {
		return fakeHeadlessLaunch(4243, false, nil), nil // pretend to spawn, but never write the entry
	}

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)

	err := runWorkerStartDetached(cmd, runtimepath.CaptureProcess())
	if err == nil {
		t.Fatal("expected an error when the child never becomes ready")
	}
	if strings.TrimSpace(out.String()) != "" {
		t.Fatalf("must not print a worker id it cannot confirm, got %q", out.String())
	}
}

// credential401LogLine is the operator-visible heartbeat failure the report saw.
// The stub writes this text; it is not produced by a live cloud refresh.
const credential401LogLine = "validate pre-registered worker credential via heartbeat: refresh status 401"

// TestRunWorkerStartDetached_DeadAfterEntryOnCredentialFailure is the parent-side
// readiness invariant. The child no longer publishes its entry before Register,
// so this test no longer reproduces that child. It guards a future child that publishes and then dies: entry present plus
// child dead must not be reported as success. It drives runWorkerStartDetached
// (the real -d parent). The parent must return a non-nil error, must not print the
// worker id as the only signal, and must name re-registration as the remedy.
//
// What this stub proves: the parent path does not treat "entry appeared" as
// success when the child is dead and the log carries a non-recoverable
// credential failure, and the operator message names re-register. What it does
// not prove: a live cloud 401, that the plugin refresh returned 401, or that
// the bytes originated at preRegisteredLifecycle.Register. Those require a cloud
// worker. The child-ordering test is TestReadyAfterRegister_OnReadyOnlyAfterSuccessfulRegister.
func TestRunWorkerStartDetached_DeadAfterEntryOnCredentialFailure(t *testing.T) {
	admissionProject(t, "claude", true)
	reg := withTempRuntimeRegistry(t)

	origSpawn := spawnHeadlessWorker
	origAlive := isProcessAliveFn
	origTimeout := workerStartReadyTimeout
	t.Cleanup(func() {
		spawnHeadlessWorker = origSpawn
		isProcessAliveFn = origAlive
		workerStartReadyTimeout = origTimeout
	})
	workerStartReadyTimeout = 200 * time.Millisecond
	isProcessAliveFn = func(int) bool { return false }

	spawnHeadlessWorker = func(exe string, args []string, dir string, deadline time.Time, inputs runtimepath.ProcessInputs) (*headlessWorkerLaunch, error) {
		id := flagArgValue(args, "--"+flagHeadlessWorkerID)
		logPath := flagArgValue(args, "--"+flagHeadlessLogPath)
		if id == "" || logPath == "" {
			t.Fatalf("child re-exec args missing hidden flags: %v", args)
		}
		if err := os.WriteFile(logPath, []byte(credential401LogLine+"\n"), 0o644); err != nil {
			t.Fatalf("write child log: %v", err)
		}
		if err := reg.Write(runtimeregistry.Entry{
			WorkerID:  id,
			PID:       4244,
			Mode:      runtimeregistry.ModeHeadless,
			LogPath:   logPath,
			StartedAt: time.Now(),
		}); err != nil {
			t.Fatalf("publish entry: %v", err)
		}
		return fakeHeadlessLaunch(4244, false, errors.New("child exited")), nil
	}

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)

	err := runWorkerStartDetached(cmd, runtimepath.CaptureProcess())
	if err == nil {
		t.Fatal("expected a non-nil error when the detached worker dies during credential validation; got success and stdout " + out.String())
	}
	if strings.TrimSpace(out.String()) != "" {
		t.Fatalf("must not print a worker id when credential validation failed, got %q", out.String())
	}
	msg := err.Error()
	if !strings.Contains(msg, "weft worker register") {
		t.Fatalf("error must name re-registration as the remedy, got %q", msg)
	}
	if !strings.Contains(msg, "refresh") {
		t.Fatalf("error must say worker refresh will not fix a non-recoverable 401, got %q", msg)
	}
}

// TestCredentialRefreshGuidance_OnlyOnNonRecoverable401 checks the parent-side
// hint independently of the readiness bar. A matching log names re-register and
// says refresh will not fix it. A non-credential failure, a bare 401, and a
// missing file add nothing.
func TestCredentialRefreshGuidance_OnlyOnNonRecoverable401(t *testing.T) {
	dir := t.TempDir()
	match := filepath.Join(dir, "match.log")
	if err := os.WriteFile(match, []byte(credential401LogLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := credentialRefreshGuidance(match)
	if !strings.Contains(got, "weft worker register") {
		t.Fatalf("matching log must name re-registration, got %q", got)
	}
	if !strings.Contains(got, "weft worker refresh") || !strings.Contains(got, "will not fix") {
		t.Fatalf("matching log must say worker refresh will not fix this, got %q", got)
	}

	other := filepath.Join(dir, "other.log")
	if err := os.WriteFile(other, []byte("timed out waiting for plugin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := credentialRefreshGuidance(other); got != "" {
		t.Fatalf("non-credential failure must not add the re-register sentence, got %q", got)
	}

	bare := filepath.Join(dir, "bare.log")
	if err := os.WriteFile(bare, []byte("upstream returned 401 for an unrelated call\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := credentialRefreshGuidance(bare); got != "" {
		t.Fatalf("bare 401 must not add the re-register sentence, got %q", got)
	}

	if got := credentialRefreshGuidance(filepath.Join(dir, "missing.log")); got != "" {
		t.Fatalf("missing log must omit the hint, got %q", got)
	}

	// Several KiB of leading content, still inside the 64KiB bound. A single
	// Read that returns a short prefix must not hide the 401 phrase.
	leading := filepath.Join(dir, "leading.log")
	body := strings.Repeat("startup noise line\n", 256) + credential401LogLine + "\n"
	if err := os.WriteFile(leading, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if len(body) >= credentialLogReadLimit {
		t.Fatalf("leading fixture must stay inside the read bound, len=%d", len(body))
	}
	got = credentialRefreshGuidance(leading)
	if !strings.Contains(got, "weft worker register") || !strings.Contains(got, "will not fix") {
		t.Fatalf("401 after leading content must still name re-register, got %q", got)
	}
}

// TestWorkerStart_GatedOnWorkerLifecycle asserts `worker start` joins the
// worker-lifecycle capability cluster (the same gate as list/logs/stop), so it is
// hidden+blocked wherever no daemon provider advertises it.
func TestWorkerStart_GatedOnWorkerLifecycle(t *testing.T) {
	var found bool
	for _, gc := range capabilityGatedCommands {
		if gc.cmd == workerStartCmd {
			found = true
			if gc.capability != "daemon:worker-lifecycle" {
				t.Fatalf("worker start gated on %q, want daemon:worker-lifecycle", gc.capability)
			}
		}
	}
	if !found {
		t.Fatal("worker start is not registered with the capability gate")
	}
}

// --- capture boundary: real fd-redirect exercised in a subprocess so we never
// hijack the test runner's own stdout/stderr. ---

// TestWorkerLogCaptureChild is the child half of the capture test: it redirects
// its own stdout/stderr through the sink, emits a full line and a newline-less
// partial line, then tears capture down. It runs ONLY when re-exec'd with the
// sentinel env; a normal `go test` run skips it.
func TestWorkerLogCaptureChild(t *testing.T) {
	if os.Getenv("WEFT_TEST_CAPTURE_CHILD") != "1" {
		t.Skip("child-only helper; driven by TestWorkerLogCapture_Subprocess")
	}
	logPath := os.Getenv("WEFT_TEST_CAPTURE_LOG")
	capture, err := startCapture(logPath)
	if err != nil {
		os.Exit(3)
	}
	// A complete line and a trailing partial (no newline). Only a correct
	// close-drain flushes the partial before the sink file is closed.
	_, _ = os.Stdout.WriteString("captured-full-line\n")
	_, _ = os.Stdout.WriteString("captured-partial-tail")
	_ = capture.Close()
	os.Exit(0)
}

// TestWorkerLogCapture_Subprocess drives the child and asserts the redacting sink
// captured BOTH the full line and the newline-less tail — i.e. cap.Close drained
// the pipe before closing the file (codex finding 1).
func TestWorkerLogCapture_Subprocess(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skipf("fd redirect capture is only supported on darwin/linux (GOOS=%s)", runtime.GOOS)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	logPath := filepath.Join(t.TempDir(), "capture.log")

	cmd := exec.Command(exe, "-test.run=TestWorkerLogCaptureChild")
	cmd.Env = append(os.Environ(),
		"WEFT_TEST_CAPTURE_CHILD=1",
		"WEFT_TEST_CAPTURE_LOG="+logPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("capture child failed: %v\n%s", err, out)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read capture log: %v", err)
	}
	got := string(data)
	if !strings.Contains(got, "captured-full-line") {
		t.Errorf("sink missing the full line; got %q", got)
	}
	if !strings.Contains(got, "captured-partial-tail") {
		t.Errorf("sink missing the newline-less tail — Close did not drain before closing; got %q", got)
	}
}

func fakeHeadlessLaunch(pid int, ready bool, err error) *headlessWorkerLaunch {
	return &headlessWorkerLaunch{pid: pid, awaitFn: func() error {
		if err != nil {
			return err
		}
		if !ready {
			return fmt.Errorf("startup timed out")
		}
		return nil
	}, abortFn: func() error { return nil }, releaseFn: func() error { return nil }}
}
