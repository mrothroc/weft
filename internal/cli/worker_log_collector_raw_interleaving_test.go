//go:build darwin || linux

package cli

import (
	"bufio"
	"context"
	"flag"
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

	coreexec "wefthq.dev/weft/core/executor"
	iexec "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/logsink"
)

const rawCaptureSecret = "qWertyOpaqueFirstHalfABCD01234567zXcvbnOpaqueSecondHalfEFGH98765432"

// forwardedReceipt acknowledges ONLY after the real live tee's Write returned.
// Engine-emitted receipts cannot prove forwarding through the host copy goroutine.
type forwardedReceipt struct {
	writer io.Writer
	needle string
	seen   string
	once   sync.Once
	ack    chan struct{}
}

func (w *forwardedReceipt) Write(p []byte) (int, error) {
	n, err := w.writer.Write(p)
	if err == nil {
		w.seen += string(p[:n])
		if strings.Contains(w.seen, w.needle) {
			w.once.Do(func() { close(w.ack) })
		}
	}
	return n, err
}

func TestRawCaptureEngineChild(t *testing.T) {
	args := flag.Args()
	if len(args) != 2 {
		t.Skip("fake engine subprocess")
	}
	conn, err := os.OpenFile(args[0], os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if args[1] == "group" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		child := exec.Command(exe, "-test.run=^TestRawCaptureEngineChild$", "--", args[0], "grandchild")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err = child.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err = fmt.Fprintf(os.Stdout, "GROUP_FIXTURE parent=%d child=%d\n", os.Getpid(), child.Process.Pid); err != nil {
			t.Fatal(err)
		}
		if _, err = conn.Write([]byte("G")); err != nil {
			t.Fatal(err)
		}
		if err = child.Wait(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if args[1] == "grandchild" {
		if _, err = io.ReadFull(conn, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
	}
	half := len(rawCaptureSecret) / 2
	if args[1] == "inject" {
		_, err = io.WriteString(os.Stdout, "\nINJECTION\n")
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	padding := ""
	if args[1] == "large" {
		padding = strings.Repeat("p", 32768)
	}
	if _, err = io.WriteString(os.Stdout, padding+"SOURCE_PREFIX "+rawCaptureSecret[:half]); err != nil {
		t.Fatal(err)
	}
	if _, err = io.ReadFull(conn, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if args[1] == "grandchild" {
		err = os.WriteFile(filepath.Join(filepath.Dir(args[0]), "workspace-write-after-release"), []byte("old engine wrote"), 0600) // #nosec G703 -- Parent-owned fake-engine workspace.
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = io.WriteString(os.Stdout, rawCaptureSecret[half:]+" SOURCE_SUFFIX\n"); err != nil {
		t.Fatal(err)
	}
}

type rawEngine struct {
	connection *os.File
	events     <-chan iexec.Event
	listener   *os.File
	forwarded  *forwardedReceipt
}

func startRawEngine(t *testing.T, ctx context.Context, mode string, verbosity coreexec.Verbosity, needle string) (*rawEngine, <-chan struct{}) {
	t.Helper()
	// A FIFO carries only the release barrier. Output receipts come from the actual live tee.
	log := os.Getenv("WEFT_TEST_CAPTURE_LOG")
	base := filepath.Dir(log)
	if log == "" {
		base = t.TempDir()
	}
	// The supervising parent owns this tree even if a mutated worker hard-exits.
	dir, err := os.MkdirTemp(base, "engine-") // #nosec G703 -- Parent supplies a private fixture log directory.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) }) // #nosec G703 -- The unique directory was created by MkdirTemp above.
	socket := filepath.Join(dir, "s")
	if err = syscall.Mkfifo(socket, 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := os.OpenFile(socket, os.O_RDWR, 0600) // #nosec G703 -- FIFO created immediately above in the private fixture directory.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ack := make(chan struct{})
	receipt := &forwardedReceipt{needle: needle, ack: ack}
	engine := &cliexec.CLIExecutor{Binary: exe, Args: []string{"-test.run=^TestRawCaptureEngineChild$", "--", socket, mode}, Stdin: true, Verbosity: verbosity,
		StdoutTransform: func(capture, tee io.Writer) io.Writer {
			receipt.writer = tee
			return io.MultiWriter(capture, receipt)
		},
	}
	events, err := engine.Execute(ctx, dir, &iexec.Quest{Task: iexec.TaskIdentity{ID: "raw-output-fixture", Description: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	connection := listener
	return &rawEngine{connection: connection, events: events, listener: listener, forwarded: receipt}, ack
}
func waitForwarded(t *testing.T, ctx context.Context, ack <-chan struct{}) {
	t.Helper()
	select {
	case <-ack:
	case <-ctx.Done():
		t.Fatal("live tee forwarding receipt missing")
	}
}
func finishRawEngine(t *testing.T, e *rawEngine, release bool) {
	t.Helper()
	if release {
		if _, err := e.connection.Write([]byte("F")); err != nil {
			t.Fatal(err)
		}
	}
	for range e.events {
	}
	_ = e.connection.Close()
	_ = e.listener.Close()
}

func TestWorkerRawCaptureChild(t *testing.T) {
	mode := os.Getenv("WEFT_TEST_RAW_CAPTURE")
	if mode == "" {
		t.Skip("subprocess helper")
	}
	control := os.NewFile(3, "test-control")
	syscall.CloseOnExec(3)
	defer func() { _ = control.Close() }()
	path := os.Getenv("WEFT_TEST_CAPTURE_LOG")
	t.Setenv("WEFT_API_TOKEN", rawCaptureSecret)
	t.Setenv("WEFT_TEST_ROTATING_COLLECTOR", "1")
	c, err := startCapture(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	half := len(rawCaptureSecret) / 2
	switch mode {
	case "structured":
		slog.Info(rawCaptureSecret + strings.Repeat("padding ", 8192))
	case "contiguous":
		_, _ = io.WriteString(os.Stdout, "UNSPLIT "+rawCaptureSecret+"\n")
	default:
		// This control MUST be redacted by the same collector and known-secret inventory.
		_, _ = io.WriteString(os.Stdout, "UNSPLIT "+rawCaptureSecret+"\n")
		if strings.HasPrefix(mode, "engine") || mode == "concurrent" || mode == "quiet" {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			verbosity := coreexec.VerbosityVerbose
			if mode == "engine-default" {
				verbosity = coreexec.VerbosityDefault
			}
			if mode == "quiet" {
				verbosity = coreexec.VerbosityQuiet
			}
			first, ack := startRawEngine(t, ctx, "prefix", verbosity, rawCaptureSecret[:half])
			waitForwarded(t, ctx, ack)
			if mode == "concurrent" {
				second, injected := startRawEngine(t, ctx, "inject", verbosity, "INJECTION")
				waitForwarded(t, ctx, injected)
				finishRawEngine(t, second, false)
			} else {
				if _, err = io.WriteString(os.Stderr, "\nINJECTION\n"); err != nil {
					t.Fatal(err)
				}
			}
			finishRawEngine(t, first, true)
		} else {
			padding := ""
			if mode == "large" {
				padding = strings.Repeat("p", 32768)
			}
			if _, err = io.WriteString(os.Stdout, padding+"SOURCE_PREFIX "+rawCaptureSecret[:half]); err != nil {
				t.Fatal(err)
			}
			target := os.Stderr
			if mode == "same-fd" {
				target = os.Stdout
			}
			injected := make(chan error, 1)
			go func() { _, e := io.WriteString(target, "\nINJECTION\n"); injected <- e }()
			if err = <-injected; err != nil {
				t.Fatal(err)
			}
			if _, err = io.WriteString(os.Stdout, rawCaptureSecret[half:]+" SOURCE_SUFFIX\n"); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Rotate the emitted source records, retaining them all in the backup inventory.
	for i := 0; i < 120; i++ {
		if _, err = io.WriteString(os.Stdout, strings.Repeat("r", 1024)+" ROTATION_CONTROL\n"); err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(os.Stdout, strings.Repeat("~", 1024)+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(control, "CLOSED\n"); err != nil {
		t.Fatal(err)
	}
}
func runRawCapture(t *testing.T, mode string) map[string]string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "worker.log")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestWorkerRawCaptureChild$")
	cmd.Env = append(os.Environ(), "WEFT_TEST_RAW_CAPTURE="+mode, "WEFT_TEST_CAPTURE_LOG="+path)
	cmd.ExtraFiles = []*os.File{w}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	if err = r.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, readErr := bufio.NewReader(r).ReadString('\n')
	if readErr != nil {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if readErr != nil || waitErr != nil || line != "CLOSED\n" {
		data, _ := os.ReadFile(path)
		t.Fatalf("raw fixture %s: control=%q read=%v wait=%v log=%s", mode, line, readErr, waitErr, data)
	}
	paths, err := filepath.Glob(path + "*")
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string)
	for _, file := range paths {

		data, e := os.ReadFile(file)
		if e != nil {
			t.Fatal(e)
		}
		files[filepath.Base(file)] = string(data)
	}
	if len(files) < 2 {
		t.Fatal("rotation did not occur")
	}
	return files
}
func assertRawInterleavingFragmentPersistence(t *testing.T, files map[string]string) {
	t.Helper()
	var all strings.Builder
	for _, data := range files {
		all.WriteString(data)
	}
	text := all.String()
	k := redaction.MinEnvValueLen
	for start := 0; start+k <= len(rawCaptureSecret); start++ {
		if strings.Contains(text, rawCaptureSecret[start:start+k]) {
			t.Fatal("qualifying raw fragment persisted")
		}
	}
	if strings.Contains(text, rawCaptureSecret) || !strings.Contains(text, "UNSPLIT "+"[REDACTED]") || !strings.Contains(text, "INJECTION") || !strings.Contains(text, "SOURCE_PREFIX") || !strings.Contains(text, "SOURCE_SUFFIX") {
		t.Fatal("missing raw-source or redaction control")
	}
	rotated := false
	for name, data := range files {
		if name != "worker.log" && strings.Contains(data, "SOURCE_PREFIX") {
			rotated = true
		}
	}
	if !rotated {
		t.Fatal("fragment source was not retained in a rotated file")
	}
}
func TestWorkerLogCapture_RawInterleavingRedacted(t *testing.T) {
	for _, arm := range []struct{ name, mode string }{
		{"host_stdout_vs_stderr/small_writes", "small"},
		{"host_stdout_vs_stderr/large_record", "large"},
		{"same_fd_multiple_writers/small_writes", "same-fd"},
		{"engine_stdout_vs_host_stderr/default", "engine-default"},
		{"engine_stdout_vs_host_stderr/verbose", "engine-verbose"},
		{"concurrent_engine_stdout/verbose", "concurrent"},
	} {
		t.Run(arm.name, func(t *testing.T) { assertRawInterleavingFragmentPersistence(t, runRawCapture(t, arm.mode)) })
	}
}
func TestWorkerLogCapture_RawInterleavingControls(t *testing.T) {
	for _, mode := range []string{"contiguous", "structured", "quiet"} {
		t.Run(mode, func(t *testing.T) {
			files := runRawCapture(t, mode)
			var all strings.Builder
			for _, data := range files {
				all.WriteString(data)
			}
			text := all.String()
			if strings.Contains(text, rawCaptureSecret) || strings.Contains(text, rawCaptureSecret[:len(rawCaptureSecret)/2]) || strings.Contains(text, rawCaptureSecret[len(rawCaptureSecret)/2:]) {
				t.Fatal("control credential persisted")
			}
			if !strings.Contains(text, "[REDACTED]") {
				t.Fatal("redaction positive control missing")
			}
		})
	}
}

// Small options exercise real Sink.Write/rotation in a subprocess, without a production testing flag.
func rotatingCollectorTestBoot() bool {
	if os.Getenv("WEFT_TEST_ROTATING_COLLECTOR") != "1" || len(os.Args) < 4 || os.Args[1] != "worker" || os.Args[2] != "start" {
		return false
	}
	path := flagArgValue(os.Args[1:], "--"+flagHeadlessLogPath)
	if path == "" {
		return false
	}
	err := runWorkerLogCollector(path, logsink.Options{MaxSizeBytes: 64 << 10, MaxBackups: 5})
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "collector fixture failed")
		os.Exit(2)
	}
	os.Exit(0)
	return true
}
