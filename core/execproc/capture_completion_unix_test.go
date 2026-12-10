//go:build unix

package execproc

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCaptureCompletionSubprocess(t *testing.T) {
	mode := os.Getenv("CAPTURE_COMPLETION_HELPER")
	if mode == "" {
		return
	}
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Net: "unix", Name: filepath.Clean(os.Getenv("CAPTURE_COMPLETION_SOCKET"))})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(91)
	}
	defer func() { _ = conn.Close() }() // Best-effort fixture cleanup after protocol completion.
	if mode == "holder" {
		if _, err := fmt.Fprintf(conn, "holder %d\n", os.Getpid()); err != nil {
			t.Fatalf("send holder receipt: %v", err)
		}
		_, _ = bufio.NewReader(conn).ReadString('\n')
		_ = os.Stderr.Close()
		if _, err := fmt.Fprintln(conn, "released"); err != nil {
			t.Fatalf("send release receipt: %v", err)
		}
		os.Exit(0)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("locate fixture executable: %v", err)
	}
	child := exec.Command(binary, "-test.run=^TestCaptureCompletionSubprocess$")
	child.Env = append(os.Environ(), "CAPTURE_COMPLETION_HELPER=holder")
	child.Stderr = os.Stderr
	child.Stdout = io.Discard
	if err := child.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(92)
	}
	if _, err := fmt.Fprintln(conn, "parent"); err != nil {
		t.Fatalf("send parent receipt: %v", err)
	}
	_, _ = bufio.NewReader(conn).ReadString('\n')
	fmt.Fprintln(os.Stderr, "incomplete-causal-prefix")
	os.Exit(23)
}

func TestRunCaptureCompletionInheritedStderr(t *testing.T) {
	dir, err := os.MkdirTemp("", "capture-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }() // The watchdog may already have closed the listener.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { <-ctx.Done(); _ = listener.Close() }()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan Result, 1)
	go func() {
		done <- Run(ctx, Spec{Binary: binary,
			Args:       []string{"-test.run=^TestCaptureCompletionSubprocess$"},
			Env:        append(os.Environ(), "CAPTURE_COMPLETION_HELPER=parent", "CAPTURE_COMPLETION_SOCKET="+listener.Addr().String()),
			ReplaceEnv: true, WaitDelay: 100 * time.Millisecond, MaxCaptureBytes: 256})
	}()
	var parent, holder net.Conn
	var holderPID int
	for range 2 {
		conn, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			_ = conn.Close()
			t.Fatal(err)
		}
		if strings.HasPrefix(line, "holder ") {
			holder = conn
			holderPID, err = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "holder ")))
			if err != nil || holderPID <= 1 {
				t.Fatalf("holder receipt: %q", line)
			}
			t.Cleanup(func() {
				if holderPID > 1 {
					_ = syscall.Kill(holderPID, syscall.SIGKILL)
				}
				_ = holder.Close()
			})
		} else if line == "parent\n" {
			parent = conn
			t.Cleanup(func() { _ = parent.Close() })
		} else {
			t.Fatalf("unexpected receipt: %q", line)
		}
	}
	if _, err := fmt.Fprintln(parent, "exit"); err != nil {
		t.Fatal(err)
	}
	var result Result
	select {
	case result = <-done:
	case <-ctx.Done():
		t.Fatal("fixture did not join before its watchdog")
	}
	if ctx.Err() != nil || result.Class != ExitError || result.ExitCode != 23 || result.StderrTruncated || result.Stderr != "incomplete-causal-prefix\n" {
		t.Fatalf("inherited stderr control: %#v", result)
	}
	if err := syscall.Kill(holderPID, 0); err != nil {
		t.Fatalf("holder did not survive wait: %v", err)
	}
	if completionReceipt(result) {
		t.Fatal("nonzero exit with an inherited open pipe claimed complete stderr")
	}
	if _, err := fmt.Fprintln(holder, "release"); err != nil {
		t.Fatal(err)
	}
	if receipt, err := bufio.NewReader(holder).ReadString('\n'); err != nil || receipt != "released\n" {
		t.Fatalf("release receipt=%q err=%v", receipt, err)
	}
	holderPID = 0
}
