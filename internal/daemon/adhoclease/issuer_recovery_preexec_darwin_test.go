//go:build darwin

package adhoclease

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

func TestLegacyOwnerProofResolvesForeignPreExecFork(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	gate, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Close() }()
	defer func() { _ = release.Close() }()
	output, report, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = output.Close() }()
	defer func() { _ = report.Close() }()
	deadline, _ := ctx.Deadline()
	if err := output.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}

	// Both subshells fork without exec. The leaf can only exec when the
	// test releases it, and its parent stays in the inherited image.
	cmd := exec.CommandContext(ctx, "/bin/bash", "--noprofile", "--norc", "-c", `
		(
			(
				IFS= read -r release <&3 || exit 0
				exec /bin/bash --noprofile --norc -c 'printf "executed\n"; IFS= read -r stop <&3 || :'
			) &
			leaf=$!
			printf '%s\n' "$leaf"
			wait "$leaf"
		) &
		wait "$!"
	`)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.ExtraFiles = []*os.File{gate}
	cmd.Stdout = report
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = release.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("reap fork fixture: %v", err)
		}
	}()
	_ = gate.Close()
	_ = report.Close()

	reader := bufio.NewReader(output)
	var leafPID int
	if _, err := fmt.Fscanln(reader, &leafPID); err != nil || leafPID <= 1 {
		t.Fatalf("read leaf PID %d: %v", leafPID, err)
	}
	group := cmd.Process.Pid
	uid := int64(os.Geteuid())
	sample := func(pid int, preExec bool) procidentity.NativeProcess {
		t.Helper()
		kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil {
			t.Fatal(err)
		}
		if int(kp.Proc.P_pid) != pid || int(kp.Eproc.Pgid) != group || int64(kp.Eproc.Ucred.Uid) != uid {
			t.Fatalf("unexpected topology or UID for fixture PID %d", pid)
		}
		identity, err := procidentity.Probe(pid)
		birth := identity.StartedAt
		if preExec {
			var state *procidentity.ProcessStateError
			if !errors.As(err, &state) || state.Kind != procidentity.ErrProcessNotExec || state.PID != pid {
				t.Fatalf("expected PID %d to be held before exec: %v", pid, err)
			}
			birth = state.Identity.StartedAt
			// Model the independent census at the owner-proof seam. The
			// per-PID reads above are native, including the pre-exec cause.
			err = &procidentity.ReadError{PID: pid, Op: "census identity", Err: errors.Join(procidentity.ErrProcessUnverifiable, err)}
		} else if err != nil {
			t.Fatal(err)
		}
		if birth.IsZero() {
			t.Fatalf("fixture PID %d has no birth", pid)
		}
		return procidentity.NativeProcess{
			Process:   execproc.ProcessIdentity{PID: pid, ParentPID: int(kp.Eproc.Ppid), Group: group, Birth: timefmt.Format(birth)},
			Identity:  identity,
			UID:       uid,
			ReadError: err,
		}
	}
	leaf := sample(leafPID, true)
	parent := sample(leaf.Process.ParentPID, true)
	root := sample(group, false)
	if parent.Process.ParentPID != group {
		t.Fatalf("fixture parent chain does not reach the foreign group leader: %+v", parent.Process)
	}
	rootBirth := root.Identity.StartedAt
	drain := legacyTestDrain()
	// Use historical IDs outside Darwin's PID range, and births before the
	// fixture, so the snapshot contains no recorded owner or group.
	drain.runner = execproc.ProcessIdentity{PID: 1 << 30, Birth: timefmt.Format(rootBirth.Add(-time.Minute))}
	drain.evidence.Leader = execproc.ProcessIdentity{PID: 1<<30 + 1, Group: 1<<30 + 1, Birth: drain.runner.Birth}
	drain.evidence.Owned = nil
	census := recoveryCensus{
		table: procidentity.IndependentTable{Host: legacyHost, OperatorUID: uid, Processes: []procidentity.NativeProcess{leaf, parent, root}},
		boot:  rootBirth.Add(-time.Hour),
	}
	census.resolveExec = func(context.Context, procidentity.NativeProcess) (procidentity.Identity, string, error) {
		t.Fatal("started an exec wait without proving the original topology")
		return procidentity.Identity{}, "", nil
	}
	missingParent := census
	missingParent.table.Processes = []procidentity.NativeProcess{leaf, root}
	_, err = judgeLegacyOwners(ctx, RecoveryObservation{}, []legacyDrain{drain}, missingParent, legacyRoots, uid, legacyReprobe)
	requireLegacyRefusal(t, "coherent fork with no parent row", "is unreadable", err)

	ownedFork := drain
	ownedFork.runner = execproc.ProcessIdentity{PID: root.Process.PID, Birth: root.Process.Birth}
	_, err = judgeLegacyOwners(ctx, RecoveryObservation{}, []legacyDrain{ownedFork}, census, legacyRoots, uid, legacyReprobe)
	requireLegacyRefusal(t, "coherent fork with recorded ancestry", "pre-exec descendant", err)

	reprobe := func(pid int) (procidentity.Identity, error) {
		identity, err := procidentity.Probe(pid)
		if pid == leafPID && errors.Is(err, procidentity.ErrProcessNotExec) {
			// Freeze the first read while still pre-exec, then let the
			// leaf publish a positive exec signal and stay alive.
			if _, writeErr := fmt.Fprintln(release, "exec"); writeErr != nil {
				t.Fatal(writeErr)
			}
			if line, readErr := reader.ReadString('\n'); readErr != nil || line != "executed\n" {
				t.Fatalf("read exec signal %q: %v", line, readErr)
			}
		}
		return identity, err
	}
	census.resolveExec = func(ctx context.Context, row procidentity.NativeProcess) (procidentity.Identity, string, error) {
		if _, err := reprobe(row.Process.PID); !errors.Is(err, procidentity.ErrProcessNotExec) {
			t.Fatalf("expected first read to observe the held fork: %v", err)
		}
		return census.table.ResolvePreExec(ctx, row)
	}
	if _, err := judgeLegacyOwners(ctx, RecoveryObservation{}, []legacyDrain{drain}, census, legacyRoots, uid, reprobe); err != nil {
		t.Fatalf("foreign fork with no recorded owner or group blocked recovery: %v", err)
	}
}
