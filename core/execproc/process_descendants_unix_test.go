//go:build darwin || linux

package execproc

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestObservedGroupTreeHelper(t *testing.T) {
	role := os.Getenv("WEFT_GROUP_TREE_ROLE")
	if role == "" {
		return
	}
	files := []*os.File{os.NewFile(3, "ready"), os.NewFile(4, "change"), os.NewFile(5, "ack"), os.NewFile(6, "exit")}
	if role == "leader" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		child := exec.Command(exe, "-test.run=^TestObservedGroupTreeHelper$")
		child.Env = append(os.Environ(), "WEFT_GROUP_TREE_ROLE=child")
		child.ExtraFiles = files
		if err := child.Run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := fmt.Fprintln(files[0], os.Getpid()); err != nil {
		t.Fatal(err)
	}
	var token [1]byte
	if _, err := files[1].Read(token[:]); err != nil {
		return
	}
	if os.Getenv("WEFT_GROUP_TREE_CHANGE") == "setpgid" {
		if err := syscall.Setpgid(0, 0); err != nil {
			t.Fatal(err)
		}
	} else if _, err := syscall.Setsid(); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/bin/sh", "-c", "printf command-ok").Output()
	if err != nil || string(out) != "command-ok" {
		t.Fatalf("child command: %q %v", out, err)
	}
	if _, err := fmt.Fprintln(files[2], "command-ok"); err != nil {
		t.Fatal(err)
	}
	_, _ = files[3].Read(token[:])
}

func TestObservedDescendantChangesGroupAndExits(t *testing.T) {
	for _, change := range []string{"setsid", "setpgid"} {
		for _, before := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/before_first_sample=%v", change, before), func(t *testing.T) {
				observedGroupFixture(t, change, before)
			})
		}
	}
}

func observedGroupFixture(t *testing.T, change string, before bool) {
	t.Helper()
	ready, readyWriter := testPipe(t)
	changeReader, release := testPipe(t)
	ack, ackWriter := testPipe(t)
	exitReader, exitWriter := testPipe(t)
	for _, f := range []*os.File{ready, ack} {
		if err := f.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestObservedGroupTreeHelper$")
	cmd.Env = append(os.Environ(), "WEFT_GROUP_TREE_ROLE=leader", "WEFT_GROUP_TREE_CHANGE="+change)
	cmd.ExtraFiles = []*os.File{readyWriter, changeReader, ackWriter, exitReader}
	ConfigureCommand(cmd)
	t.Cleanup(func() {
		_ = release.Close()
		_ = exitWriter.Close()
		if cmd.Process != nil && cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	var childPID int
	var exiting atomic.Bool
	changed := func() {
		if _, err := release.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(ack).ReadString('\n')
		if err != nil || strings.TrimSpace(line) != "command-ok" {
			t.Fatalf("child command handshake: %q %v", line, err)
		}
	}
	probe := uncertainLaunchProbe{
		capture: func(_ context.Context, pid int) (ProcessIdentity, error) {
			line, err := bufio.NewReader(ready).ReadString('\n')
			if err != nil {
				return ProcessIdentity{}, err
			}
			childPID, err = strconv.Atoi(strings.TrimSpace(line))
			if err != nil {
				return ProcessIdentity{}, err
			}
			if before {
				changed()
			}
			return ProcessIdentity{PID: pid, Group: pid, Birth: "engine-birth"}, nil
		},
		census: func(context.Context) ([]ProcessIdentity, error) {
			if exiting.Load() {
				return nil, nil
			}
			group, err := syscall.Getpgid(childPID)
			if err != nil {
				return nil, err
			}
			return []ProcessIdentity{{PID: childPID, ParentPID: cmd.Process.Pid, Group: group, Birth: "child-birth"}, {PID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "engine-birth"}}, nil
		},
	}
	observer := &deadlineEvidenceObserver{}
	ctx := WithProcessIdentityProbe(WithProcessObserver(t.Context(), observer), probe)
	if err := StartObserved(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	value, _ := observedCommands.Load(cmd)
	tracked := value.(*observedCommand)
	// Drive the remaining samples synchronously, without overlapping accepted
	// snapshots from the periodic observer.
	tracked.stop()
	<-tracked.done
	if _, err := tracked.sample(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !before {
		changed()
		if _, err := tracked.sample(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	found := false
	for _, id := range tracked.ownedSnapshot() {
		if id.PID == childPID && id.Birth == "child-birth" {
			found = true
		}
	}
	if !found {
		t.Fatal("traceable detached child silently dropped")
	}
	exiting.Store(true)
	_ = exitWriter.Close()
	err = WaitObserved(ctx, cmd)
	if err != nil || !observer.evidence.DrainKnown || len(observer.evidence.Owned) != 1 {
		t.Fatalf("traceable detached command failed residual drain: %v %+v", err, observer.evidence)
	}
}
