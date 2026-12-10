//go:build darwin || linux

package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/logsink"
)

func lifetimeCollectorTestBoot() bool {
	if os.Getenv("WEFT_TEST_NOTIFY_COLLECTOR") != "1" || len(os.Args) < 4 || os.Args[1] != "worker" || os.Args[2] != "start" {
		return false
	}
	notify := os.NewFile(12, "collector-lifetime-receipt")
	// Query the collector's own session without relying on cross-process visibility.
	if sid, err := unix.Getsid(os.Getpid()); err != nil || sid != os.Getpid() {
		os.Exit(4)
	}
	if _, err := notify.Write([]byte("R")); err != nil {
		os.Exit(3)
	}
	err := runWorkerLogCollector(flagArgValue(os.Args[1:], "--"+flagHeadlessLogPath), logsink.Options{})
	_ = notify.Close()
	if err != nil {
		os.Exit(2)
	}
	os.Exit(0)
	return true
}
func TestCaptureWriterHolder(t *testing.T) {
	if os.Getenv("WEFT_TEST_LIFETIME_ROLE") == "" {
		t.Skip("subprocess helper")
	}
	ready := os.NewFile(4, "holder-ready")
	_, _ = ready.Write([]byte("R"))
	_ = ready.Close()
	_, _ = io.ReadFull(os.NewFile(3, "holder-release"), make([]byte, 1))
}
func TestCaptureLifetimeWorker(t *testing.T) {
	if os.Getenv("WEFT_TEST_LIFETIME_ROLE") == "" {
		t.Skip("subprocess helper")
	}
	t.Setenv("WEFT_TEST_NOTIFY_COLLECTOR", "1")
	notify := os.NewFile(4, "notify-writer")
	original := captureCollectorCommand
	captureCollectorCommand = func(exe, path string) *exec.Cmd {
		cmd := original(exe, path)
		cmd.ExtraFiles = []*os.File{notify}
		return cmd
	}
	c, err := startCapture(os.Getenv("WEFT_TEST_CAPTURE_LOG"))
	if err != nil {
		t.Fatal(err)
	}
	_ = notify.Close()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	holder := exec.Command(exe, "-test.run=^TestCaptureWriterHolder$")
	holder.Stdout = os.Stdout
	holder.Stderr = os.Stderr
	holder.ExtraFiles = []*os.File{os.NewFile(5, "holder-release"), w}
	if err = holder.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	if _, err = io.ReadFull(r, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	control := os.NewFile(3, "worker-identity")
	collectorIdentity, err := (procidentity.ExecutionProbe{}).Capture(t.Context(), c.cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	holderIdentity, err := (procidentity.ExecutionProbe{}).Capture(t.Context(), holder.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprintf(control, "COLLECTOR %d %s HOLDER %d %s\n", c.cmd.Process.Pid, collectorIdentity.Birth, holder.Process.Pid, holderIdentity.Birth); err != nil {
		t.Fatal(err)
	}
	os.Exit(0) // Deliberately bypass cleanup while the holder retains the data writer.
}
func TestWorkerLogCollectorHostLossWithInheritedWriter(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cr, cw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	nr, nw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	releaseR, releaseW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cr.Close()
		_ = cw.Close()
		_ = nr.Close()
		_ = nw.Close()
		_ = releaseR.Close()
		_ = releaseW.Close()
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestCaptureLifetimeWorker$")
	cmd.Env = append(os.Environ(), "WEFT_TEST_LIFETIME_ROLE=worker", "WEFT_TEST_CAPTURE_LOG="+filepath.Join(t.TempDir(), "worker.log"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.ExtraFiles = []*os.File{cw, nw, releaseR}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = cw.Close()
	_ = nw.Close()
	_ = releaseR.Close()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	if err = nr.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = io.ReadFull(nr, make([]byte, 1)); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	line, err := bufio.NewReader(cr).ReadString('\n')
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	var collector, holder int
	var collectorBirth, holderBirth string
	if _, err = fmt.Sscanf(line, "COLLECTOR %d %s HOLDER %d %s", &collector, &collectorBirth, &holder, &holderBirth); err != nil {
		t.Fatal(err)
	}
	stopOwned := func(pid int, birth string) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = (procidentity.ExecutionProbe{}).SignalOwned(ctx, execproc.ProcessIdentity{PID: pid, Birth: birth})
	}
	t.Cleanup(func() { stopOwned(holder, holderBirth); stopOwned(collector, collectorBirth) })
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	// EOF is process-owned: the collector is the only writer of this receipt pipe.
	// The inherited data writer remains open until the explicit release below.
	if _, err = nr.Read(make([]byte, 1)); err != io.EOF {
		stopOwned(collector, collectorBirth)
		t.Fatalf("collector survived host loss while inherited writer remained: %v", err)
	}
	if _, err = releaseW.Write([]byte("F")); err != nil {
		t.Fatal(err)
	}
}
