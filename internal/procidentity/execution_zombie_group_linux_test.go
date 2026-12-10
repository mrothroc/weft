//go:build linux

package procidentity

import (
	"context"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
)

func TestLinuxCensusVisibleZombieOnlyGroup(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Do not reap before Census: the zombie must continue to pin its own group.
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	pid := cmd.Process.Pid
	if pid <= 1 || pid == unix.Getpgrp() {
		t.Fatalf("fixture does not own a safe process group: pid=%d", pid)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	fields := waitVisibleZombieStat(t, ctx, pid)
	group, err := unix.Getpgid(pid)
	if err != nil || group != pid {
		t.Fatalf("unreaped child does not pin its own group: pgid=%d err=%v", group, err)
	}
	if err := unix.Kill(-pid, 0); err != nil {
		t.Fatalf("zombie-only group existence positive control failed: %v", err)
	}
	boot, err := linuxBootTimeSeconds()
	if err != nil {
		t.Fatal(err)
	}
	leader, err := linuxProcessIdentity(pid, fields, boot)
	if err != nil || !leader.Zombie || leader.Birth == "" {
		t.Fatalf("visible zombie identity missing: leader=%+v err=%v", leader, err)
	}
	scope := execproc.ProcessCensusScope{Leader: leader, Owned: []execproc.ProcessIdentity{leader}}
	rows, err := (ExecutionProbe{}).Census(execproc.WithProcessCensusScope(ctx, scope))
	if err != nil {
		t.Fatalf("visible zombie-only owned group refused census: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.PID == leader.PID && row.Birth == leader.Birth {
			found = true
			if !row.Zombie || row.Group != leader.Group {
				t.Fatalf("census changed pinned zombie identity: %+v", row)
			}
		}
	}
	if !found {
		t.Fatal("successful census omitted the unreaped zombie leader")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("fixture child did not exit successfully: %v", err)
	}
}

func waitVisibleZombieStat(t *testing.T, ctx context.Context, pid int) []string {
	t.Helper()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		// linuxStatFields reads /proc/<pid>/stat. The state, rather than an
		// elapsed delay, establishes that the child exited without being reaped.
		fields, err := linuxStatFields(pid)
		if err != nil {
			t.Fatalf("read owned child's stat before reap: %v", err)
		}
		if fields[0] == "Z" {
			return fields
		}
		select {
		case <-ctx.Done():
			t.Fatalf("owned child never reached zombie state: %v", ctx.Err())
		case <-ticker.C:
		}
	}
}
