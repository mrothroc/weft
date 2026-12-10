package procidentity

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func assertUnverifiableRow(t *testing.T, err error, pid int, cause error) {
	t.Helper()
	var read *ReadError
	if !errors.Is(err, ErrProcessUnverifiable) || !errors.As(err, &read) || read.PID != pid || !errors.Is(err, cause) {
		t.Fatalf("want classified unverifiable PID %d preserving %v, got %v", pid, cause, err)
	}
}

func TestLinuxCensusReadClassification(t *testing.T) {
	for _, cause := range []error{syscall.ENOENT, syscall.ESRCH, syscall.EACCES, syscall.EPERM, syscall.EIO, fmt.Errorf("read stat: %w", syscall.EACCES)} {
		t.Run(cause.Error(), func(t *testing.T) {
			for _, existence := range []error{nil, syscall.EPERM, ErrProcessGone} {
				rows, err := linuxCensusRows(t.Context(), []int{42}, func(int) ([]string, error) { return nil, cause }, func() (int64, error) { return 1000, nil }, func(int) error { return existence })
				if errors.Is(existence, ErrProcessGone) {
					if err != nil || len(rows) != 0 {
						t.Fatalf("confirmed absence not omitted: %v %v", rows, err)
					}
					continue
				}
				assertUnverifiableRow(t, err, 42, cause)
				if errors.Is(cause, os.ErrPermission) {
					var read *ReadError
					if !errors.As(err, &read) || read.Op != "census identity access (possible hidepid)" {
						t.Fatalf("permission cause not explicitly classified: %v", err)
					}
				}
				if existence != nil && !errors.Is(err, existence) {
					t.Fatalf("existence cause lost: %v", err)
				}
			}
		})
	}
}

func TestLinuxUnknownParentPermissionUnverifiable(t *testing.T) {
	ctx := execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 10, Group: 10}})
	_, err := linuxCensusRows(ctx, []int{20}, func(pid int) ([]string, error) {
		if pid == 20 {
			return nil, syscall.EACCES
		}
		return censusFixtureFields("10"), nil
	}, func() (int64, error) { return 1000, nil }, func(int) error { return nil })
	assertUnverifiableRow(t, err, 20, syscall.EACCES)
}

func TestLinuxCensusBootFailure(t *testing.T) {
	t.Log("CONTROL: whole-census btime failure remains fatal")
	_, err := linuxCensusRows(t.Context(), []int{42}, func(int) ([]string, error) { t.Fatal("row read after boot failure"); return nil, ErrProcessGone }, func() (int64, error) { return 0, syscall.EIO }, nil)
	if !errors.Is(err, syscall.EIO) || errors.Is(err, ErrProcessUnverifiable) {
		t.Fatalf("global boot failure suppressed: %v", err)
	}
}

func TestLinuxCensusReadDirFailure(t *testing.T) {
	t.Log("CONTROL: whole-table enumeration failure remains fatal")
	for _, cause := range []error{syscall.EIO, syscall.ESRCH} {
		_, err := linuxCensus(t.Context(), func() ([]int, error) { return nil, cause }, func(int) ([]string, error) { t.Fatal("read after failed enumeration"); return nil, nil }, func() (int64, error) { t.Fatal("boot after failed enumeration"); return 0, nil }, func(int) error { t.Fatal("existence after failed enumeration"); return nil })
		if !errors.Is(err, cause) || errors.Is(err, ErrProcessUnverifiable) {
			t.Fatalf("global enumeration error misclassified: %v", err)
		}
	}
}

func TestLinuxMalformedCensusRow(t *testing.T) {
	for _, field := range []int{1, 2, 19} {
		fields := censusFixtureFields("10")
		fields[field] = "invalid"
		_, err := linuxCensusRows(t.Context(), []int{42}, func(int) ([]string, error) { return fields, nil }, func() (int64, error) { return 1000, nil }, func(int) error { return nil })
		if !errors.Is(err, ErrProcessUnverifiable) {
			t.Fatalf("malformed field %d presumed absent: %v", field, err)
		}
	}
}
