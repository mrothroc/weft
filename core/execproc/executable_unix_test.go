//go:build unix

package execproc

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
	"syscall"
	"testing"
)

func TestWriteExecutableFileLocksBeforeOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture")
	err := WriteExecutableFile(func() (*os.File, error) {
		if syscall.ForkLock.TryLock() {
			syscall.ForkLock.Unlock()
			t.Error("opening the executable without excluding forks")
		}
		return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	}, strings.NewReader("#!/bin/sh\nexit 0\n"))
	if err != nil {
		t.Fatal(err)
	}
}

func TestWriteExecutableConcurrentFork(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("this regression test requires Linux exec to reject writable executable inodes")
	}

	t.Run("path", func(t *testing.T) {
		if attempt := writeAndExecUnderForkLoad(t, WriteExecutable); attempt != 0 {
			t.Fatalf("exec failed with ETXTBSY on attempt %d", attempt)
		}
	})
	t.Run("root", func(t *testing.T) {
		if attempt := writeAndExecUnderForkLoad(t, func(path string, data []byte, mode os.FileMode) error {
			root, err := os.OpenRoot(filepath.Dir(path))
			if err != nil {
				return err
			}
			defer func() { _ = root.Close() }()
			return WriteExecutableIn(root, filepath.Base(path), data, mode)
		}); attempt != 0 {
			t.Fatalf("exec failed with ETXTBSY on attempt %d", attempt)
		}
	})
	t.Run("unlocked_control", func(t *testing.T) {
		attempt := writeAndExecUnderForkLoad(t, os.WriteFile)
		if attempt == 0 {
			t.Skip("plain os.WriteFile did not reproduce ETXTBSY within the attempt limit on this host")
		}
		t.Logf("plain os.WriteFile reproduced ETXTBSY on attempt %d", attempt)
	})
}

func writeAndExecUnderForkLoad(t *testing.T, write func(string, []byte, os.FileMode) error) int {
	t.Helper()
	const attempts, workers = 256, 8
	path := filepath.Join(t.TempDir(), "fixture")
	// Padding widens the writable window without adding work to the shell.
	body := append([]byte("#!/bin/sh\nexit 0\n"), bytes.Repeat([]byte{'\n'}, 512<<10)...)
	// Copying these arguments in the kernel widens the fork-to-exec window.
	args := make([]string, 8)
	for i := range args {
		args[i] = strings.Repeat("x", 64<<10)
	}
	ctx, cancel := context.WithCancel(t.Context())
	var hammer, ready sync.WaitGroup
	ready.Add(workers)
	for range workers {
		hammer.Go(func() {
			ready.Done()
			for ctx.Err() == nil {
				err := exec.CommandContext(ctx, "/bin/true", args...).Run() // #nosec G204 -- fixed executable and arguments.
				if err != nil && ctx.Err() == nil {
					t.Errorf("fork hammer: %v", err)
					return
				}
			}
		})
	}
	defer func() {
		cancel()
		hammer.Wait()
	}()
	ready.Wait()

	for attempt := 1; attempt <= attempts; attempt++ {
		if err := write(path, body, 0700); err != nil {
			t.Fatalf("write attempt %d: %v", attempt, err)
		}
		err := exec.CommandContext(ctx, path).Run() // #nosec G204 -- private executable fixture written above.
		if errors.Is(err, syscall.ETXTBSY) {
			return attempt
		}
		if err != nil {
			t.Fatalf("exec attempt %d: %v", attempt, err)
		}
	}
	return 0
}
