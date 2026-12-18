//go:build darwin || linux

package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/logsink"
)

func TestWorkerCollectorTransportChild(t *testing.T) {
	mode := os.Getenv("WEFT_TEST_TRANSPORT_ROLE")
	if mode == "" {
		t.Skip("subprocess helper")
	}
	if mode == "fail-fast" {
		// Dies before writing any receipt: the parent must still explain it.
		t.Fatal("transport fail-fast sentinel")
	}
	path := os.Getenv("WEFT_TEST_CAPTURE_LOG")
	control := os.NewFile(3, "test-control")
	syscall.CloseOnExec(3)
	syscall.CloseOnExec(4)
	defer func() { _ = control.Close() }()
	if exe := os.Getenv("WEFT_TEST_COLLECTOR_BINARY"); exe != "" {
		invalid := t.TempDir()
		if e := os.Chmod(invalid, 0755); e != nil {
			t.Fatal(e)
		}
		t.Setenv("WEFT_RUNTIME_DIR", invalid)
		// Actual collector boot must bypass normal runtime/plugin bootstrap entirely.

		captureCollectorCommand = func(_, path string) *exec.Cmd {
			cmd := exec.Command(exe, "worker", "start", "--"+flagHeadlessLogCollector, "--"+flagHeadlessLogPath, path) // #nosec G702 -- Parent-built verified test executable.
			cmd.Dir = filepath.Dir(path)
			return cmd
		}
	}
	if mode == "sink-failure" {
		path = filepath.Dir(path)
	}
	if mode == "readiness-timeout" {
		enteredR, enteredW, e := os.Pipe()
		if e != nil {
			t.Fatal(e)
		}
		defer func() { _ = enteredR.Close(); _ = enteredW.Close() }()
		captureCollectorCommand = func(exe, _ string) *exec.Cmd {
			cmd := exec.Command(exe, "-test.run=^TestCollectorNotReadyChild$")
			cmd.ExtraFiles = []*os.File{enteredW}
			return cmd
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _, _ = io.ReadFull(enteredR, make([]byte, 1)); cancel() }()
		originalOut, e := os.Stdout.Stat()
		if e != nil {
			t.Fatal(e)
		}
		c, startErr := startCaptureContext(ctx, path)
		if startErr == nil {
			_ = c.Close()
			t.Fatal("unready collector accepted")
		}
		after, e := os.Stdout.Stat()
		if e != nil || !os.SameFile(originalOut, after) {
			t.Fatal("unready collector redirected output")
		}
		_, _ = io.WriteString(control, "STARTUP_REFUSED\n")
		return
	}
	if mode == "readiness-failure" {
		captureCollectorCommand = func(string, string) *exec.Cmd { return exec.Command("/usr/bin/false") }
	}
	dupCalls := 0
	if mode == "readiness-failure" || mode == "sink-failure" {
		original := captureDup
		captureDup = func(a, b int) error { dupCalls++; return original(a, b) }
	}
	if mode == "second-dup-failure" {
		original := captureDup
		captureDup = func(a, b int) error {
			if b == 2 {
				return syscall.EIO
			}
			return original(a, b)
		}
	}
	originalOut, statErr := os.Stdout.Stat()
	if statErr != nil {
		t.Fatal(statErr)
	}
	originalErr, statErr := os.Stderr.Stat()
	if statErr != nil {
		t.Fatal(statErr)
	}
	c, err := startCapture(path)
	if mode == "readiness-failure" || mode == "second-dup-failure" || mode == "sink-failure" {
		if err == nil {
			_ = c.Close()
			t.Fatal("startup failure was accepted")
		}
		if mode != "second-dup-failure" && dupCalls != 0 {
			_, _ = fmt.Fprintf(control, "REDIRECT_BEFORE_READY calls=%d\n", dupCalls)
			t.Fatal("capture redirected output before collector READY, even if rollback restored it")
		}
		afterOut, e := os.Stdout.Stat()
		if e != nil {
			t.Fatal(e)
		}
		afterErr, e := os.Stderr.Stat()
		if e != nil {
			t.Fatal(e)
		}
		if !os.SameFile(originalOut, afterOut) || !os.SameFile(originalErr, afterErr) {
			_, _ = io.WriteString(control, "ORIGINAL_DESCRIPTORS_NOT_RESTORED\n")
			t.Fatal("startup refusal did not restore original descriptors")
		}
		if _, e := io.WriteString(control, "STARTUP_REFUSED\n"); e != nil {
			t.Fatal(e)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	group, groupErr := syscall.Getpgid(c.cmd.Process.Pid)
	parentGroup, parentGroupErr := syscall.Getpgid(os.Getpid())
	if groupErr != nil || parentGroupErr != nil || group != c.cmd.Process.Pid || group == parentGroup {
		t.Fatalf("collector did not detach into its own group: collector=%d group=%d parent=%d errors=%v/%v", c.cmd.Process.Pid, group, parentGroup, groupErr, parentGroupErr)
	}
	if strings.HasPrefix(mode, "pending-") || mode == "live-engine" || mode == "inherited-sigpipe" {
		testCaptureLossContract(t, c, control, mode)
		return
	}
	if mode == "live" {
		_, _ = io.WriteString(os.Stdout, "live-control\n")
		if err = c.Close(); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(control, "CLOSED\n")
		return
	}
	if mode == "outer-fuse" {
		armCaptureFuse = func(fn func()) captureFuse {
			go func() { _, _ = io.ReadFull(os.NewFile(4, "fuse-release"), make([]byte, 1)); fn() }()
			return inertCaptureFuse{}
		}
	}
	if mode == "supervisor" || mode == "outer-fuse" {
		ctx, cancel := context.WithCancelCause(context.Background())
		stop := c.superviseCapture(cancel)
		if err = c.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("collector loss did not cancel")
		}
		info, e := os.Stdout.Stat()
		if e != nil || info.Mode()&os.ModeCharDevice == 0 {
			t.Fatal("cancellation preceded output disconnection")
		}
		if mode == "outer-fuse" {
			_, _ = io.WriteString(control, "BLOCKED_UNWIND\n")
			select {}
		}
		if stop() == nil {
			t.Fatal("capture failure lost")
		}
		_ = c.Close()
		_, _ = io.WriteString(control, "CANCELLED_AFTER_DISCONNECT\n")
		return
	}
	// This is the real production capture transport with NO worker supervisor.
	// Its reader-close mutation must affect the write below, not a substitute pipe.
	if err = c.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-c.done
	if _, err = io.WriteString(control, "COLLECTOR_JOINED\n"); err != nil {
		t.Fatal(err)
	}
	var instruction [1]byte
	if _, err = io.ReadFull(os.NewFile(4, "test-release"), instruction[:]); err != nil {
		t.Fatal(err)
	}
	output := os.Stdout
	fd := 1
	if mode == "stderr" {
		output = os.Stderr
		fd = 2
	}
	info, err := output.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatal("tested output is not captured pipe")
	}
	if mode == "fatal-dead-reader" {
		if err = syscall.Kill(os.Getpid(), syscall.SIGQUIT); err != nil {
			t.Fatal(err)
		}
		select {}
	}
	var n int
	var writeErr error
	wantN := 0
	if mode == "raw-syscall" {
		n, writeErr = syscall.Write(1, []byte("X"))
		wantN = -1
	} else {
		n, writeErr = output.Write([]byte("X"))
	}
	if n != wantN || !errors.Is(writeErr, syscall.EPIPE) {
		_, _ = fmt.Fprintf(control, "WRITE_RETURNED n=%d error=%v\n", n, writeErr)
		t.Fatal("missing EPIPE")
	}
	_, _ = fmt.Fprintf(control, "WRITE_RETURNED fd=%d n=%d errno=EPIPE\n", fd, n)
	_ = c.Close()
}

type shortCaptureWriter struct{ bytes.Buffer }

func (w *shortCaptureWriter) Write(p []byte) (int, error) {
	if len(p) > 7 {
		p = p[:7]
	}
	return w.Buffer.Write(p)
}
func TestStructuredCaptureShortWritesAndHandlerDerivatives(t *testing.T) {
	secret := "opaqueStructuredCredential0123456789abcdef"
	output := &shortCaptureWriter{}
	w := &structuredCaptureWriter{writer: output, redactor: logsink.NewRedactor([]string{secret})}
	record := []byte("record " + secret + "\n")
	if n, err := w.Write(record); n != len(record) || err != nil {
		t.Fatalf("original byte count: %d, %v", n, err)
	}
	logger := slog.New(slog.NewTextHandler(w, nil))
	var done sync.WaitGroup
	for range 8 {
		done.Add(1)
		go func() {
			defer done.Done()
			logger.WithGroup("nested").With("credential", secret).Info("record", "json", `{"secret":"`+secret+`"}`)
		}()
	}
	done.Wait()
	data := output.String()
	if strings.Contains(data, secret) || !strings.Contains(data, "[REDACTED]") || strings.Count(data, "\n") != 9 {
		t.Fatal("short writes or derived handlers lost complete-record redaction")
	}
}

// transportChild is one re-exec'd TestWorkerCollectorTransportChild plus the
// pipes and files a failure needs explained. Every waiter goes through Wait so
// the status survives to the diagnostics.
type transportChild struct {
	cmd        *exec.Cmd
	ctx        context.Context
	control    *os.File
	release    *os.File
	logPath    string
	stdoutPath string
	stderrPath string
	waitErr    error
	waited     bool
}

// Wait reaps the child once and remembers its status. Callers must use this
// instead of cmd.Wait so diagnostics can still report the status.
func (c *transportChild) Wait() error {
	if !c.waited {
		c.waited = true
		c.waitErr = c.cmd.Wait()
	}
	return c.waitErr
}

// startTransportChild launches the helper with its original stdout and stderr
// bound to regular files under t.TempDir(). Regular files never block a child
// that is not drained concurrently, and they keep every mode's descriptor-type
// and identity assertions unchanged: startCapture still redirects fd 1/2 to its
// own named pipes, and the supervisor's post-loss check still observes
// nullCaptureOutput's /dev/null character device.
func startTransportChild(t *testing.T, mode, binary string) *transportChild {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	control, controlW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	releaseR, releaseW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "worker.log")
	stdoutPath := filepath.Join(dir, "child.stdout")
	stderrPath := filepath.Join(dir, "child.stderr")
	stdoutFile, err := os.Create(stdoutPath)
	if err != nil {
		t.Fatal(err)
	}
	stderrFile, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestWorkerCollectorTransportChild$")
	cmd.Env = append(os.Environ(), "WEFT_TEST_TRANSPORT_ROLE="+mode, "WEFT_TEST_CAPTURE_LOG="+logPath, "WEFT_TEST_COLLECTOR_BINARY="+binary)
	cmd.ExtraFiles = []*os.File{controlW, releaseR}
	cmd.Stdout = stdoutFile
	cmd.Stderr = stderrFile
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = controlW.Close()
	_ = releaseR.Close()
	_ = stdoutFile.Close()
	_ = stderrFile.Close()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	if err = control.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	child := &transportChild{cmd: cmd, ctx: ctx, control: control, release: releaseW, logPath: logPath, stdoutPath: stdoutPath, stderrPath: stderrPath}
	t.Cleanup(func() { _ = child.control.Close(); _ = child.release.Close() })
	return child
}

// transportDiagnosticTail bounds each diagnostic excerpt; a tail is enough to
// explain a failure without dumping an unbounded collector log.
const transportDiagnosticTail = 64 << 10

// diagnostics renders the child status and everything it wrote before
// redirecting fd 1/2, plus the collector log and receipt where post-redirect
// output lands. Files that are absent or empty are omitted, so a passing run
// adds nothing.
func (c *transportChild) diagnostics() string {
	_ = c.Wait()
	var b strings.Builder
	fmt.Fprintf(&b, "child exit status: %v", c.waitErr)
	for _, part := range []struct{ label, path string }{
		{"child stdout (tail)", c.stdoutPath},
		{"child stderr (tail)", c.stderrPath},
		{"capture log (tail)", c.logPath},
		{"capture receipt (tail)", c.logPath + logsink.CaptureReceiptSuffix},
	} {
		data, err := readBoundedTail(part.path)
		if err != nil || len(data) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s:\n%s", part.label, data)
	}
	return b.String()
}

// readBoundedTail returns at most the final transportDiagnosticTail bytes of a
// file, so a failed child cannot make the test output unbounded.
func readBoundedTail(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	offset := info.Size() - transportDiagnosticTail
	if offset < 0 {
		offset = 0
	}
	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

func transportFail(t *testing.T, child *transportChild, format string, args ...any) {
	t.Helper()
	t.Fatalf("%s\n%s", fmt.Sprintf(format, args...), child.diagnostics())
}

func transportFixture(t *testing.T, mode, binary string) string {
	t.Helper()
	child := startTransportChild(t, mode, binary)
	cmd := child.cmd
	ctx := child.ctx
	outR := child.control
	releaseW := child.release
	path := child.logPath
	reader := bufio.NewReader(outR)
	line, err := reader.ReadString('\n')
	if err != nil {
		_ = cmd.Process.Kill()
		_ = child.Wait()
		transportFail(t, child, "%v", err)
	}
	if mode == "live-engine" {
		var leader, workerChild int
		if _, err = fmt.Sscanf(line, "ENGINE_GROUP %d %d", &leader, &workerChild); err != nil {
			t.Fatal("missing owned engine group", line, err)
		}
		for _, pid := range []int{leader, workerChild} {
			identity, captureErr := (procidentity.ExecutionProbe{}).Capture(ctx, pid)
			if captureErr == nil {
				if identity.Group != leader || (identity.ParentPID != cmd.Process.Pid && identity.ParentPID != leader) {
					t.Fatal("foreign engine fixture identity")
				}
				t.Cleanup(func() {
					cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					signalErr := (procidentity.ExecutionProbe{}).SignalOwned(cleanupCtx, identity)
					tick := time.NewTicker(time.Millisecond)
					defer tick.Stop()
					for {
						_, probeErr := procidentity.Probe(identity.PID)
						if errors.Is(probeErr, procidentity.ErrProcessGone) || errors.Is(probeErr, procidentity.ErrProcessExited) {
							return
						}
						select {
						case <-tick.C:
						case <-cleanupCtx.Done():
							t.Errorf("owned engine cleanup unconfirmed pid=%d signal=%v probe=%v", identity.PID, signalErr, probeErr)
							return
						}
					}
				})
			} else if !errors.Is(captureErr, procidentity.ErrProcessGone) && !errors.Is(captureErr, procidentity.ErrProcessExited) {
				t.Fatal("owned engine cleanup identity unavailable", captureErr)
			}
		}
		if _, err = releaseW.Write([]byte("K")); err != nil {
			t.Fatal(err)
		}
		line, err = reader.ReadString('\n')
		if err != nil {
			_ = cmd.Process.Kill()
			_ = child.Wait()
			transportFail(t, child, "engine drain receipt missing %v", err)
		}
		if line != "ENGINE_UNWOUND\n" {
			t.Fatal("engine did not unwind", line)
		}
	}
	if mode == "stdout" || mode == "stderr" || mode == "raw-syscall" || mode == "fatal-dead-reader" {
		if line != "COLLECTOR_JOINED\n" {
			t.Fatal(line)
		}
		if _, err = releaseW.Write([]byte("W")); err != nil {
			t.Fatal(err)
		}
		if mode == "fatal-dead-reader" {
			err = child.Wait()
			var fatal *exec.ExitError
			if !errors.As(err, &fatal) || fatal.ExitCode() != 2 {
				transportFail(t, child, "fatal dead-reader outcome: %v", err)
			}
			data, readErr := os.ReadFile(path + logsink.CaptureReceiptSuffix)
			if readErr != nil || !bytes.Contains(data, []byte(`"crash":"lost"`)) {
				transportFail(t, child, "dead-reader durable lost receipt: %v %s", readErr, data)
			}
			if _, err := os.Stat(path + ".crash"); err == nil {
				transportFail(t, child, "dead-reader crash must not fall back to a raw file")
			}
			return "FATAL_EXITED"
		}
		line, err = reader.ReadString('\n')
		if err != nil {
			_ = cmd.Process.Kill()
			waitErr := child.Wait()
			transportFail(t, child, "write receipt missing: %v; child=%v", err, waitErr)
		}
		fd := 1
		wantN := 0
		if mode == "raw-syscall" {
			wantN = -1
		}
		if mode == "stderr" {
			fd = 2
		}
		if line != fmt.Sprintf("WRITE_RETURNED fd=%d n=%d errno=EPIPE\n", fd, wantN) {
			_ = cmd.Process.Kill()
			_ = child.Wait()
			transportFail(t, child, "actual capture write: %q", line)
		}
	}
	if mode == "outer-fuse" {
		if line != "BLOCKED_UNWIND\n" {
			t.Fatal(line)
		}
		if _, err = releaseW.Write([]byte("F")); err != nil {
			t.Fatal(err)
		}
		err = child.Wait()
		var exited *exec.ExitError
		if !errors.As(err, &exited) || exited.ExitCode() != 1 {
			transportFail(t, child, "hard fuse did not exit nonzero: %v", err)
		}
		return strings.TrimSpace(line)
	}
	if err = child.Wait(); err != nil {
		transportFail(t, child, "transport helper failed: %v (%s)", err, line)
	}
	return strings.TrimSpace(line)
}

var collectorBinaryOnce sync.Once
var collectorBinaryPath string
var collectorBinaryError error

// A host built by the test exercises actual early Execute routing, not just TestMain.
func actualCollectorBinary(t *testing.T) string {
	t.Helper()
	collectorBinaryOnce.Do(func() {
		exe, _ := os.Executable()
		dir := filepath.Dir(exe)
		collectorBinaryPath = filepath.Join(dir, "verified-collector-host")
		cmd := cliartifact.OwnedGoCommand(t, t.Context(), "build", "-o", collectorBinaryPath, "../../cmd/weft")
		data, err := cliartifact.RunSharedCompile(t.Context(), cmd)
		if err != nil {
			collectorBinaryError = fmt.Errorf("build actual collector: %w: %s", err, data)
		}
	})
	if collectorBinaryError != nil {
		t.Fatal(collectorBinaryError)
	}
	return collectorBinaryPath
}
func TestWorkerLogCapture_RealCollectorClosedReaderEPIPE(t *testing.T) {
	cliartifact.ParallelProcess(t)
	binary := actualCollectorBinary(t)
	for _, mode := range []string{"stdout", "stderr"} {
		t.Run(mode, func(t *testing.T) { transportFixture(t, mode, binary) })
	}
}
func TestWorkerLogCaptureRawSyscallEPIPE(t *testing.T) {
	cliartifact.ParallelProcess(t)
	transportFixture(t, "raw-syscall", "")
}
func TestWorkerLogCaptureFatalDeadReader(t *testing.T) {
	cliartifact.ParallelProcess(t)
	transportFixture(t, "fatal-dead-reader", "")
}
func TestWorkerLogCollectorReadinessFailures(t *testing.T) {
	cliartifact.ParallelProcess(t)
	for _, mode := range []string{"readiness-failure", "sink-failure", "readiness-timeout", "second-dup-failure"} {
		t.Run(mode, func(t *testing.T) {
			if transportFixture(t, mode, "") != "STARTUP_REFUSED" {
				t.Fatal("failure not acknowledged")
			}
		})
	}
}
func TestWorkerLogCollectorDeathCancelsAfterDisconnect(t *testing.T) {
	cliartifact.ParallelProcess(t)
	if transportFixture(t, "supervisor", "") != "CANCELLED_AFTER_DISCONNECT" {
		t.Fatal("no cancellation receipt")
	}
}
func TestWorkerLogCollectorEOF(t *testing.T) {
	cliartifact.ParallelProcess(t)
	if transportFixture(t, "live", actualCollectorBinary(t)) != "CLOSED" {
		t.Fatal("no drain")
	}
}
func TestTransportChildFailureDiagnostics(t *testing.T) {
	cliartifact.ParallelProcess(t)
	child := startTransportChild(t, "fail-fast", "")
	_ = child.Wait()
	diag := child.diagnostics()
	if !strings.Contains(diag, "transport fail-fast sentinel") {
		t.Fatalf("diagnostics lost the child failure text: %q", diag)
	}
	if !strings.Contains(diag, "exit status 1") {
		t.Fatalf("diagnostics lost the child exit status: %q", diag)
	}
}
func TestWorkerLogCollectorRejectsBootArguments(t *testing.T) {
	for _, args := range [][]string{
		{"worker", "start", "--headless-log-collector", "--headless-log-path", "relative"},
		{"worker", "start", "--headless-log-collector", "--detach"},
	} {
		handled, err := workerCollectorInvocation(resolveInvocation(rootCmd, args), args)
		if !handled || err == nil {
			t.Fatal("invalid collector invocation accepted")
		}
	}
}

type injectedRecordWriter struct {
	sink  io.Writer
	split int
}

func (w injectedRecordWriter) Write(p []byte) (int, error) {
	at := w.split
	if at > len(p) {
		at = len(p)
	}
	for _, part := range [][]byte{p[:at], []byte("\nINJECTED\n"), p[at:]} {
		if _, err := w.sink.Write(part); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}
func TestStructuredCapturePreRedactsCompleteRecord(t *testing.T) {
	secret := "opaqueCaptureSecret0123456789abcdef"
	path := filepath.Join(t.TempDir(), "redacted.log")
	sink, err := logsink.Open(path, logsink.Options{Redactor: logsink.NewRedactor([]string{secret}), MaxSizeBytes: 128 << 10, MaxBackups: 3})
	if err != nil {
		t.Fatal(err)
	}
	prefix := strings.Repeat("padding", 10000)
	writer := &structuredCaptureWriter{redactor: logsink.NewRedactor([]string{secret}), writer: injectedRecordWriter{sink: sink, split: len(prefix) + len(secret)/2}}
	record := prefix + secret + strings.Repeat("tail", 100) + "\n"
	n, err := writer.Write([]byte(record))
	if err != nil || n != len(record) {
		t.Fatal(n, err)
	}
	if _, err = sink.Write([]byte(strings.Repeat("safe", 20000) + " ROTATION_CONTROL\n")); err != nil {
		t.Fatal(err)
	}
	if err = sink.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(path + "*")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 2 {
		t.Fatal("structured rotation did not occur")
	}
	var persisted strings.Builder
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		persisted.Write(data)
	}
	data := persisted.String()
	for _, fragment := range []string{secret, secret[:len(secret)/2], secret[len(secret)/2:]} {
		if strings.Contains(data, fragment) {
			t.Fatal("structured fragment persisted after forced interleaving")
		}
	}
	if !strings.Contains(data, "[REDACTED]") || !strings.Contains(data, "INJECTED") || !strings.Contains(data, "ROTATION_CONTROL") {
		t.Fatal("structured positive controls missing")
	}
}

type inertCaptureFuse struct{}

func (inertCaptureFuse) Stop() bool { return true }
func TestWorkerLogCollectorOuterFuse(t *testing.T) {
	cliartifact.ParallelProcess(t)
	if transportFixture(t, "outer-fuse", "") != "BLOCKED_UNWIND" {
		t.Fatal("missing hard-fuse barrier")
	}
}

func TestCollectorNotReadyChild(t *testing.T) {
	if os.Getenv("WEFT_TEST_TRANSPORT_ROLE") != "readiness-timeout" {
		t.Skip("subprocess helper")
	}
	data, err := consumeCaptureFile(3, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = data.Close() }()
	ready, err := consumeCaptureFile(5, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ready.Close() }()
	entered := os.NewFile(12, "entered-without-ready")
	_, _ = entered.Write([]byte("R"))
	_ = entered.Close()
	_, _ = io.Copy(io.Discard, data)
}
