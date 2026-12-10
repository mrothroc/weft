//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const cliOutputFailureReady = "fixture: output duplication is EMFILE and stdout is full"

type cliOutputFailureLog struct {
	buffer bytes.Buffer
	ready  chan struct{}
	once   sync.Once
}

func (w *cliOutputFailureLog) Write(p []byte) (int, error) {
	n, err := w.buffer.Write(p)
	if bytes.Contains(w.buffer.Bytes(), []byte(cliOutputFailureReady)) {
		w.once.Do(func() { close(w.ready) })
	}
	return n, err
}

func (w *cliOutputFailureLog) String() string { return w.buffer.String() }

func TestSingleShotOutputConstructionFailure(t *testing.T) {
	if os.Getenv("WEFT_OUTPUT_FAILURE_CHILD") == "1" {
		cliOutputConstructionFailureChild(t)
		return
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, binary, "-test.run=^TestSingleShotOutputConstructionFailure$", "-test.timeout=12s")
	child.Env = append(os.Environ(), "WEFT_OUTPUT_FAILURE_CHILD=1")
	child.WaitDelay = time.Second
	var stdout bytes.Buffer
	stderr := &cliOutputFailureLog{ready: make(chan struct{})}
	child.Stdout, child.Stderr = &stdout, stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	joined := false
	defer func() {
		cancel()
		if !joined {
			<-done
		}
	}()
	var runErr error
	select {
	case <-stderr.ready:
	case runErr = <-done:
		joined = true
		select {
		case <-stderr.ready:
		default:
			t.Fatalf("constructor failure control not reached: %v\n%s", runErr, stderr.String())
		}
	case <-ctx.Done():
		t.Fatal("child did not establish descriptor/pipe controls")
	}
	if !joined {
		guard := time.NewTimer(2 * time.Second)
		defer guard.Stop()
		select {
		case runErr = <-done:
			joined = true
		case <-guard.C:
			t.Fatal("output construction failure attempted a blocking stdout write")
		}
	}
	if runErr == nil || child.ProcessState.ExitCode() != 2 {
		t.Fatalf("output construction refusal exit=%v; want 2; stderr=%s", runErr, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("unexpected stdout: %s", stdout.String())
	}
	text := stderr.String()
	if cliTerminalCount(text) != 1 || !strings.Contains(text, "outcome=refused exit_code=2") || !strings.Contains(text, "output unavailable:") || !strings.Contains(text, "fixture: no admission and stdout unchanged") {
		t.Errorf("missing unique stderr refusal/diagnostic/control:\n%s", text)
	}
}

func cliOutputConstructionFailureChild(t *testing.T) {
	t.Helper()
	singleShotCommandFixture(t)
	root := t.TempDir()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	conn, err := w.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	fd := -1
	var duplicateErr error
	if err := conn.Control(func(raw uintptr) { fd, duplicateErr = unix.FcntlInt(raw, unix.F_DUPFD_CLOEXEC, 0) }); err != nil || duplicateErr != nil {
		t.Fatalf("pipe fill descriptor: %v %v", err, duplicateErr)
	}
	filled := 0
	for _, chunk := range [][]byte{bytes.Repeat([]byte("x"), 4096), []byte("x")} {
		for {
			n, err := unix.Write(fd, chunk)
			if n > 0 {
				filled += n
			}
			if errors.Is(err, unix.EAGAIN) {
				break
			}
			if err != nil && !errors.Is(err, unix.EINTR) {
				_ = unix.Close(fd)
				t.Fatal(err)
			}
		}
	}
	if err := unix.Close(fd); err != nil || filled == 0 {
		t.Fatalf("pipe fill control: count=%d error=%v", filled, err)
	}
	// Initialize the signal machinery before exhausting descriptors. The real
	// command still installs and releases its own invocation signal context.
	_, stop := signal.NotifyContext(t.Context(), os.Interrupt)
	stop()
	admissions := 0
	tasksDispatchInvokerFactory = func() (dispatchInvoker, error) {
		admissions++
		return nil, errors.New("fixture admission tripwire")
	}
	tasksDispatchCmd.SetOut(w)
	tasksDispatchCmd.SetErr(os.Stderr)
	tasksDispatchCmd.SetContext(t.Context())
	tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture", "--placement", "adhoc", "--executor", "fixture", "--root", root})
	var original unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &original); err != nil {
		t.Fatal(err)
	}
	limited := original
	limited.Cur = min(original.Cur, 256)
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &limited); err != nil {
		t.Fatal(err)
	}
	var files []*os.File
	var restoreOnce sync.Once
	restore := func() {
		restoreOnce.Do(func() {
			for _, file := range files {
				_ = file.Close()
			}
			if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &original); err != nil {
				t.Error(err)
			}
		})
	}
	defer restore()
	for {
		file, err := os.Open(os.DevNull)
		if errors.Is(err, unix.EMFILE) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	if err := conn.Control(func(raw uintptr) {
		fd, duplicateErr = unix.FcntlInt(raw, unix.F_DUPFD_CLOEXEC, 0)
	}); err != nil || !errors.Is(duplicateErr, unix.EMFILE) {
		if duplicateErr == nil {
			_ = unix.Close(fd)
		}
		t.Fatalf("descriptor exhaustion did not refuse duplication: %v %v", err, duplicateErr)
	}
	fmt.Fprintln(os.Stderr, cliOutputFailureReady)
	runErr := tasksDispatchCmd.Execute()
	runtime.KeepAlive(files)
	restore()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(r)
	if err != nil || len(raw) != filled || bytes.Count(raw, []byte("x")) != filled || admissions != 0 {
		t.Fatalf("pre-admission stdout control: count=%d want=%d admissions=%d error=%v", len(raw), filled, admissions, err)
	}
	fmt.Fprintln(os.Stderr, "fixture: no admission and stdout unchanged")
	if runErr == nil {
		t.Fatal("expected typed output construction refusal")
	}
	exitCommandError(runErr)
}
