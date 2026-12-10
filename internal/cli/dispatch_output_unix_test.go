//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"golang.org/x/sys/unix"
)

// Compare portable access and mutable flags; platform bookkeeping bits may
// change after a write independently of descriptor duplication.
const dispatchFileFlagMask = unix.O_ACCMODE | unix.O_NONBLOCK | unix.O_APPEND | unix.O_ASYNC

func dispatchTestFileFlags(t *testing.T, file *os.File) int {
	t.Helper()
	conn, err := file.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var flags int
	var syscallErr error
	if err := conn.Control(func(fd uintptr) { flags, syscallErr = unix.FcntlInt(fd, unix.F_GETFL, 0) }); err != nil {
		t.Fatal(err)
	}
	if syscallErr != nil {
		t.Fatal(syscallErr)
	}
	return flags
}

func TestDispatchFileWriterPipe(t *testing.T) {
	for _, mode := range []string{"deadline", "cancel", "blocking-descriptor"} {
		t.Run(mode, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = r.Close() }()
			defer func() { _ = w.Close() }()
			if mode == "blocking-descriptor" {
				conn, err := w.SyscallConn()
				if err != nil {
					t.Fatal(err)
				}
				var flagErr error
				flags := dispatchTestFileFlags(t, w)
				if err := conn.Control(func(fd uintptr) {
					_, flagErr = unix.FcntlInt(fd, unix.F_SETFL, flags&^unix.O_NONBLOCK)
				}); err != nil {
					t.Fatal(err)
				}
				if flagErr != nil {
					t.Fatal(flagErr)
				}
			}
			before := dispatchTestFileFlags(t, w)
			writer, closeWriter, err := dispatchFileWriter(w)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = closeWriter() }()
			ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
			defer cancel()
			if mode == "cancel" {
				ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
			}
			entered := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				close(entered)
				_, err := writer.(dispatchContextWriter).WriteContext(ctx, bytes.Repeat([]byte("x"), 8<<20))
				done <- err
			}()
			<-entered
			if mode == "cancel" {
				// Observe real bytes before cancellation, so this exercises a
				// write already in progress rather than only the preflight check.
				if err := r.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
					cancel()
					<-done
					t.Fatal(err)
				}
				_, readErr := r.Read(make([]byte, 1))
				cancel()
				if readErr != nil {
					<-done
					t.Fatal(readErr)
				}
			}
			// Closing the borrowed reader releases even a broken deadline adapter;
			// both paths join the writer before cleanup touches its descriptor.
			select {
			case err = <-done:
			case <-time.After(2 * time.Second):
				_ = r.Close()
				cancel()
				<-done
				t.Fatal("blocked output did not stop within its deadline")
			}
			if mode != "cancel" && !errors.Is(err, os.ErrDeadlineExceeded) && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("blocked pipe error=%v; want deadline exceeded", err)
			}
			if mode == "cancel" && err != context.Canceled {
				t.Fatalf("canceled pipe write error=%v; want context.Canceled", err)
			}
			if err := closeWriter(); err != nil {
				t.Fatal(err)
			}
			closeWriter = func() error { return nil }
			if after := dispatchTestFileFlags(t, w); after&dispatchFileFlagMask != before&dispatchFileFlagMask {
				t.Errorf("borrowed pipe flags changed: before=%#x after=%#x", before, after)
			}
			if _, err := w.Stat(); err != nil {
				t.Errorf("borrowed writer was closed: %v", err)
			}
		})
	}
}

func TestDispatchFileWriterDevNull(t *testing.T) {
	file, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	before := dispatchTestFileFlags(t, file)
	writer, closeWriter, err := dispatchFileWriter(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closeWriter() }()
	if n, err := writer.(dispatchContextWriter).WriteContext(t.Context(), []byte("discard")); err != nil || n != len("discard") {
		t.Errorf("device write=(%d, %v); want (%d, nil)", n, err, len("discard"))
	}
	if flags := dispatchTestFileFlags(t, file); flags&unix.O_NONBLOCK != 0 {
		t.Errorf("non-pollable blocking output left nonblocking: flags=%#x", flags)
	}
	if err := closeWriter(); err != nil {
		t.Fatal(err)
	}
	if after := dispatchTestFileFlags(t, file); after&dispatchFileFlagMask != before&dispatchFileFlagMask {
		t.Errorf("borrowed device flags changed: before=%#x after=%#x", before, after)
	}
	if _, err := file.Write([]byte("borrowed")); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchFileWriterCloseIdempotent(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	defer func() { _ = w.Close() }()
	_, closeWriter, err := dispatchFileWriter(w)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closeWriter() }()
	if err := closeWriter(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := closeWriter(); err != nil {
				t.Errorf("repeated close: %v", err)
			}
		}()
	}
	wg.Wait()
	if _, err := w.Stat(); err != nil {
		t.Errorf("borrowed writer was closed: %v", err)
	}
}

func TestDispatchFileWriterRegular(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "output"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	before := dispatchTestFileFlags(t, file)
	writer, closeWriter, err := dispatchFileWriter(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.(dispatchContextWriter).WriteContext(t.Context(), []byte("owned")); err != nil {
		t.Fatal(err)
	}
	if err := closeWriter(); err != nil {
		t.Fatal(err)
	}
	if after := dispatchTestFileFlags(t, file); after&dispatchFileFlagMask != before&dispatchFileFlagMask {
		t.Errorf("borrowed file flags changed: before=%#x after=%#x", before, after)
	}
	if _, err := file.Write([]byte("borrowed")); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchFileWriterTTY(t *testing.T) {
	if os.Getenv("WEFT_TEST_DISPATCH_TTY") == "1" {
		file, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = file.Close() }()
		before := dispatchTestFileFlags(t, file)
		writer, closeWriter, err := dispatchFileWriter(file)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = closeWriter() }()
		if _, err := writer.(dispatchContextWriter).WriteContext(t.Context(), []byte("tty-output-control\n")); err != nil {
			t.Fatal(err)
		}
		if err := closeWriter(); err != nil {
			t.Fatal(err)
		}
		if after := dispatchTestFileFlags(t, file); after&dispatchFileFlagMask != before&dispatchFileFlagMask {
			t.Errorf("borrowed TTY flags changed: before=%#x after=%#x", before, after)
		}
		return
	}
	script, err := exec.LookPath("script")
	if err != nil {
		if runtime.GOOS == "darwin" {
			t.Fatalf("script(1) is required on darwin for PTY coverage: %v", err)
		}
		t.Skipf("script(1) not available; PTY coverage runs only where script(1) is installed: %v", err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-q", os.DevNull, binary, "-test.run=^TestDispatchFileWriterTTY$", "-test.timeout=10s", "-test.v"}
	if runtime.GOOS == "linux" {
		quoted := "'" + strings.ReplaceAll(binary, "'", "'\"'\"'") + "'"
		args = []string{"-q", "-e", "-c", quoted + " -test.run=^TestDispatchFileWriterTTY$ -test.timeout=10s -test.v", os.DevNull}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, script, args...)
	cmd.Env = append(os.Environ(), "WEFT_TEST_DISPATCH_TTY=1")
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "tty-output-control") || !strings.Contains(string(out), "--- PASS: TestDispatchFileWriterTTY") {
		t.Fatalf("TTY subprocess: %v\n%s", err, out)
	}
}

func TestDispatchFileWriterTTYMissingScript(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	workerInputEnvironment(&inputs, "PATH", t.TempDir())
	workerInputEnvironment(&inputs, "WEFT_TEST_DISPATCH_TTY", "")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestDispatchFileWriterTTY$", "-test.timeout=5s", "-test.v")
	cmd.Env = inputs.Environ()
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if runtime.GOOS == "darwin" {
		if err == nil || !strings.Contains(string(out), "script(1) is required on darwin") {
			t.Fatalf("missing script must fail on darwin: %v\n%s", err, out)
		}
	} else if err != nil || !strings.Contains(string(out), "--- SKIP: TestDispatchFileWriterTTY") || !strings.Contains(string(out), "script(1) not available") {
		t.Fatalf("missing script must skip with reason: %v\n%s", err, out)
	}
}
