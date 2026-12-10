package procidentity

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

func TestBracketedImageRefusesAnythingButAnAbsoluteExistingImage(t *testing.T) {
	steady := func() error { return nil }
	present := func(string) error { return nil }
	fixed := func(path string) func() (string, error) { return func() (string, error) { return path, nil } }
	if image, err := bracketedImage(steady, fixed("/usr/bin/tool"), present); err != nil || image != "/usr/bin/tool" {
		t.Fatalf("a steady absolute image was refused: %q, %v", image, err)
	}
	refused := func(name, image string, err error) {
		t.Helper()
		if image != "" || !errors.Is(err, ErrProcessUnverifiable) {
			t.Fatalf("%s yielded image %q, error %v", name, image, err)
		}
	}
	for name, path := range map[string]string{
		"an empty path": "", "a relative path": "bin/tool", "a dot-relative path": "./tool",
		"an unclean path": "/usr/bin/../../src/tool", "a deleted Linux image": "/usr/bin/tool (deleted)",
	} {
		image, err := bracketedImage(steady, fixed(path), present)
		refused(name, image, err)
	}
	image, err := bracketedImage(steady, func() (string, error) { return "/usr/bin/tool", errors.New("read failed") }, present)
	refused("a failed read that still returned a path", image, err)
	image, err = bracketedImage(steady, fixed("/usr/bin/tool"), func(string) error { return os.ErrNotExist })
	refused("an image that no longer exists", image, err)

	// The witness runs once before and once after the read, and either may veto.
	for _, failAt := range []int{1, 2} {
		calls, read := 0, false
		witness := func() error {
			if calls++; calls == failAt {
				return errors.New("identity changed")
			}
			return nil
		}
		image, err := bracketedImage(witness, func() (string, error) { read = true; return "/usr/bin/tool", nil }, present)
		refused(fmt.Sprintf("a witness failing on call %d", failAt), image, err)
		if calls != failAt || read != (failAt == 2) {
			t.Fatalf("witness failing on call %d: %d witness calls, image read=%v", failAt, calls, read)
		}
	}
}

func TestLinuxIndependentImageNeedsTheSamePreExecProcessOnBothSides(t *testing.T) {
	const pid, uid = 4242, 1000
	birth := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	identity := execproc.ProcessIdentity{PID: pid, ParentPID: 1, Group: 4000, Birth: timefmt.Format(birth)}
	pre := &ProcessStateError{PID: pid, Identity: Identity{StartedAt: birth}, Kind: ErrProcessNotExec}
	row := NativeProcess{Process: identity, UID: uid, ReadError: censusReadError(pid, pre, func(int) error { return nil })}
	if !row.PendingExec() {
		t.Fatal("the fixture row is not a coherent pre-exec row")
	}
	const plain = "Uid:\t1000\t1000\t1000\t1000\nGid:\t1000\t1000\t1000\t1000\n"
	type seen struct {
		id    execproc.ProcessIdentity
		uid   int64
		creds string
		state error
	}
	steady := seen{identity, uid, plain, pre}
	run := func(first, second seen, link string, linkErr error) (string, error) {
		calls := 0
		return linuxIndependentImage(row, func() (execproc.ProcessIdentity, int64, string, error) {
			at := first
			if calls++; calls > 1 {
				at = second
			}
			return at.id, at.uid, at.creds, at.state
		}, func() (string, error) { return link, linkErr }, func(string) error { return nil })
	}
	if image, err := run(steady, steady, "/usr/bin/bash", nil); err != nil || image != "/usr/bin/bash" {
		t.Fatalf("a steady pre-exec row was refused: %q, %v", image, err)
	}
	change := func(edit func(*seen)) seen {
		next := steady
		edit(&next)
		return next
	}
	for name, after := range map[string]seen{
		"a new parent":         change(func(s *seen) { s.id.ParentPID = 77 }),
		"a new group":          change(func(s *seen) { s.id.Group = 77 }),
		"a new birth":          change(func(s *seen) { s.id.Birth = timefmt.Format(birth.Add(time.Second)) }),
		"another owner":        change(func(s *seen) { s.uid = uid + 1 }),
		"changed capabilities": change(func(s *seen) { s.creds = plain + "CapEff:\t0000000000000001\n" }),
		"a completed exec":     change(func(s *seen) { s.state = nil }),
		"an exit":              change(func(s *seen) { s.state = &ProcessStateError{PID: pid, Kind: ErrProcessExited} }),
		"a set-id credential":  change(func(s *seen) { s.creds = "Uid:\t1000\t0\t0\t0\n" }),
	} {
		for side, pair := range map[string][2]seen{"before": {after, steady}, "after": {steady, after}} {
			if image, err := run(pair[0], pair[1], "/usr/bin/bash", nil); image != "" || !errors.Is(err, ErrProcessUnverifiable) {
				t.Fatalf("%s seen %s the read yielded %q, %v", name, side, image, err)
			}
		}
	}
	if image, err := run(steady, steady, "", os.ErrPermission); image != "" || !errors.Is(err, ErrProcessUnverifiable) {
		t.Fatalf("an unreadable exe link yielded %q, %v", image, err)
	}
	if image, err := run(steady, steady, "/usr/bin/bash (deleted)", nil); image != "" || !errors.Is(err, ErrProcessUnverifiable) {
		t.Fatalf("a deleted exe link yielded %q, %v", image, err)
	}
	executed := row
	executed.ReadError = nil
	if image, err := linuxIndependentImage(executed, nil, nil, nil); image != "" || !errors.Is(err, ErrProcessUnverifiable) {
		t.Fatalf("a row that is not pre-exec yielded %q, %v", image, err)
	}
}

func TestResolvePreExecImageRefusesRowsItDoesNotOwn(t *testing.T) {
	birth := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	pre := &ProcessStateError{PID: 4242, Identity: Identity{StartedAt: birth}, Kind: ErrProcessNotExec}
	row := NativeProcess{Process: execproc.ProcessIdentity{PID: 4242, ParentPID: 1, Group: 4000, Birth: timefmt.Format(birth)}, UID: 501,
		ReadError: censusReadError(4242, pre, func(int) error { return nil })}
	if _, err := (IndependentTable{OperatorUID: 502}).ResolvePreExecImage(t.Context(), row); !errors.Is(err, ErrProcessUnverifiable) {
		t.Fatalf("a row of another user: %v", err)
	}
	executed := row
	executed.ReadError = nil
	if _, err := (IndependentTable{OperatorUID: 501}).ResolvePreExecImage(t.Context(), executed); !errors.Is(err, ErrProcessUnverifiable) {
		t.Fatalf("a row that is not pre-exec: %v", err)
	}
	expired := IndependentTable{OperatorUID: 501, deadline: time.Now().Add(-time.Second)}
	if _, err := expired.ResolvePreExecImage(t.Context(), row); err == nil {
		t.Fatal("an expired inspection deadline still read an image")
	}
}
