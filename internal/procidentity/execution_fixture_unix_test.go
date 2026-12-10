//go:build darwin || linux

package procidentity

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
)

type captureObserver struct {
	started  execproc.ProcessIdentity
	finished execproc.ProcessEvidence
}

func (*captureObserver) BeforeStart(context.Context, string) error { return nil }
func (o *captureObserver) Started(_ context.Context, id execproc.ProcessIdentity) error {
	o.started = id
	return nil
}
func (o *captureObserver) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	o.finished = e
	return nil
}

type captureProbe struct {
	capture func(context.Context, int) (execproc.ProcessIdentity, error)
	census  func(context.Context) ([]execproc.ProcessIdentity, error)
}

func (p captureProbe) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	return p.capture(ctx, pid)
}
func (p captureProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	return p.census(ctx)
}

type captureReadyReader struct {
	reader *bufio.Reader
	file   *os.File
}

func (r *captureReadyReader) ReadString(delim byte) (string, error) {
	if err := r.file.SetReadDeadline(time.Now().Add(captureTimeout)); err != nil {
		return "", err
	}
	return r.reader.ReadString(delim)
}

func captureCommand(t *testing.T, tree bool) (*exec.Cmd, *captureReadyReader, *os.File) {
	t.Helper()
	ready, readyWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	releaseReader, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	script := "printf 'ready\\n' >&3; IFS= read -r release <&4; exit 0"
	if tree {
		script = `/bin/sh -c 'printf "%s\n" "$$" >&3; exec sleep 30' & IFS= read -r release <&4; exit 0`
	}
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
	cmd.ExtraFiles = []*os.File{readyWriter, releaseReader}
	output, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = output.Close() })
	cmd.Stdout, cmd.Stderr = output, output
	execproc.ConfigureCommand(cmd)
	t.Cleanup(func() {
		_ = release.Close()
		_ = ready.Close()
		_ = readyWriter.Close()
		_ = releaseReader.Close()
		if cmd.Process != nil && cmd.Process.Pid > 1 && cmd.ProcessState == nil {
			if err := killOwnedTestGroup(cmd.Process.Pid); err != nil {
				t.Errorf("fixture group cleanup: %v", err)
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		}
	})
	return cmd, &captureReadyReader{reader: bufio.NewReader(ready), file: ready}, release
}

func TestCaptureReadyDeadlineStartsAtRead(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	ready := &captureReadyReader{reader: bufio.NewReader(reader), file: reader}
	if err := reader.SetReadDeadline(time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("ready\n")); err != nil {
		t.Fatal(err)
	}
	line, err := ready.ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatalf("read inherited a fixture-creation deadline: line=%q err=%v", line, err)
	}
}

func killOwnedTestGroup(pid int) error {
	if pid <= 1 {
		return errors.New("unsafe test group pid")
	}
	group, err := unix.Getpgid(pid)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	if group != pid || group == unix.Getpgrp() {
		return fmt.Errorf("refusing test group kill: pid %d pgid %d", pid, group)
	}
	err = unix.Kill(-pid, unix.SIGKILL)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	return err
}

func stopCapturedTestChild(t *testing.T, child execproc.ProcessIdentity) {
	t.Helper()
	if child.PID <= 1 || child.Birth == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	defer cancel()
	row, err := executionFixtureRow(ctx, child.PID)
	if errors.Is(err, ErrProcessGone) || (err == nil && (row.Birth != child.Birth || row.Zombie)) {
		return
	}
	if err != nil {
		t.Errorf("owned child cleanup identity unavailable: %v", err)
		return
	}
	// A reaped leader cannot authorize a group signal. Stop only the captured
	// child's matching identity, then confirm death independently of reaping.
	if err := unix.Kill(child.PID, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
		t.Errorf("owned child kill: %v", err)
		return
	}
	if err := waitCapturedTestChildGone(ctx, child); err != nil {
		t.Errorf("owned child death unconfirmed: %v", err)
	}
}

func waitCapturedTestChildGone(ctx context.Context, child execproc.ProcessIdentity) error {
	if child.PID <= 1 || child.Birth == "" {
		return errors.New("missing captured child identity")
	}
	for {
		row, err := executionFixtureRow(ctx, child.PID)
		if errors.Is(err, ErrProcessGone) || (err == nil && (row.Birth != child.Birth || row.Zombie)) {
			return nil
		}
		if err != nil {
			return err
		}
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("owned child %d still live: %w", child.PID, ctx.Err())
		case <-timer.C:
		}
	}
}

func cleanupCapturedTestTree(t *testing.T, cmd *exec.Cmd, child *execproc.ProcessIdentity) {
	t.Helper()
	t.Cleanup(func() {
		defer stopCapturedTestChild(t, *child)
		if cmd.Process == nil || cmd.Process.Pid <= 1 {
			return
		}
		safe := cmd.ProcessState == nil
		if !safe && child.PID > 1 {
			row, err := executionFixtureRow(context.WithoutCancel(t.Context()), child.PID)
			safe = err == nil && row.Birth == child.Birth && row.Group == cmd.Process.Pid
		}
		if safe {
			if err := killOwnedTestGroup(cmd.Process.Pid); err != nil {
				t.Errorf("fixture group cleanup: %v", err)
			}
		}
	})
}
