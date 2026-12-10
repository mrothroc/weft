//go:build unix

package pathutil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

const rootFileChildDirectory = "GO_WEFT_ROOT_FILE_CHILD_DIRECTORY"

type rootFileChildResult struct {
	OpenError  string
	NotExist   bool
	CloseError string
}

// Re-exec only this test binary, following maintenance's cohort child pattern.
// The shared EOF barrier controls readiness, not the kernel scheduler. The base
// red is a watched macOS measurement; Linux need not reproduce that defect.
func TestOpenOrCreateRootFileConcurrent(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for round := range 200 {
		t.Run(fmt.Sprintf("round-%03d", round), func(t *testing.T) {
			directory := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel() // Cleanup fuse only; never a release signal.
			releaseRead, releaseWrite, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = releaseRead.Close(); _ = releaseWrite.Close() }()
			children := []*rootFileRaceChild{
				startRootFileRaceChild(t, ctx, self, directory, releaseRead),
				startRootFileRaceChild(t, ctx, self, directory, releaseRead),
			}
			// Only the shared read end is inherited as fd 3. No child has a writer.
			if err := releaseRead.Close(); err != nil {
				t.Fatal(err)
			}
			for i, child := range children {
				var ready string
				if err := child.decoder.Decode(&ready); err != nil || ready != "READY" {
					child.stop()
					t.Fatalf("child %d readiness: %q err=%v stderr=%s", i, ready, err, &child.stderr)
				}
			}
			if _, err := os.Lstat(filepath.Join(directory, "enrollment.lock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("first-create fixture is not fresh: %v", err)
			}
			if err := releaseWrite.Close(); err != nil {
				t.Fatal(err)
			}
			for i, child := range children {
				var result rootFileChildResult
				if err := child.decoder.Decode(&result); err != nil {
					child.stop()
					t.Errorf("child %d result: %v stderr=%s", i, err, &child.stderr)
					continue
				}
				exitErr := child.wait()
				if result.OpenError != "" || result.CloseError != "" || exitErr != nil {
					t.Errorf("child %d open=%q ENOENT=%t close=%q exit=%v stderr=%s",
						i, result.OpenError, result.NotExist, result.CloseError, exitErr, &child.stderr)
				}
			}
		})
	}
}

type rootFileRaceChild struct {
	cmd     *exec.Cmd
	decoder *json.Decoder
	stderr  bytes.Buffer
	once    sync.Once
	exitErr error
}

func startRootFileRaceChild(t *testing.T, ctx context.Context, self, directory string, release *os.File) *rootFileRaceChild {
	t.Helper()
	// #nosec G702 -- Re-exec the current test executable directly, never a shell or agent CLI.
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestOpenOrCreateRootFileProcess$")
	cmd.Dir = directory
	cmd.Env = append(os.Environ(), rootFileChildDirectory+"="+directory)
	cmd.ExtraFiles = []*os.File{release}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	child := &rootFileRaceChild{cmd: cmd, decoder: json.NewDecoder(out)}
	cmd.Stderr = &child.stderr
	if err := cmd.Start(); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { child.stop(); _ = out.Close() })
	return child
}

func (c *rootFileRaceChild) wait() error {
	c.once.Do(func() { c.exitErr = c.cmd.Wait() })
	return c.exitErr
}

func (c *rootFileRaceChild) stop() {
	_ = c.cmd.Process.Kill()
	_ = c.wait()
}

func TestOpenOrCreateRootFileProcess(t *testing.T) {
	directory := os.Getenv(rootFileChildDirectory)
	if directory == "" {
		t.Skip("subprocess only")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	release := os.NewFile(3, "first-create-barrier")
	if release == nil {
		_ = root.Close()
		t.Fatal("missing barrier descriptor")
	}
	encoder := json.NewEncoder(os.Stdout)
	if err := encoder.Encode("READY"); err != nil {
		_ = release.Close()
		_ = root.Close()
		t.Fatal(err)
	}
	var token [1]byte
	if n, err := release.Read(token[:]); n != 0 || !errors.Is(err, io.EOF) {
		_ = release.Close()
		_ = root.Close()
		t.Fatalf("expected EOF release, got n=%d err=%v", n, err)
	}
	file, openErr := OpenOrCreateRootFile(root, "enrollment.lock", os.O_RDWR, 0600)
	var closeErr error
	if file != nil {
		closeErr = file.Close()
	}
	closeErr = errors.Join(closeErr, root.Close(), release.Close())
	result := rootFileChildResult{NotExist: errors.Is(openErr, os.ErrNotExist)}
	if openErr != nil {
		result.OpenError = openErr.Error()
	}
	if closeErr != nil {
		result.CloseError = closeErr.Error()
	}
	if err := encoder.Encode(result); err != nil {
		t.Fatal(err)
	}
	if openErr != nil || closeErr != nil {
		os.Exit(1)
	}
	os.Exit(0) // Keep Go's PASS text out of the child protocol.
}
