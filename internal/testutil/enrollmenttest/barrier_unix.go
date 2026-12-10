//go:build unix

package enrollmenttest

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

type BarrierChild struct {
	Cmd                *exec.Cmd
	Ready, Release     *os.File
	CausePath          string
	Out, Diag          bytes.Buffer
	Staged             bool
	Waiting, LastEvent byte
}

func StartBarrier(t *testing.T, f Fixture, fault WALFault, args ...string) *BarrierChild {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	in, Release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	Cmd := Child(t, f.Inputs, "enroll-cli", append([]string{"adhoc", "enroll", "--root", f.Root, "--json"}, args...)...)
	mode, role := fault.Mode, fault.Role
	if role == "recovery" || role == "wal-publisher" || role == "identity-reader" || role == "direct-open" || role == "direct-effect" {
		Cmd.Args = []string{Cmd.Path, "-test.run=^TestAdhocEnrollRecoveryReader$"}
		Cmd.Env = append(Cmd.Env, "GO_WEFT_RECOVERY_DB="+filepath.Join(f.Root, ".weft", "daemon.db"))
	}
	if role == "dispatch" {
		Cmd.Args = []string{Cmd.Path, "-test.run=^TestAdhocDispatchRecoveryChild$"}
		Cmd.Dir = f.Root
		Cmd.Env = append(Cmd.Env, "GO_WEFT_DISPATCH_ROOT="+f.Root)
	}
	CausePath := filepath.Join(t.TempDir(), "cause")
	fault.CauseTrace = CausePath
	child := &BarrierChild{Cmd: Cmd, Ready: r, Release: Release, CausePath: CausePath, Staged: mode == "filesystem" || mode == "preparation"}
	Cmd.ExtraFiles = []*os.File{w, in}
	ApplyWALFault(t, Cmd, fault)
	Cmd.Stdout = &child.Out
	Cmd.Stderr = &child.Diag
	if role == "wal-publisher" {
		Cmd.Stdout = w
		Cmd.Stdin = in
	}
	if err = Cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	_ = in.Close()
	if err = r.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Cmd.Process.Kill(); _ = Cmd.Wait(); _ = r.Close(); _ = Release.Close() })
	return child
}

func (c *BarrierChild) Event(t *testing.T) byte {
	t.Helper()
	stage, err := c.readEvent()
	if err != nil {
		t.Fatal(err)
	}
	return stage
}

func (c *BarrierChild) readEvent() (byte, error) {
	var b [1]byte
	_, err := io.ReadFull(c.Ready, b[:])
	if err == io.EOF {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	c.LastEvent = b[0]
	if c.Staged && (b[0] == 'T' || b[0] == 'S') {
		c.Waiting = b[0]
	}
	return b[0], nil
}

func (c *BarrierChild) Send(t *testing.T, token byte) {
	t.Helper()
	if c.Cmd.ProcessState != nil {
		t.Fatalf("release after child exit: last barrier=%q status=%v stderr=%q", c.LastEvent, c.Cmd.ProcessState, c.Diag.Bytes())
	}
	if _, err := c.Release.Write([]byte{token}); err != nil {
		exit := c.Cmd.Wait()
		t.Fatalf("release token=%q failed: %v; last barrier=%q exit=%v stdout=%q stderr=%q cause=%q", token, err, c.LastEvent, exit, c.Out.Bytes(), c.Diag.Bytes(), c.Cause())
	}
}

func (c *BarrierChild) Resume(t *testing.T) {
	t.Helper()
	token := byte(1)
	if c.Staged {
		if c.Waiting == 0 {
			t.Fatalf("release without a pending barrier: last event=%q", c.LastEvent)
		}
		token = c.Waiting
		c.Waiting = 0
	}
	c.Send(t, token)
}

func (c *BarrierChild) CollectWhilePaused(t *testing.T) {
	t.Helper()
	if !c.Staged || c.Waiting != 'S' {
		t.Fatalf("GC request without filesystem pause: last event=%q waiting=%q", c.LastEvent, c.Waiting)
	}
	c.Send(t, 'G')
	c.Expect(t, 'g')
}

func (c *BarrierChild) Expect(t *testing.T, stage byte) {
	t.Helper()
	got, err := c.readEvent()
	if err != nil {
		_ = c.Cmd.Process.Kill()
		exit := c.Cmd.Wait()
		t.Fatalf("barrier read failed want=%q last=%q waiting=%q: %v; exit=%v stdout=%q stderr=%q cause=%q",
			stage, c.LastEvent, c.Waiting, err, exit, c.Out.Bytes(), c.Diag.Bytes(), c.Cause())
	}
	if got != stage {
		if got != 0 {
			t.Fatalf("barrier stage=%q want=%q waiting=%q", got, stage, c.Waiting)
		}
		exit := c.Cmd.Wait()
		t.Fatalf("barrier EOF want=%q last barrier=%q waiting=%q exit=%v stdout=%q stderr=%q cause=%q", stage, c.LastEvent, c.Waiting, exit, c.Out.Bytes(), c.Diag.Bytes(), c.Cause())
	}
}

func (c *BarrierChild) Cause() []byte { raw, _ := os.ReadFile(c.CausePath); return raw }

func BothResults(t *testing.T, f Fixture, a, b *BarrierChild, ae, be error) {
	t.Helper()
	if ae != nil || be != nil {
		t.Fatalf("both enrollments must succeed: creator err=%v stdout=%q stderr=%q; loser err=%v stdout=%q stderr=%q", ae, a.Out.Bytes(), append(a.Diag.Bytes(), a.Cause()...), be, b.Out.Bytes(), append(b.Diag.Bytes(), b.Cause()...))
	}
	ar := ResultFromOutput(t, f.Root, a.Out.Bytes(), a.Diag.Bytes(), ae)
	br := ResultFromOutput(t, f.Root, b.Out.Bytes(), b.Diag.Bytes(), be)
	if ar.IssuerID == "" || ar.IssuerEpoch == "" || ar != br {
		t.Fatalf("shared issuer identity mismatch: creator=%+v loser=%+v", ar, br)
	}
}
