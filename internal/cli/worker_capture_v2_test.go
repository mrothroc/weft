//go:build darwin || linux

package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/logsink"
)

func TestCaptureV2WorkerChild(t *testing.T) {
	if os.Getenv("WEFT_CAPTURE_V2_CHILD") != "1" {
		return
	}
	c, err := startCapture(os.Getenv("WEFT_CAPTURE_V2_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = os.Stdout.WriteString("ABC")
	_, _ = os.Stderr.WriteString("1234\n")
	_, _ = os.Stdout.WriteString("DEFGH\n5678\n")
	if err := c.Close(); err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func TestWorkerLogCollectorChunkSplitsPerStream(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.log")
	self, _ := os.Executable()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestCaptureV2WorkerChild$")
	cmd.Env = captureV2Environment("WEFT_CAPTURE_V2_CHILD=1", "WEFT_CAPTURE_V2_PATH="+path, "WEFT_API_TOKEN=ABCDEFGH")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("real capture failed: %v %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("ABC")) || bytes.Contains(data, []byte("DEFGH")) {
		t.Fatalf("raw producer fragments persisted: %s", data)
	}
	for _, control := range []string{"[stdout] |", "[stderr] |", "1234", "5678"} {
		if !strings.Contains(string(data), control) {
			t.Fatalf("source/control missing %q: %s", control, data)
		}
	}
}

func TestCaptureV2CrashChild(t *testing.T) {
	if os.Getenv("WEFT_CAPTURE_V2_CRASH") != "1" {
		return
	}
	if os.Getenv("WEFT_CAPTURE_V2_WRITE_AUDIT") == "1" {
		observer := captureInheritedFile(3, "writer-audit")
		original := captureCollectorCommand
		captureCollectorCommand = func(exe, path string) *exec.Cmd {
			cmd := original(exe, path)
			cmd.ExtraFiles = []*os.File{observer}
			return cmd
		}
	}
	if _, err := startCapture(os.Getenv("WEFT_CAPTURE_V2_PATH")); err != nil {
		t.Fatal(err)
	}
	go func() { panic("SYNTHETIC_FATAL_CREDENTIAL_1549") }()
	select {}
}
func TestWorkerLogCaptureCrashSecretNeverWrittenRaw(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.log")
	self, _ := os.Executable()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestCaptureV2CrashChild$")
	auditR, auditW, e := os.Pipe()
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = auditR.Close() }()
	defer func() { _ = auditW.Close() }()
	cmd.ExtraFiles = []*os.File{auditW}

	cmd.Env = captureV2Environment("WEFT_CAPTURE_V2_CRASH=1", "WEFT_CAPTURE_V2_WRITE_AUDIT=1", "WEFT_CAPTURE_V2_PATH="+path, "WEFT_API_TOKEN=SYNTHETIC_FATAL_CREDENTIAL_1549")
	if err := cmd.Run(); err == nil {
		t.Fatal("fatal child unexpectedly succeeded")
	}
	// Check the real writer boundary before waiting for a receipt: the old raw
	// runtime file must fail on disclosure, never on an unrelated missing sidecar.
	check := func() {
		data, _ := os.ReadFile(path + ".crash")
		if bytes.Contains(data, []byte("SYNTHETIC_FATAL_CREDENTIAL_1549")) {
			t.Fatal("raw crash credential reached disk")
		}
	}
	check()
	_ = auditW.Close()
	_ = auditR.SetReadDeadline(time.Now().Add(30 * time.Second))
	audit, readErr := io.ReadAll(auditR)
	if readErr != nil || !bytes.Contains(audit, []byte("WRITES ")) || !bytes.Contains(audit, []byte("DONE")) || bytes.Contains(audit, []byte("UNSAFE_WRITE")) {
		t.Fatalf("actual writer-call audit failed: %v %s", readErr, audit)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		raw, _ := os.ReadFile(path + logsink.CaptureReceiptSuffix)
		if bytes.Contains(raw, []byte(`"crash":"complete"`)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("collector completion missing: %s", raw)
		}
		time.Sleep(5 * time.Millisecond)
	}
	check()
	data, err := os.ReadFile(path + ".crash")
	if err != nil || !bytes.Contains(data, []byte("panic:")) {
		t.Fatalf("sanitized crash missing: %v %s", err, data)
	}
}

// captureInheritedFiles keeps exactly one os.File per inherited descriptor for the
// child's lifetime. A second, short-lived wrapper over the same descriptor would be
// collected, and its finalizer would close the descriptor under the retained one.
var captureInheritedFiles struct {
	sync.Mutex
	files map[uintptr]*os.File
}

// captureInheritedFile returns the one retained owner of fd, creating it on first
// use; name labels the first use only.
func captureInheritedFile(fd uintptr, name string) *os.File {
	captureInheritedFiles.Lock()
	defer captureInheritedFiles.Unlock()
	if f := captureInheritedFiles.files[fd]; f != nil {
		return f
	}
	if captureInheritedFiles.files == nil {
		captureInheritedFiles.files = map[uintptr]*os.File{}
	}
	f := os.NewFile(fd, name)
	captureInheritedFiles.files[fd] = f
	return f
}

// Test-only clock/read seams live in the collector executable, never in worker
// goroutines (which the runtime freezes while dumping).
func configureCaptureV2CollectorFixture() {
	if len(os.Args) < 3 || os.Args[1] != "worker" || os.Args[2] != "start" {
		return
	}
	configureCaptureAllocationProfile()
	if os.Getenv("WEFT_CAPTURE_V2_WRITE_AUDIT") == "1" {
		control := captureInheritedFile(12, "write-audit")
		var leaked sync.Once
		collectorDiskWriteObserved = func(path string, data []byte) {
			captureAuditWrites.Add(1)
			if strings.Contains(path, "SYNTHETIC_FATAL_CREDENTIAL_1549") || bytes.Contains(data, []byte("SYNTHETIC_FATAL_CREDENTIAL_1549")) {
				leaked.Do(func() { _, _ = io.WriteString(control, "UNSAFE_WRITE\n") })
			}
		}
	}
	role := os.Getenv("WEFT_CAPTURE_LIFECYCLE_ROLE")
	if role == "" {
		return
	}
	control := captureInheritedFile(12, "capture-cue")
	if role == "ordinary-stall" || role == "post-exit-stall" {
		collectorCrashBudget = 20 * time.Second
		collectorReleaseGrace = 200 * time.Millisecond
		wait := func() {
			_, _ = io.WriteString(control, "SYNC_WAIT\n")
			var b [1]byte
			_, _ = captureInheritedFile(13, "stall-release").Read(b[:])
		}
		if role == "ordinary-stall" {
			collectorOrdinaryBudget = 150 * time.Millisecond
			collectorOrdinarySync = func(s *logsink.Sink) error { wait(); return s.SyncCaptured() }
		} else {
			collectorPostExitBudget = 150 * time.Millisecond
			collectorCrashSync = func(f *os.File) error { wait(); return f.Sync() }
		}
		return
	}

	if role == "ordinary-blocked" {
		var once sync.Once
		collectorBeforeRead = func(fd int) int {
			if fd == 3 {
				once.Do(func() {
					var b [1]byte
					_, _ = captureInheritedFile(13, "ordinary-release").Read(b[:])
					captureFinalizerProbe("ordinary-release", 13)
				})
			}
			return 32 << 10
		}
	}

	if role == "crash-sync-failure" {
		collectorCrashSync = func(*os.File) error { return syscall.EIO }
	}
	if role == "receipt-sync-failure" {
		collectorReceiptSync = func(*os.File) error { return syscall.EIO }
		return
	}
	if role == "host-loss-sync" || role == "post-exit-expiry" || role == "truncated" || role == "invalid-frame" {
		collectorCrashBudget = 20 * time.Second
		collectorOrdinaryGrace = 50 * time.Millisecond
		if role == "post-exit-expiry" {
			collectorPostExitBudget = 150 * time.Millisecond
		}
		collectorCrashSync = func(f *os.File) error {
			_, _ = io.WriteString(control, "SYNC_WAIT\n")
			var b [1]byte
			_, _ = captureInheritedFile(13, "sync-release").Read(b[:])
			captureFinalizerProbe("sync-release", 12, 13)
			return f.Sync()
		}
		collectorOrdinaryEnded = func() { _, _ = io.WriteString(control, "ORDINARY_ENDED\n") }
		if role == "truncated" || role == "invalid-frame" {
			collectorManagedFailed = func() { _, _ = io.WriteString(control, "MANAGED_FAILURE_LATCHED\n") }
		}
		collectorLossObserved = func(reason string) {
			if reason == "crash_deadline" {
				_, _ = io.WriteString(control, "POST_EXPIRED\n")
			}
		}
	}

	var once sync.Once
	collectorReadObserved = func(fd int) {
		if fd == 6 && strings.HasPrefix(role, "trickle") {
			once.Do(func() { _, _ = io.WriteString(control, "CUE\n") })
		}
	}
	if strings.HasPrefix(role, "trickle") {
		collectorCrashBudget = 300 * time.Millisecond
		collectorReleaseGrace = 200 * time.Millisecond
		collectorBeforeRead = func(fd int) int {
			if fd == 6 || fd == 9 {
				time.Sleep(10 * time.Millisecond)
				return 64
			}
			return 32 << 10
		}
	}
	if role == "shutdown-crash-inverse" {
		collectorOrdinaryGrace = 50 * time.Millisecond
		collectorCrashBudget = 20 * time.Second
		collectorOrdinaryEnded = func() { _, _ = io.WriteString(control, "ORDINARY_ENDED\n") }
	}
	if role == "shutdown-crash" {
		collectorCrashBudget = 20 * time.Second
		var held sync.Once
		collectorBeforeRead = func(fd int) int {
			if fd == 9 {
				held.Do(func() { time.Sleep(1400 * time.Millisecond) })
			}
			return 32 << 10
		}
	}
}

// The runtime freezes this goroutine while it owns CaptureClient's full-frame
// mutex. Only process death can close the truncated envelope's physical pipe.
type frozenCaptureFrameWriter struct {
	io.WriteCloser
	freeze    atomic.Bool
	forwarded chan struct{}
}

func (w *frozenCaptureFrameWriter) Write(p []byte) (int, error) {
	if w.freeze.Load() {
		n, e := w.WriteCloser.Write(p[:len(p)/2])
		close(w.forwarded)
		if e != nil || n == 0 {
			return n, e
		}
		select {}
	}
	return w.WriteCloser.Write(p)
}

func TestCaptureV2LifecycleChild(t *testing.T) {
	role := os.Getenv("WEFT_CAPTURE_LIFECYCLE_ROLE")
	if role == "" {
		return
	}
	control := captureInheritedFile(3, "capture-control")
	release := captureInheritedFile(4, "capture-release")
	original := captureCollectorCommand
	captureCollectorCommand = func(exe, path string) *exec.Cmd {
		cmd := original(exe, path)
		cmd.ExtraFiles = []*os.File{control}
		if role == "host-loss-sync" || role == "post-exit-expiry" || role == "truncated" || role == "invalid-frame" || role == "ordinary-stall" || role == "post-exit-stall" {
			cmd.ExtraFiles = append(cmd.ExtraFiles, release)
		}
		return cmd
	}
	var managed io.WriteCloser
	if role == "invalid-frame" {
		captureClientFactory = func(data io.WriteCloser, ack io.ReadCloser) *logsink.CaptureClient {
			managed = data
			return logsink.NewCaptureClient(data, ack)
		}
	}
	var frozen *frozenCaptureFrameWriter
	if role == "truncated" {
		captureClientFactory = func(data io.WriteCloser, ack io.ReadCloser) *logsink.CaptureClient {
			frozen = &frozenCaptureFrameWriter{WriteCloser: data, forwarded: make(chan struct{})}
			return logsink.NewCaptureClient(frozen, ack)
		}
	}
	before, _ := os.Stdout.Stat()
	c, err := startCapture(os.Getenv("WEFT_CAPTURE_V2_PATH"))
	if role == "receipt-sync-failure" {
		after, _ := os.Stdout.Stat()
		if err == nil || !os.SameFile(before, after) {
			t.Fatal("unsynced receipt exposed capture descriptors")
		}
		_, _ = io.WriteString(control, "STARTUP_REFUSED\n")
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if role == "ordinary-stall" {
		started := time.Now()
		e := c.Close()
		if e == nil || time.Since(started) > 3*time.Second {
			t.Fatalf("ordinary shutdown did not refuse within its own backstop: %v", e)
		}
		_, _ = io.WriteString(control, "CLOSE_REFUSED\n")
		return
	}
	if role == "clean" {
		holder := exec.Command("/bin/sleep", "5")
		holder.Stdout = os.Stdout
		holder.Stderr = os.Stderr
		if err = holder.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Process.Kill(); _ = holder.Wait() }()
		_, _ = os.Stdout.WriteString("ordinary lowercase control\nABC")
		_, _ = os.Stderr.WriteString("stderr lowercase control\nABC")
		w, e := c.client.OpenOwned("diagnostic")
		if e != nil {
			t.Fatal(e)
		}
		_, _ = w.Write([]byte("ABC"))
		if _, e = c.client.OpenOwned("diagnostic"); e != nil {
			t.Fatal(e)
		} // accepted-prefix barrier
		_, _ = io.WriteString(control, "PREFIX_ACCEPTED\n")
		start := time.Now()
		e = c.Close()
		if e != nil || time.Since(start) > 2500*time.Millisecond {
			t.Fatalf("clean Close not orderly/bounded: %v", e)
		}
		if e = holder.Process.Signal(syscall.Signal(0)); e != nil {
			t.Fatal("descendant ended before Close completed")
		}
		_, _ = io.WriteString(control, "CLOSED\n")
		return
	}
	if role == "truncated" {
		owned, e := c.client.OpenOwned("diagnostic")
		if e != nil {
			t.Fatal(e)
		}
		frozen.freeze.Store(true)
		go func() { _, _ = owned.Write(bytes.Repeat([]byte("x"), 8192)) }()
		<-frozen.forwarded
		_, _ = io.WriteString(control, "FRAME_PREFIX\n")
	}
	if role == "invalid-frame" {
		if e := logsink.NewCaptureFrameWriter(managed).WriteFrame(map[string]any{"version": 2, "op": "INVALID-MANAGED-FRAME", "sequence": 999}); e != nil {
			t.Fatal(e)
		}
	}
	if role == "shutdown-crash" || role == "shutdown-crash-inverse" {
		_, _ = c.shutdown.Write([]byte{'S'})
	}
	ready, park := make(chan struct{}, 1024), make(chan struct{})
	for n := 0; n < 1024; n++ {
		go func() { ready <- struct{}{}; <-park }()
	}
	for n := 0; n < 1024; n++ {
		<-ready
	}
	_, _ = io.WriteString(control, "WARM\n")
	var b [1]byte
	_, _ = release.Read(b[:])
	sig := syscall.SIGQUIT
	if role == "trickle-ill" {
		sig = syscall.SIGILL
	}
	_ = syscall.Kill(os.Getpid(), sig)
	select {}
}

func runCaptureLifecycle(t *testing.T, role string) ([]byte, []byte) {
	t.Helper()
	self, _ := os.Executable()
	path := filepath.Join(t.TempDir(), "worker.log")
	cr, cw, _ := os.Pipe()
	rr, rw, _ := os.Pipe()
	defer func() { _ = cr.Close() }()
	defer func() { _ = cw.Close() }()
	defer func() { _ = rr.Close() }()
	defer func() { _ = rw.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestCaptureV2LifecycleChild$")
	cmd.ExtraFiles = []*os.File{cw, rr}
	cmd.Env = captureV2Environment("WEFT_CAPTURE_LIFECYCLE_ROLE="+role, "WEFT_CAPTURE_V2_PATH="+path, "WEFT_API_TOKEN=ABCDEFGH")
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = rw.Close()
		_ = cr.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.Copy(io.Discard, cr)
	}()
	_ = cw.Close()
	_ = rr.Close()
	_ = cr.SetReadDeadline(time.Now().Add(25 * time.Second))
	reader := bufio.NewReader(cr)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("fixture did not reach warm barrier: %v %s", err, diagnostics.String())
	}
	if role == "ordinary-stall" {
		_ = cr.SetReadDeadline(time.Now().Add(4 * time.Second))
		syncWait := line == "SYNC_WAIT\n"
		for line != "CLOSE_REFUSED\n" {
			line, err = reader.ReadString('\n')
			if err != nil {
				t.Fatalf("ordinary backstop did not complete Close: %v", err)
			}
			syncWait = syncWait || line == "SYNC_WAIT\n"
		}
		if !syncWait {
			t.Fatal("ordinary sync did not reach stall barrier")
		}
		if e := cmd.Wait(); e != nil {
			t.Fatal(e)
		}
		if _, e := io.ReadAll(reader); e != nil {
			t.Fatal("collector did not exit at ordinary backstop: ", e)
		}
		receipt, _ := os.ReadFile(path + logsink.CaptureReceiptSuffix)
		return nil, receipt
	}
	if role == "receipt-sync-failure" {
		for line == "DONE\n" {
			line, err = reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
		}
		if line != "STARTUP_REFUSED\n" {
			t.Fatal(line)
		}
		if err = cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		return nil, nil
	}
	if role == "truncated" {
		if line != "FRAME_PREFIX\n" {
			t.Fatal("managed writer did not freeze mid-envelope: " + line)
		}
		line, err = reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
	}
	if role == "invalid-frame" {
		failureSeen, warmSeen := false, false
		for !failureSeen || !warmSeen {
			switch line {
			case "MANAGED_FAILURE_LATCHED\n":
				failureSeen = true
			case "WARM\n":
				warmSeen = true
			default:
				t.Fatalf("unexpected pre-fatal phase: %q", line)
			}
			if failureSeen && warmSeen {
				break
			}
			line, err = reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
		}
		line = "WARM\n"
	}
	if role == "shutdown-crash-inverse" {
		warm, ordinary := false, false
		for !warm || !ordinary {
			switch line {
			case "WARM\n":
				warm = true
			case "ORDINARY_ENDED\n":
				ordinary = true
			default:
				t.Fatalf("unexpected inverse-shutdown phase: %q", line)
			}
			if warm && ordinary {
				break
			}
			line, err = reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
		}
		line = "WARM\n"
	}
	var earlyCompletion []byte
	if role == "clean" {
		if line != "PREFIX_ACCEPTED\n" {
			t.Fatal(line)
		}
		for {
			line, err = reader.ReadString('\n')
			if err != nil {
				t.Fatalf("clean Close missing: %v %q", err, line)
			}
			if line == "CLOSED\n" {
				break
			}
			earlyCompletion = append(earlyCompletion, line...)
		}
		if err = cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	} else {
		if line != "WARM\n" {
			t.Fatal(line)
		}
		_, _ = rw.Write([]byte{'Q'})
		if strings.HasPrefix(role, "trickle") {
			line, err = reader.ReadString('\n')
			if err != nil || line != "CUE\n" {
				t.Fatalf("no observed fatal cue: %v %q", err, line)
			}
		}
		started := time.Now()
		err = cmd.Wait()
		var fatal *exec.ExitError
		if ctx.Err() != nil || !errors.As(err, &fatal) || fatal.ExitCode() != 2 {
			t.Fatalf("fatal exit was not natural: %v %s", err, diagnostics.String())
		}
		if strings.HasPrefix(role, "trickle") && time.Since(started) > 4*time.Second {
			t.Fatal("worker stayed backpressured beyond observed crash deadline")
		}
	}
	if role == "post-exit-stall" {
		_ = cr.SetReadDeadline(time.Now().Add(3 * time.Second))
		completion, e := io.ReadAll(reader)
		if e != nil || !bytes.Contains(completion, []byte("SYNC_WAIT\n")) {
			t.Fatalf("collector survived post-exit persistence backstop: %v %s", e, completion)
		}
		receipt, _ := os.ReadFile(path + logsink.CaptureReceiptSuffix)
		return nil, receipt
	}
	if role == "host-loss-sync" || role == "post-exit-expiry" || role == "truncated" || role == "invalid-frame" {
		syncWait, ordinary, expired, managed := false, false, false, role == "invalid-frame"
		for !syncWait || !ordinary || role == "post-exit-expiry" && !expired || role == "truncated" && !managed {
			phase, e := reader.ReadString('\n')
			if e != nil {
				t.Fatalf("post-exit phase missing: %v %q sync=%t ordinary=%t expired=%t", e, phase, syncWait, ordinary, expired)
			}
			switch phase {
			case "MANAGED_FAILURE_LATCHED\n":
				managed = true
			case "SYNC_WAIT\n":
				syncWait = true
			case "ORDINARY_ENDED\n":
				ordinary = true
			case "POST_EXPIRED\n":
				expired = true
			}
		}
		_, _ = rw.Write([]byte{'P'})
	}
	completion, readErr := io.ReadAll(reader)
	completion = append(earlyCompletion, completion...)
	if readErr != nil || !bytes.Contains(completion, []byte("DONE\n")) {
		t.Fatalf("collector process completion missing: %v %q", readErr, completion)
	}
	deadline := time.Now().Add(6 * time.Second)
	var receipt []byte
	for {
		receipt, _ = os.ReadFile(path + logsink.CaptureReceiptSuffix)
		if bytes.Contains(receipt, []byte(`"reason":"fatal_write_deadline"`)) || bytes.Contains(receipt, []byte(`"reason":"eof_synced"`)) || bytes.Contains(receipt, []byte(`"reason":"clean_close"`)) || bytes.Contains(receipt, []byte(`"reason":"crash_deadline"`)) || bytes.Contains(receipt, []byte(`"reason":"io_failure"`)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("collector final receipt unavailable: %s", receipt)
		}
		time.Sleep(time.Millisecond * 5)
	}
	data, _ := os.ReadFile(path)
	if role != "clean" {
		data, _ = os.ReadFile(path + ".crash")
	}
	return data, receipt
}
func TestWorkerLogCaptureFatalWriteDeadlineTrickleReader(t *testing.T) {
	cliartifact.ParallelProcess(t)
	_, receipt := runCaptureLifecycle(t, "trickle")
	if !bytes.Contains(receipt, []byte(`"crash":"lost"`)) || !bytes.Contains(receipt, []byte("fatal_write_deadline")) {
		t.Fatalf("lost receipt missing: %s", receipt)
	}
}
func TestWorkerLogCollectorTruncatedManagedFramePreservesCrash(t *testing.T) {
	cliartifact.ParallelProcess(t)
	data, receipt := runCaptureLifecycle(t, "truncated")
	if !bytes.Contains(receipt, []byte(`"crash":"complete"`)) || !bytes.Contains(receipt, []byte("managed_frame_invalid")) || bytes.Count(data, []byte("goroutine ")) < 1024 {
		t.Fatalf("truncated envelope cancelled full crash: %s goroutines=%d", receipt, bytes.Count(data, []byte("goroutine ")))
	}
}
func TestWorkerLogCollectorCleanCloseWithInheritedWriter(t *testing.T) {
	cliartifact.ParallelProcess(t)
	data, receipt := runCaptureLifecycle(t, "clean")
	if bytes.Contains(data, []byte("ABC")) || !bytes.Contains(data, []byte("[REDACTED]")) || !bytes.Contains(data, []byte("ordinary lowercase control")) || !bytes.Contains(data, []byte("stderr lowercase control")) || !bytes.Contains(receipt, []byte(`"crash":"none"`)) {
		t.Fatalf("clean accepted-prefix finalization failed: %s %s", data, receipt)
	}
}
func TestWorkerLogCollectorShutdownKeepsCrashFinalization(t *testing.T) {
	cliartifact.ParallelProcess(t)
	data, receipt := runCaptureLifecycle(t, "shutdown-crash")
	if !bytes.Contains(receipt, []byte(`"crash":"complete"`)) || bytes.Count(data, []byte("goroutine ")) < 1024 {
		t.Fatalf("shutdown cancelled crash: %s", receipt)
	}
}

var captureAuditWrites atomic.Uint64

func captureV2CollectorCompleted() {
	captureAllocationCompleted()
	if os.Getenv("WEFT_CAPTURE_V2_WRITE_AUDIT") == "1" {
		_, _ = fmt.Fprintf(captureInheritedFile(12, "write-audit"), "WRITES %d\nDONE\n", captureAuditWrites.Load())
		captureFinalizerProbe("write-audit", 12)
	}
	if os.Getenv("WEFT_CAPTURE_LIFECYCLE_ROLE") != "" {
		_, _ = io.WriteString(captureInheritedFile(12, "capture-cue"), "DONE\n")
		captureFinalizerProbe("capture-cue", 12)
	}
}

func TestCaptureV2OwnedChild(t *testing.T) {
	if os.Getenv("WEFT_CAPTURE_V2_OWNED") != "1" {
		return
	}
	c, err := startCapture(os.Getenv("WEFT_CAPTURE_V2_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.client.OpenOwned("diagnostic")
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.client.OpenOwned("plugin")
	if err != nil {
		t.Fatal(err)
	}
	first := "ABC"
	if os.Getenv("WEFT_CAPTURE_V2_LINE_SECRET") == "1" {
		first = "ABC\n"
	}
	_, _ = a.Write([]byte(first))
	_, _ = b.Write([]byte("HELLO-ordinary-12345\n"))
	if os.Getenv("WEFT_CAPTURE_V2_ROTATION") == "1" {
		_, _ = b.Write(bytes.Repeat([]byte("~"), 128<<10))
	}
	_, _ = a.Write([]byte("DEFGH\n"))
	_ = a.Close()
	_ = b.Close()
	if os.Getenv("WEFT_CAPTURE_V2_LINE_SECRET") == "1" {
		if err = c.Close(); err != nil {
			os.Exit(3)
		}
		os.Exit(0)
	}
	// Registration must reach the collector before this credential is used by
	// either a managed writer or a child invocation.
	if err := redaction.Issued.Admit("new-secret-registration-1549"); err != nil {
		t.Fatal(err)
	}
	w, err := c.client.OpenOwned("diagnostic")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("new-secret-registration-1549\n"))
	_ = w.Close()
	result := cliexec.Run(context.Background(), cliexec.Invocation{Binary: "/bin/sh", Args: []string{"-c", "printf '6780\\n'; printf '6780\\n' >&2"}, StdoutTee: os.Stdout, StderrTee: os.Stderr})
	if result.ExitCode != 0 {
		t.Fatal(result.Err)
	}
	if err = c.Close(); err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}
func TestWorkerLogCollectorOwnedWritersStaySeparate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.log")
	self, _ := os.Executable()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestCaptureV2OwnedChild$")
	cmd.Env = captureV2Environment("WEFT_CAPTURE_V2_OWNED=1", "WEFT_CAPTURE_V2_PATH="+path, "WEFT_API_TOKEN=ABCDEFGH")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("owned child failed: %v %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"ABC", "DEFGH", "new-secret-registration-1549"} {
		if bytes.Contains(data, []byte(fragment)) {
			t.Fatalf("owned stream fragment persisted: %q %s", fragment, data)
		}
	}
	for _, safe := range []string{"[plugin] | HELLO-ordinary-12345 |", "[engine.stdout] | 6780 |", "[engine.stderr] | 6780 |"} {
		if !bytes.Contains(data, []byte(safe)) {
			t.Fatalf("owned producer/control lost: %q %s", safe, data)
		}
	}
}

func TestWorkerLogSourceLabelsLegacyFilter(t *testing.T) {
	if freshWorkerLogReaderProbe(t, "WEFT_LEGACY_FILTER_PROBE", "TestWorkerLogSourceLabelsLegacyFilter") {
		return
	}
	if workerLogsCmd.Flags().Lookup("source") == nil {
		t.Fatal("source label filter is missing")
	}
	legacy := []byte("old ordinary line\nold error line\n")
	t.Setenv("WEFT_RUNTIME_DIR", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := runtimeLayoutForTest(t, home).Workers()
	if e := os.MkdirAll(base, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(base, "legacy.log"), legacy, 0600); e != nil {
		t.Fatal(e)
	}
	var view bytes.Buffer
	cmd := workerLogsCmd
	oldSource, _ := cmd.Flags().GetString("source")
	oldLegacy, _ := cmd.Flags().GetBool("allow-legacy")
	oldErr := cmd.ErrOrStderr()
	_ = cmd.Flags().Set("allow-legacy", "true")
	cmd.SetErr(io.Discard)
	defer func() { _ = cmd.Flags().Set("allow-legacy", fmt.Sprint(oldLegacy)); cmd.SetErr(oldErr) }()
	previousOut := cmd.OutOrStdout()
	defer func() { _ = cmd.Flags().Set("source", oldSource); cmd.SetOut(previousOut) }()
	for _, source := range []string{"", "unknown"} {
		view.Reset()
		cmd.SetOut(&view)
		_ = cmd.Flags().Set("source", source)
		if e := runWorkerLogs(cmd, "legacy", 100, testRuntimeInputs()); e != nil {
			t.Fatal(e)
		}
		if !bytes.Contains(view.Bytes(), legacy) {
			t.Fatalf("worker logs lost legacy lines with source=%q: %s", source, view.String())
		}
	}

	if !bytes.Equal(logsink.FilterSource(legacy, ""), legacy) || !bytes.Equal(logsink.FilterSource(legacy, "unknown"), legacy) {
		t.Fatal("legacy unlabeled lines lost")
	}
	mixed := []byte("[stdout] | [stderr] | forged |\n[stderr] | real |\nold line\n")
	if got := logsink.FilterSource(mixed, "stderr"); string(got) != "[stderr] | real |\n" {
		t.Fatalf("payload-derived label: %q", got)
	}
	if got := logsink.FilterSource(mixed, "unknown"); string(got) != "old line\n" {
		t.Fatalf("legacy filtering changed: %q", got)
	}

}

func TestWorkerLogCollectorExactCrossRecordSplits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.log")
	self, _ := os.Executable()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestCaptureV2OwnedChild$")
	cmd.Env = captureV2Environment("WEFT_CAPTURE_V2_OWNED=1", "WEFT_CAPTURE_V2_LINE_SECRET=1", "WEFT_CAPTURE_V2_PATH="+path, "WEFT_API_TOKEN=ABC\nDEFGH")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("real exact stream failed: %v %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("ABC")) || bytes.Contains(data, []byte("DEFGH")) {
		t.Fatalf("exact stream released cross-record credential fragment: %s", data)
	}
	if !bytes.Contains(data, []byte("HELLO-ordinary-12345")) {
		t.Fatal("unrelated exact producer was changed")
	}
}

func TestWorkerLogCollectorHostLossCrashDrainBeyondOrdinaryGrace(t *testing.T) {
	cliartifact.ParallelProcess(t)
	_, receipt := runCaptureLifecycle(t, "host-loss-sync")
	if !bytes.Contains(receipt, []byte(`"crash":"complete"`)) {
		t.Fatalf("ordinary grace cancelled post-exit crash: %s", receipt)
	}
}
func TestWorkerLogCollectorCrashDeadlineRecordsLost(t *testing.T) {
	cliartifact.ParallelProcess(t)
	_, receipt := runCaptureLifecycle(t, "post-exit-expiry")
	if !bytes.Contains(receipt, []byte(`"reason":"crash_deadline"`)) || !bytes.Contains(receipt, []byte(`"crash":"lost"`)) {
		t.Fatalf("post-exit deadline missing: %s", receipt)
	}
}
func TestWorkerLogCaptureCrashReceiptSyncFailure(t *testing.T) {
	cliartifact.ParallelProcess(t)
	runCaptureLifecycle(t, "receipt-sync-failure")
}

func captureV2Environment(extra ...string) []string {
	keys := map[string]bool{}
	for _, key := range redaction.EnvKeys() {
		keys[strings.ToUpper(key)] = true
	}
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !keys[strings.ToUpper(key)] {
			env = append(env, entry)
		}
	}
	return append(env, extra...)
}

func TestWorkerLogCollectorManagedFramesLifecycle(t *testing.T) {
	for n, raw := range []string{`{"version":2,"version":1,"op":"OPEN"}`, `{"version":2,"op":"OPEN","shared":null}`, `{"version":2,"op":"OPEN","unknown":1}`, `{"version":2} {"version":1}`} {
		if _, err := decodeCaptureFrame([]byte(raw)); err == nil {
			t.Fatalf("invalid managed envelope %d accepted", n)
		}
	}
	if _, err := decodeCaptureFrame([]byte(`{"version":2,"op":"OPEN","sequence":1,"id":1,"source":"diagnostic"}`)); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerLogCollectorCrashSyncFailureRecordsLost(t *testing.T) {
	cliartifact.ParallelProcess(t)
	_, receipt := runCaptureLifecycle(t, "crash-sync-failure")
	if !bytes.Contains(receipt, []byte(`"crash":"lost"`)) || !bytes.Contains(receipt, []byte(`"reason":"io_failure"`)) {
		t.Fatalf("failed sync published complete receipt: %s", receipt)
	}
}

func TestCaptureV2BackpressureChild(t *testing.T) {
	if os.Getenv("WEFT_CAPTURE_LIFECYCLE_ROLE") != "ordinary-blocked" {
		return
	}
	control := captureInheritedFile(3, "ordinary-control")
	release := captureInheritedFile(4, "ordinary-release")
	original := captureCollectorCommand
	captureCollectorCommand = func(exe, path string) *exec.Cmd {
		cmd := original(exe, path)
		cmd.ExtraFiles = []*os.File{control, release}
		return cmd
	}
	c, e := startCapture(os.Getenv("WEFT_CAPTURE_V2_PATH"))
	if e != nil {
		t.Fatal(e)
	}
	_, _ = io.WriteString(control, "WRITING\n")
	payload := bytes.Repeat([]byte("6780"), 1<<19)
	n, e := os.Stdout.Write(append(payload, '\n'))
	if e != nil || n != len(payload)+1 {
		t.Fatalf("ordinary write lost backpressure: n=%d err=%v", n, e)
	}
	_, _ = io.WriteString(control, "WRITTEN\n")
	if e = c.Close(); e != nil {
		t.Fatal(e)
	}
	_, _ = io.WriteString(control, "CLOSED\n")
}
func TestWorkerLogCollectorBlockingBackpressure(t *testing.T) {
	self, _ := os.Executable()
	path := filepath.Join(t.TempDir(), "worker.log")
	cr, cw, _ := os.Pipe()
	rr, rw, _ := os.Pipe()
	defer func() { _ = cr.Close(); _ = rw.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestCaptureV2BackpressureChild$")
	cmd.ExtraFiles = []*os.File{cw, rr}
	cmd.Env = captureV2Environment("WEFT_CAPTURE_LIFECYCLE_ROLE=ordinary-blocked", "WEFT_CAPTURE_V2_PATH="+path, "WEFT_API_TOKEN=ABCDEFGH")
	var diag bytes.Buffer
	cmd.Stderr = &diag
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = rw.Close()
		_ = cr.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, _ = io.Copy(io.Discard, cr)
	}()
	_ = cw.Close()
	_ = rr.Close()
	_ = cr.SetReadDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReader(cr)
	if line, e := reader.ReadString('\n'); e != nil || line != "WRITING\n" {
		t.Fatalf("write barrier absent: %v %q %s", e, line, diag.String())
	}
	_ = cr.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	if line, e := reader.ReadString('\n'); e == nil {
		t.Fatalf("ordinary write completed before its reader was released: %q", line)
	} else if !errors.Is(e, os.ErrDeadlineExceeded) {
		t.Fatal(e)
	}
	_ = cr.SetReadDeadline(time.Now().Add(20 * time.Second))
	_, _ = rw.Write([]byte{'R'})
	tail, e := io.ReadAll(reader)
	if e != nil {
		t.Fatal(e)
	}
	if e = cmd.Wait(); e != nil {
		t.Fatalf("ordinary writer failed: %v %s", e, diag.String())
	}
	for _, want := range []string{"WRITTEN\n", "CLOSED\n", "DONE\n"} {
		if !bytes.Contains(tail, []byte(want)) {
			t.Fatalf("ordinary completion missing %s: %s", want, tail)
		}
	}
	data, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if count := bytes.Count(data, []byte("6780")); count != 1<<19 {
		t.Fatalf("ordinary bytes lost under blocking backpressure: %d records", count)
	}
}

func TestWorkerLogCollectorExactSplitAcrossRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.log")
	self, _ := os.Executable()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestCaptureV2OwnedChild$")
	cmd.Env = captureV2Environment("WEFT_CAPTURE_V2_OWNED=1", "WEFT_CAPTURE_V2_LINE_SECRET=1", "WEFT_CAPTURE_V2_ROTATION=1", "WEFT_TEST_ROTATING_COLLECTOR=1", "WEFT_CAPTURE_V2_PATH="+path, "WEFT_API_TOKEN=ABC\nDEFGH")
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("rotation producer failed: %v %s", e, out)
	}
	if _, e := os.Stat(path + ".1"); e != nil {
		t.Fatal("continuation output did not rotate: ", e)
	}
	paths, _ := filepath.Glob(path + "*")
	var all []byte
	for _, p := range paths {
		b, e := os.ReadFile(p)
		if e != nil {
			t.Fatal(e)
		}
		all = append(all, b...)
		if bytes.Contains(b, []byte("ABC")) || bytes.Contains(b, []byte("DEFGH")) {
			t.Fatalf("rotation/continuation released an owned secret fragment in %s: %s", filepath.Base(p), b)
		}
	}
	if !bytes.Contains(all, []byte("[REDACTED]")) || bytes.Count(all, []byte("~")) != 128<<10 {
		t.Fatal("rotation lost independent producer output")
	}
}

func TestWorkerLogCollectorSidecarNamespace(t *testing.T) {
	for _, mode := range []string{"rotation", "crash"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "worker.log")
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			test := "^TestCaptureV2OwnedChild$"
			env := captureV2Environment("WEFT_CAPTURE_V2_OWNED=1", "WEFT_CAPTURE_V2_ROTATION=1", "WEFT_TEST_ROTATING_COLLECTOR=1", "WEFT_CAPTURE_V2_PATH="+path, "WEFT_API_TOKEN=ABCDEFGH")
			if mode == "crash" {
				test = "^TestCaptureV2CrashChild$"
				env = captureV2Environment("WEFT_CAPTURE_V2_CRASH=1", "WEFT_CAPTURE_V2_PATH="+path, "WEFT_API_TOKEN=SYNTHETIC_FATAL_CREDENTIAL_1549")
			}
			cmd := exec.CommandContext(ctx, self, "-test.run="+test)
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if mode == "rotation" && err != nil {
				t.Fatalf("rotation capture failed: %v %s", err, out)
			}
			if mode == "crash" {
				var fatal *exec.ExitError
				if !errors.As(err, &fatal) || fatal.ExitCode() != 2 {
					t.Fatalf("expected natural fatal exit: %v %s", err, out)
				}
				for {
					receipt, _ := os.ReadFile(path + logsink.CaptureReceiptSuffix)
					if bytes.Contains(receipt, []byte(`"crash":"complete"`)) {
						break
					}
					if ctx.Err() != nil {
						t.Fatalf("collector completion missing: %s", receipt)
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			control := path + ".1"
			if mode == "crash" {
				control = logsink.CrashPath(path)
			}
			for _, name := range []string{control, path + logsink.CaptureReceiptSuffix, path + logsink.GenerationSuffix} {
				if _, err := os.Stat(name); err != nil {
					t.Fatal(err)
				}
			}
			files, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				matches, err := filepath.Match("*.json", file.Name())
				if err != nil {
					t.Fatal(err)
				}
				if matches {
					t.Errorf("collector artifact matches legacy worker registry glob: %s", file.Name())
				}
			}
		})
	}
}

func TestWorkerLogCollectorOrdinaryShutdownBackstop(t *testing.T) {
	cliartifact.ParallelProcess(t)
	_, receipt := runCaptureLifecycle(t, "ordinary-stall")
	if !bytes.Contains(receipt, []byte(`"crash":"lost"`)) || !bytes.Contains(receipt, []byte("ordinary_deadline")) {
		t.Fatalf("ordinary expiry lacks durable loss evidence: %s", receipt)
	}
}
func TestWorkerLogCollectorPostExitPersistenceBackstop(t *testing.T) {
	cliartifact.ParallelProcess(t)
	_, receipt := runCaptureLifecycle(t, "post-exit-stall")
	if !bytes.Contains(receipt, []byte(`"crash":"lost"`)) || !bytes.Contains(receipt, []byte("crash_deadline")) {
		t.Fatalf("post-exit expiry lacks durable loss evidence: %s", receipt)
	}
}

func TestWorkerLogCaptureFatalSignalDeadlineTrickleReader(t *testing.T) {
	cliartifact.ParallelProcess(t)
	_, receipt := runCaptureLifecycle(t, "trickle-ill")
	if !bytes.Contains(receipt, []byte("fatal_write_deadline")) || !bytes.Contains(receipt, []byte(`"crash":"lost"`)) {
		t.Fatalf("fatal signal did not activate bounded release: %s", receipt)
	}
}

func TestWorkerLogCollectorEarlyInvalidFramePreservesCrash(t *testing.T) {
	cliartifact.ParallelProcess(t)
	data, receipt := runCaptureLifecycle(t, "invalid-frame")
	if !bytes.Contains(receipt, []byte(`"crash":"complete"`)) || !bytes.Contains(receipt, []byte("managed_frame_invalid")) || bytes.Count(data, []byte("goroutine ")) < 1024 {
		t.Fatalf("early managed failure cancelled crash: %s goroutines=%d", receipt, bytes.Count(data, []byte("goroutine ")))
	}
}

func TestWorkerLogCollectorShutdownBeforeCrashObservation(t *testing.T) {
	cliartifact.ParallelProcess(t)
	data, receipt := runCaptureLifecycle(t, "shutdown-crash-inverse")
	if !bytes.Contains(receipt, []byte(`"crash":"complete"`)) || bytes.Count(data, []byte("goroutine ")) < 1024 {
		t.Fatalf("ordinary EOF before crash observation cancelled private crash stream: %s goroutines=%d", receipt, bytes.Count(data, []byte("goroutine ")))
	}
}
