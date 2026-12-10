//go:build darwin || linux

package cli

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestWorkerLogCaptureLargeChild(t *testing.T) {
	if os.Getenv("WEFT_TEST_LARGE_CAPTURE") == "" {
		t.Skip("subprocess helper")
	}
	runtime.GOMAXPROCS(1)
	wait, err := consumeCaptureFile(5, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wait.Close() }()
	path := os.Getenv("WEFT_TEST_CAPTURE_LOG")
	if os.Getenv("WEFT_TEST_LARGE_CAPTURE") == "file-stderr-control" {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600) // #nosec G703 -- Parent-owned private fixture path.
		if err != nil {
			t.Fatal(err)
		}
		if err = redirectFile(f, 2); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		crash, err := startCrashOutput(path)
		if err != nil {
			t.Fatal(err)
		}
		_ = crash.Close()
	} else {
		original := captureCollectorCommand
		notify := os.NewFile(4, "collector-join-receipt")
		captureCollectorCommand = func(exe, path string) *exec.Cmd {
			cmd := original(exe, path)
			cmd.ExtraFiles = []*os.File{notify}
			return cmd
		}
		if _, err := startCapture(path); err != nil {
			t.Fatal(err)
		}
		_ = notify.Close()
	}
	ready, park := make(chan struct{}, 4096), make(chan struct{})
	for i := 0; i < 4096; i++ {
		go func() { ready <- struct{}{}; <-park }()
	}
	for i := 0; i < 4096; i++ {
		<-ready
	}
	f := os.NewFile(3, "test-ready")
	if _, err := f.Write([]byte("R")); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	// Keep the helper waiting for external I/O. A channel-only direct-file
	// control otherwise triggers Go's deadlock detector before SIGQUIT arrives.
	_, _ = io.ReadFull(wait, make([]byte, 1))
	t.Fatal("fatal release pipe closed before SIGQUIT")
}

func TestWorkerLogCaptureLargeSIGQUIT(t *testing.T) {
	inputs := b1ProcessInputs(t)
	t.Parallel()
	for _, mode := range []string{"collector", "file-stderr-control"} {
		t.Run(mode, func(t *testing.T) { testWorkerLargeSIGQUIT(t, mode, inputs) })
	}
}
func testWorkerLargeSIGQUIT(t *testing.T, mode string, supplied ...runtimepath.ProcessInputs) {
	var inputs runtimepath.ProcessInputs
	if len(supplied) > 0 {
		inputs = supplied[0].Clone()
	} else {
		inputs = b1ProcessInputs(t)
	}
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "worker.log")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	nr, nw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = nr.Close(); _ = nw.Close() }()
	parkR, parkW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parkR.Close(); _ = parkW.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := b1WorkerCommand(ctx, exe, inputs, b1LargeDump, "-test.run=^TestWorkerLogCaptureLargeChild$")
	cmd.Env = append(cmd.Env, "WEFT_TEST_LARGE_CAPTURE="+mode, "WEFT_TEST_CAPTURE_LOG="+path, "WEFT_TEST_NOTIFY_COLLECTOR=1")
	cmd.ExtraFiles = []*os.File{w, nw, parkR}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	_ = nw.Close()
	_ = parkR.Close()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	if err = r.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = io.ReadFull(r, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Process.Signal(syscall.SIGQUIT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
		if err == nil {
			t.Fatal("SIGQUIT child succeeded")
		}
	case <-time.After(45 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		data, _ := os.ReadFile(path + ".crash")
		ordinary, _ := os.ReadFile(path)
		t.Fatalf("SIGQUIT fatal write blocked after barrier-confirmed large dump (crash=%d ordinary=%d)", len(data), len(ordinary))
	}
	if mode == "collector" {
		if err = nr.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		receipt, err := io.ReadAll(nr)
		if err != nil || string(receipt) != "R" {
			t.Fatalf("collector lifetime receipt %q: %v", receipt, err)
		}
	}
	data, err := os.ReadFile(path + ".crash")
	if err != nil {
		t.Fatal(err)
	}
	endMarker := ""
	switch runtime.GOARCH {
	case "arm64":
		endMarker = "fault "
	case "amd64", "386":
		endMarker = "gs "
	}
	parkedFrames := "wefthq.dev/weft/internal/cli.TestWorkerLogCaptureLargeChild.func"
	if len(data) < 1<<20 || !strings.Contains(string(data), "SIGQUIT") || strings.Count(string(data), parkedFrames) < 4096 || endMarker != "" && !strings.Contains(string(data), endMarker) {
		t.Fatalf("incomplete crash dump: %d bytes signal=%t frames=%d tail=%t", len(data), strings.Contains(string(data), "SIGQUIT"), strings.Count(string(data), parkedFrames), strings.Contains(string(data), endMarker))
	}

	ordinary, err := os.ReadFile(path)
	if err != nil || strings.Count(string(ordinary), parkedFrames) < 4096 || endMarker != "" && !strings.Contains(string(ordinary), endMarker) {
		t.Fatalf("ordinary fatal output incomplete: %d bytes, %v", len(ordinary), err)
	}
}

// Deliberately raw test-only comparison oracle. Production has no file route.
func startCrashOutput(path string) (*os.File, error) {
	f, err := os.OpenFile(path+".crash", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600) // #nosec G703 -- Test-only raw oracle in the parent-owned private temporary fixture.
	if err != nil {
		return nil, err
	}
	if err = debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
