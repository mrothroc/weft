package procidentity

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func TestM0IndependentRowsRetainUnreadable(t *testing.T) {
	rows := []execproc.ProcessIdentity{{PID: 41}, {PID: 42}}
	calls := 0
	observed, err := independentRows(t.Context(), rows, func(_ context.Context, row execproc.ProcessIdentity) NativeProcess {
		result := NativeProcess{Process: row, UID: 7}
		if row.PID == 41 {
			result.ReadError = syscall.EINVAL
		}
		return result
	}, func(int) error { calls++; return nil })
	if err != nil || len(observed) != 2 || calls != 1 || !errors.Is(observed[0].ReadError, ErrProcessUnverifiable) || observed[1].ReadError != nil {
		t.Fatal("unreadable row must remain without aborting the table", observed, calls, err)
	}
}
func TestM0IndependentGoneRequiresExistence(t *testing.T) {
	for _, name := range []string{"gone", "present", "permission", "read-esrch"} {
		t.Run(name, func(t *testing.T) {
			cause := error(syscall.EINVAL)
			if name == "read-esrch" {
				cause = syscall.ESRCH
			}
			calls := 0
			rows, err := independentRows(t.Context(), []execproc.ProcessIdentity{{PID: 41}}, func(_ context.Context, p execproc.ProcessIdentity) NativeProcess {
				return NativeProcess{Process: p, UID: 7, ReadError: cause}
			}, func(int) error {
				calls++
				switch name {
				case "gone":
					return ErrProcessGone
				case "permission":
					return syscall.EPERM
				default:
					return nil
				}
			})
			if err != nil || calls != 1 {
				t.Fatal("independent existence owner not consulted", calls, err)
			}
			if name == "gone" {
				if len(rows) != 0 {
					t.Fatal("confirmed gone row retained", rows)
				}
			} else if len(rows) != 1 || !errors.Is(rows[0].ReadError, ErrProcessUnverifiable) {
				t.Fatal("read errno presumed death", rows)
			}
		})
	}
}

func TestM0IndependentNativeUID(t *testing.T) {
	table, err := CaptureIndependentTable(t.Context())
	if err != nil {
		t.Fatal("native table unavailable", err)
	}
	for _, row := range table.Processes {
		if row.Process.PID == os.Getpid() {
			if row.UID != int64(os.Geteuid()) || table.OperatorUID != row.UID || row.ReadError != nil {
				t.Fatal("coordinator ownership not captured coherently", row, table.OperatorUID)
			}
			return
		}
	}
	t.Fatal("coordinator absent from native table")
}

func TestM0VerifiedAncestryBirthAndGroups(t *testing.T) {
	root := execproc.ProcessIdentity{PID: 41, Group: 41, ParentPID: 1, Birth: "root-birth"}
	child := execproc.ProcessIdentity{PID: 42, Group: 42, ParentPID: 41, Birth: "child-birth"}
	grandchild := execproc.ProcessIdentity{PID: 43, Group: 43, ParentPID: 42, Birth: "grandchild-birth"}
	foreign := execproc.ProcessIdentity{PID: 44, Group: 41, ParentPID: 1, Birth: "foreign-birth"}
	rows := []execproc.ProcessIdentity{grandchild, child, foreign, root}
	ancestry, err := VerifiedCensusAncestry([]execproc.ProcessIdentity{root}, rows)
	if err != nil || !ancestry[42] || !ancestry[43] || ancestry[44] {
		t.Fatal("ancestry confused with group membership", ancestry, err)
	}
	root.Birth = "reused-birth"
	if _, err = VerifiedCensusAncestry([]execproc.ProcessIdentity{root}, rows); !errors.Is(err, ErrProcessUnverifiable) {
		t.Fatal("reused root accepted", err)
	}
}

func TestM0IndependentPrefixErrorsStayPerRow(t *testing.T) {
	seed := NativeProcess{Process: execproc.ProcessIdentity{PID: 42}, UID: 7, ReadError: ErrProcessUnverifiable}
	captured := false
	rows, read := independentCapturePlan([]NativeProcess{seed}, func(context.Context, execproc.ProcessIdentity) NativeProcess { captured = true; return NativeProcess{} })
	observed, err := independentRows(t.Context(), rows, read, func(int) error { return nil })
	if err != nil || len(observed) != 1 || observed[0].UID != 7 || !errors.Is(observed[0].ReadError, ErrProcessUnverifiable) || captured {
		t.Fatal("prefix error aborted or erased native ownership", observed, captured, err)
	}
}
