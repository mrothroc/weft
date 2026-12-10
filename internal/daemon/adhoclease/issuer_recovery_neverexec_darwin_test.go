//go:build darwin

package adhoclease

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

// neverExecFixture is a real shell subshell that forked and never executed.
// Orphaned, its starter has exited and launchd is its parent; otherwise it sits
// under a second never-exec subshell (mid) of the still-running starter (root).
type neverExecFixture struct {
	leaf, mid, root int
	started         time.Time
	stop            func()
}

func startNeverExec(t *testing.T, shell string, orphaned bool) neverExecFixture {
	t.Helper()
	gate, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	output, report, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	script := `( IFS= read -r x <&3; exit 0 ) & printf '%s\n' "$!"; exit 0`
	if !orphaned {
		script = `( ( IFS= read -r x <&3; exit 0 ) & printf '%s\n' "$!"; wait ) & wait`
	}
	cmd := exec.Command(shell, "--noprofile", "--norc", "-c", script)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.ExtraFiles = []*os.File{gate}
	cmd.Stdout = report
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	fixture := neverExecFixture{started: time.Now()}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = gate.Close()
	_ = report.Close()
	waited := false
	fixture.stop = func() {
		_ = release.Close()
		_ = output.Close()
		if !waited {
			waited = true
			_ = cmd.Wait()
		}
	}
	t.Cleanup(fixture.stop)
	if err := output.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fscanln(bufio.NewReader(output), &fixture.leaf); err != nil || fixture.leaf <= 1 {
		t.Fatalf("read the subshell PID %d: %v", fixture.leaf, err)
	}
	fixture.root = cmd.Process.Pid
	if orphaned {
		waited = true
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		awaitParent(t, fixture.leaf, 1)
		return fixture
	}
	fixture.mid = parentOf(t, fixture.leaf)
	if parentOf(t, fixture.mid) != fixture.root {
		t.Fatalf("fixture chain %d -> %d does not reach its starter %d", fixture.leaf, fixture.mid, fixture.root)
	}
	return fixture
}

func parentOf(t *testing.T, pid int) int {
	t.Helper()
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		t.Fatal(err)
	}
	return int(kp.Eproc.Ppid)
}

func awaitParent(t *testing.T, pid, parent int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); parentOf(t, pid) != parent; {
		if time.Now().After(deadline) {
			t.Fatalf("PID %d was not reparented to %d", pid, parent)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// neverExecCensus is a real independent census narrowed to launchd and the named
// PIDs, in that order, so unrelated host processes cannot decide the test.
func neverExecCensus(t *testing.T, pids ...int) recoveryCensus {
	t.Helper()
	table, err := procidentity.CaptureIndependentTable(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	byPID := map[int]procidentity.NativeProcess{}
	for _, row := range table.Processes {
		byPID[row.Process.PID] = row
	}
	table.Processes = nil
	for _, pid := range append([]int{1}, pids...) {
		row, ok := byPID[pid]
		if !ok {
			t.Fatalf("the census has no row for PID %d", pid)
		}
		table.Processes = append(table.Processes, row)
	}
	return recoveryCensus{table: table, boot: time.Now().Add(-48 * time.Hour),
		resolveExec: table.ResolvePreExec, settleExit: table.SettleExit, resolveImage: table.ResolvePreExecImage}
}

func censusRow(t *testing.T, census recoveryCensus, pid int) procidentity.NativeProcess {
	t.Helper()
	for _, row := range census.table.Processes {
		if row.Process.PID == pid {
			return row
		}
	}
	t.Fatalf("no census row for PID %d", pid)
	return procidentity.NativeProcess{}
}

// unrelatedDrain records owners that are absent from every census, born a
// minute before the fixture, so each fixture row is "born after the run".
func unrelatedDrain(started time.Time) legacyDrain {
	drain := legacyTestDrain()
	drain.runner = execproc.ProcessIdentity{PID: 1 << 30, Birth: timefmt.Format(started.Add(-time.Minute))}
	drain.evidence.Leader = execproc.ProcessIdentity{PID: 1<<30 + 1, Group: 1<<30 + 1, Birth: drain.runner.Birth}
	drain.evidence.Owned = nil
	return drain
}

func judgeNeverExec(t *testing.T, drain legacyDrain, census recoveryCensus, roots []string) (time.Duration, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	begin := time.Now()
	_, err := judgeLegacyOwners(ctx, RecoveryObservation{}, []legacyDrain{drain}, census, roots, int64(os.Geteuid()), procidentity.Probe)
	return time.Since(begin), err
}

func requirePendingOrphan(t *testing.T, row procidentity.NativeProcess) {
	t.Helper()
	if !row.PendingExec() || row.Process.ParentPID != 1 || row.UID != int64(os.Geteuid()) {
		t.Fatalf("fixture row is not a coherent orphaned pre-exec row of this user: %+v error=%v", row.Process, row.ReadError)
	}
}

func TestLegacyOwnerProofJudgesAnOrphanedNeverExecProcessByItsImage(t *testing.T) {
	fixture := startNeverExec(t, "/bin/bash", true)
	census := neverExecCensus(t, fixture.leaf)
	leaf := censusRow(t, census, fixture.leaf)
	requirePendingOrphan(t, leaf)
	image, err := census.table.ResolvePreExecImage(t.Context(), leaf)
	if err != nil || image != "/bin/bash" {
		t.Fatalf("kernel image of the never-exec subshell = %q, %v", image, err)
	}

	waited, err := judgeNeverExec(t, unrelatedDrain(fixture.started), census, legacyRoots)
	if err != nil {
		t.Fatalf("an unrelated orphaned never-exec subshell blocked the legacy owner proof after %s: %v", waited, err)
	}
	if waited > time.Second {
		t.Fatalf("the proof waited %s for an exec that never comes", waited)
	}
	t.Logf("orphaned never-exec subshell admitted by its image %s in %s", image, waited)

	// Its admission never hides a recorded owner that is still present.
	self := os.Getpid()
	withOwner := neverExecCensus(t, fixture.leaf, self)
	live := unrelatedDrain(fixture.started)
	live.runner = execproc.ProcessIdentity{PID: self, Birth: censusRow(t, withOwner, self).Process.Birth}
	live.evidence.Leader.Birth = live.runner.Birth
	if _, err := judgeNeverExec(t, live, withOwner, legacyRoots); !errors.Is(err, ErrBindingOwnerLive) {
		t.Fatalf("a present recorded owner was not reported live beside an admitted subshell: %v", err)
	}

	// A subshell still in a recorded process group refuses before any image read.
	grouped := unrelatedDrain(fixture.started)
	grouped.evidence.Leader.Group = leaf.Process.Group
	noImage := census
	noImage.resolveImage = func(context.Context, procidentity.NativeProcess) (string, error) {
		t.Fatal("an image was read for a row the run may own")
		return "", nil
	}
	_, err = judgeNeverExec(t, grouped, noImage, legacyRoots)
	requireLegacyRefusal(t, "a never-exec subshell in a recorded group", "recorded process group", err)
}

func TestLegacyOwnerProofRefusesANeverExecProcessWithRecordedAncestry(t *testing.T) {
	fixture := startNeverExec(t, "/bin/bash", false)
	census := neverExecCensus(t, fixture.leaf, fixture.mid, fixture.root)
	if leaf := censusRow(t, census, fixture.leaf); !leaf.PendingExec() || leaf.Process.ParentPID != fixture.mid {
		t.Fatalf("fixture leaf is not a coherent pre-exec child of the middle subshell: %+v", leaf.Process)
	}
	census.resolveImage = func(context.Context, procidentity.NativeProcess) (string, error) {
		t.Fatal("an image was read for a fork whose ancestry reaches a recorded owner")
		return "", nil
	}
	owned := unrelatedDrain(fixture.started.Add(time.Minute))
	owned.runner = execproc.ProcessIdentity{PID: fixture.root, Birth: censusRow(t, census, fixture.root).Process.Birth}
	owned.evidence.Leader.Birth = owned.runner.Birth
	_, err := judgeNeverExec(t, owned, census, legacyRoots)
	requireLegacyRefusal(t, "a never-exec subshell two forks below a recorded owner", "pre-exec descendant", err)
}

func TestLegacyOwnerProofLocatesANeverExecProcessInsideTheRoots(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, workspaces := filepath.Join(dir, "source"), filepath.Join(dir, "workspaces")
	for name, root := range map[string]string{"the source checkout": source, "a managed workspace": filepath.Join(workspaces, "lease", "tree")} {
		shell := filepath.Join(root, "bin", "shell")
		copyExecutable(t, "/bin/bash", shell)
		fixture := startNeverExec(t, shell, true)
		census := neverExecCensus(t, fixture.leaf)
		requirePendingOrphan(t, censusRow(t, census, fixture.leaf))
		_, err := judgeNeverExec(t, unrelatedDrain(fixture.started), census, []string{source, workspaces})
		requireLegacyRefusal(t, "a never-exec subshell whose image is in "+name, "managed workspace", err)
		if !strings.Contains(err.Error(), fmt.Sprint("PID ", fixture.leaf, " ")) {
			t.Fatalf("the refusal does not name the subshell: %v", err)
		}
		if _, err := judgeNeverExec(t, unrelatedDrain(fixture.started), census, legacyRoots); err != nil {
			t.Fatalf("the same subshell was refused with its image outside the roots: %v", err)
		}
		fixture.stop()
	}
}

func TestPreExecImageRefusesAChangedOrDeletedProcess(t *testing.T) {
	// The parent dies after the census: the row's recorded topology no longer holds.
	fixture := startNeverExec(t, "/bin/bash", false)
	census := neverExecCensus(t, fixture.leaf, fixture.mid, fixture.root)
	leaf := censusRow(t, census, fixture.leaf)
	if image, err := census.table.ResolvePreExecImage(t.Context(), leaf); err != nil || image != "/bin/bash" {
		t.Fatalf("control: image of the unchanged leaf = %q, %v", image, err)
	}
	if err := syscall.Kill(fixture.mid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	awaitParent(t, fixture.leaf, 1)
	if image, err := census.table.ResolvePreExecImage(t.Context(), leaf); !errors.Is(err, procidentity.ErrProcessUnverifiable) || image != "" {
		t.Fatalf("a reparented process kept its census image: %q, %v", image, err)
	}
	_, err := judgeNeverExec(t, unrelatedDrain(fixture.started), census, legacyRoots)
	requireLegacyRefusal(t, "a never-exec process reparented since the census", "is unreadable", err)

	// The image file is removed while the process still runs it.
	shell := filepath.Join(t.TempDir(), "shell")
	copyExecutable(t, "/bin/bash", shell)
	deleted := startNeverExec(t, shell, true)
	census = neverExecCensus(t, deleted.leaf)
	leaf = censusRow(t, census, deleted.leaf)
	requirePendingOrphan(t, leaf)
	if _, err := census.table.ResolvePreExecImage(t.Context(), leaf); err != nil {
		t.Fatalf("control: image before deletion: %v", err)
	}
	if err := os.Remove(shell); err != nil {
		t.Fatal(err)
	}
	if image, err := census.table.ResolvePreExecImage(t.Context(), leaf); !errors.Is(err, procidentity.ErrProcessUnverifiable) || image != "" {
		t.Fatalf("a deleted image was reported as %q, %v", image, err)
	}
	_, err = judgeNeverExec(t, unrelatedDrain(deleted.started), census, legacyRoots)
	requireLegacyRefusal(t, "a never-exec process whose image was deleted", "is unreadable", err)
}

func copyExecutable(t *testing.T, from, to string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	// A copied system binary keeps a platform signature the kernel refuses
	// outside the system volume; an ad hoc signature makes the copy runnable.
	if raw, err := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", to).CombinedOutput(); err != nil {
		t.Fatalf("ad hoc sign %s: %v: %s", to, err, raw)
	}
}
