//go:build unix

package dispatchdeadlinefixture

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestDispatchDeadlineOwnedChildLifecycle(t *testing.T) {
	c := Config{Roster: filepath.Join(t.TempDir(), "roster.jsonl")}
	cmd := exec.Command("/bin/sh", "-c", `[ "$GIT_CONFIG_COUNT" = 1 ] && [ "$GIT_CONFIG_KEY_0" = maintenance.auto ] && [ "$GIT_CONFIG_VALUE_0" = false ] && [ -z "${GIT_CONFIG_PARAMETERS+x}" ] && [ -z "${GIT_CONFIG_KEY_1+x}" ]`)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=true", "GIT_CONFIG_KEY_1=fixture.stale", "GIT_CONFIG_VALUE_1=stale", "GIT_CONFIG_PARAMETERS='maintenance.auto=true'")
	child, err := Start(c, cmd, "lifecycle_child")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := child.Stop(); err != nil {
			t.Error(err)
		}
	})
	events, err := ReadEvents(c.Roster)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].PID != child.Cmd.Process.Pid || !events[0].Group {
		t.Fatalf("launch not immediately recorded: %+v", events)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := Join(ctx, child); err != nil {
		t.Fatal(err)
	}
	if err := ConfirmGone(os.Getpid(), false); err == nil {
		t.Fatal("survivor observation passed for this live process")
	}
}

// The bounded-wait fixtures build a real process group whose leader has already
// been reaped while a second member still holds the group open. On Darwin,
// kill(-pgid, 0) answers EPERM for a group whose only member is an unreaped
// zombie, so a single probe reads a reaped group as a survivor. These helpers
// give the bounded wait a deterministic window in which to observe that state
// and then change it from the test.

// startBlockedLeader starts a process-group leader that stays alive until its
// stdin is closed, so a member can join its group before it exits. The returned
// io.WriteCloser releases the leader.
func startBlockedLeader(t *testing.T, c Config) (*Child, io.WriteCloser) {
	t.Helper()
	leader := exec.Command("/bin/sh", "-c", "read _")
	release, err := leader.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	child, err := Start(c, leader, "group_leader")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = release.Close()
		if err := child.Stop(); err != nil {
			t.Error(err)
		}
	})
	return child, release
}

func waitLeaderReaped(t *testing.T, child *Child) {
	t.Helper()
	select {
	case <-child.Done:
	case <-time.After(5 * time.Second):
		t.Fatal("group leader did not exit after release")
	}
}

// waitGroupHeld blocks until a probe of pgid reports a member: anything but
// ESRCH, including Darwin's EPERM for a zombie-only group.
func waitGroupHeld(t *testing.T, pgid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err := syscall.Kill(-pgid, 0); err != syscall.ESRCH {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("group %d disappeared before it could be observed", pgid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// zombieOnlyGroup leaves a reaped leader with one exited, unreaped member. The
// caller reaps the member to change the group from not gone to gone.
func zombieOnlyGroup(t *testing.T, c Config) (*Child, *exec.Cmd) {
	t.Helper()
	leader, release := startBlockedLeader(t, c)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	member := exec.Command("/bin/sh", "-c", "exit 0")
	member.Stdout = pw
	member.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: leader.Cmd.Process.Pid}
	if err := member.Start(); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close()
	if err := release.Close(); err != nil {
		t.Fatal(err)
	}
	waitLeaderReaped(t, leader)
	exited := make(chan error, 1)
	go func() { _, err := io.Copy(io.Discard, pr); exited <- err }()
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("waiting for member exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("member did not exit")
	}
	_ = pr.Close()
	waitGroupHeld(t, leader.Cmd.Process.Pid)
	t.Cleanup(func() { _ = member.Wait() })
	return leader, member
}

// liveMemberGroup leaves a reaped leader with one live member, so the group is
// genuinely not gone and the bounded wait must time out.
func liveMemberGroup(t *testing.T, c Config) (*Child, *exec.Cmd) {
	t.Helper()
	leader, release := startBlockedLeader(t, c)
	member := exec.Command("/bin/sh", "-c", "sleep 30")
	member.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: leader.Cmd.Process.Pid}
	if err := member.Start(); err != nil {
		t.Fatal(err)
	}
	if err := release.Close(); err != nil {
		t.Fatal(err)
	}
	waitLeaderReaped(t, leader)
	waitGroupHeld(t, leader.Cmd.Process.Pid)
	// Registered after startBlockedLeader, so t.Cleanup's LIFO order runs this
	// before the leader's Stop. Kill the whole group, not just the direct
	// member: a shell that forks the command (Linux dash runs `sh -c 'sleep 30'`
	// through a child) leaves that child holding the group if only the shell is
	// signalled, and the leader's bounded wait would then time out on a leaked
	// member. Reap the direct member before proving the group empty.
	t.Cleanup(func() {
		_ = syscall.Kill(-leader.Cmd.Process.Pid, syscall.SIGKILL)
		_ = member.Process.Kill()
		_ = member.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), processGroupWaitBound)
		defer cancel()
		if err := WaitGone(ctx, leader.Cmd.Process.Pid, true); err != nil {
			t.Error(err)
		}
	})
	return leader, member
}

// TestWaitGoneReapsZombieOnlyGroup covers a group held only by an unreaped
// zombie: it is not gone until the member is reaped, and the bounded wait
// returns nil once it is.
func TestWaitGoneReapsZombieOnlyGroup(t *testing.T) {
	c := Config{Roster: filepath.Join(t.TempDir(), "roster.jsonl")}
	leader, member := zombieOnlyGroup(t, c)
	if err := ConfirmGone(leader.Cmd.Process.Pid, true); err == nil {
		t.Fatal("setup: zombie-only group already reported gone")
	}
	stopped := make(chan error, 1)
	go func() { stopped <- leader.Stop() }()
	// The bounded wait must keep polling the zombie-only group, not fail once.
	select {
	case err := <-stopped:
		t.Fatalf("bounded wait returned before the zombie member was reaped: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := member.Wait(); err != nil {
		t.Fatalf("reaping zombie member: %v", err)
	}
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("bounded wait returned %v after the zombie member was reaped", err)
		}
	case <-time.After(processGroupWaitBound):
		t.Fatal("bounded wait did not return after the zombie member was reaped")
	}
}

// TestWaitGoneLiveMemberTimesOut is the positive control: a live member keeps
// the group genuinely not gone, and the bounded wait fails naming the group.
func TestWaitGoneLiveMemberTimesOut(t *testing.T) {
	c := Config{Roster: filepath.Join(t.TempDir(), "roster.jsonl")}
	leader, _ := liveMemberGroup(t, c)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err := WaitGone(ctx, leader.Cmd.Process.Pid, true)
	if err == nil {
		t.Fatal("bounded wait passed with a live member")
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("%d", leader.Cmd.Process.Pid)) {
		t.Fatalf("bounded wait error does not name the group: %v", err)
	}
}

// TestWaitGoneUnreapedZombieTimesOut covers a zombie that is never reaped
// within the bound: the wait fails rather than reading the group as gone.
func TestWaitGoneUnreapedZombieTimesOut(t *testing.T) {
	c := Config{Roster: filepath.Join(t.TempDir(), "roster.jsonl")}
	leader, _ := zombieOnlyGroup(t, c)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err := WaitGone(ctx, leader.Cmd.Process.Pid, true)
	if err == nil {
		t.Fatal("bounded wait passed while an unreaped zombie held the group")
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("%d", leader.Cmd.Process.Pid)) {
		t.Fatalf("bounded wait error does not name the group: %v", err)
	}
}

func TestDispatchDeadlineHandshakeChildDeath(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	relay := filepath.Join(dir, "relay-probe")
	copyFile(t, exe, relay)
	plugin := filepath.Join(dir, "exiting-plugin")
	mustWrite(t, plugin, []byte("#!/bin/sh\nexit 0\n"), 0700)
	c := Config{Binary: plugin, Log: filepath.Join(dir, "frames.jsonl"), Roster: filepath.Join(dir, "roster.jsonl"), Registry: os.Getenv("WEFT_E2E_DAEMON_REGISTRY"), RelayControl: filepath.Join(dir, "control")}
	if err := CreateControl(c.RelayControl); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfig(relay+".json", c); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(relay)
	cmd.Env = append(os.Environ(), "GO_WEFT_DEADLINE_RELAY_PROBE=1")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	child, err := Start(c, cmd, "relay_probe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := child.Stop(); err != nil {
			t.Error(err)
		}
	})
	// Keep host stdin open so failure comes from the peer lifetime, not EOF.
	_ = transport.NewWriter(input).WriteFrame(transport.InitMessage{Type: transport.TypeInit, ProtocolVersion: "1"})
	control, err := OpenControl(c.RelayControl, false, child.Done)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	err = control.Call(ctx, "ready", "", nil)
	if err == nil || ctx.Err() != nil {
		t.Fatalf("handshake death did not unblock through peer observation: %v context=%v", err, ctx.Err())
	}
	if !strings.Contains(err.Error(), "peer exited") && !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("unexpected handshake failure: %v", err)
	}
	if err := child.Stop(); err != nil {
		t.Fatal(err)
	}
	events, err := ReadEvents(c.Roster)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if err := ConfirmGone(event.PID, event.Group); err != nil {
			t.Error(err)
		}
	}
}
