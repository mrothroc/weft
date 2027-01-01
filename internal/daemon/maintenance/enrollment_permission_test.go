//go:build unix

package maintenance

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestEnrollmentPermissionErrorNamesPathAndRemedy(t *testing.T) {
	for _, stage := range []string{"lock", "create", "directory sync"} {
		t.Run(stage, func(t *testing.T) {
			name := "index.json"
			r, i, _ := cohortFixture(t)
			switch stage {
			case "lock":
				name = "enrollment.lock"
				if err := os.WriteFile(filepath.Join(r.directory, name), nil, 0400); err != nil {
					t.Fatal(err)
				}
			case "create":
				if err := os.WriteFile(filepath.Join(r.directory, "enrollment.lock"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(r.directory, 0500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Chmod(r.directory, 0700); err != nil {
						t.Error(err)
					}
				})
			case "directory sync":
				r.beforeDirectorySync = func() error { return syscall.EPERM }
			}
			_, err := r.Enroll(t.Context(), i, "request", false, "")
			if !errors.Is(err, os.ErrPermission) {
				if os.Geteuid() == 0 && err == nil {
					t.Skip("root bypasses mode bits")
				}
				t.Fatalf("permission cause: %v", err)
			}
			for _, want := range []string{filepath.Join(r.directory, name), "maintenance intent journal", "runtime root", "0700", "sandbox writable roots"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("missing %q in %v", want, err)
				}
			}
		})
	}
}

func TestEnrollmentErrorPreservesOtherCauses(t *testing.T) {
	r, _, _ := cohortFixture(t)
	if err := r.enrollmentError("index.json", syscall.ENOSPC); err != syscall.ENOSPC {
		t.Fatalf("unexpected permission advice: %v", err)
	}
	err := r.update(t.Context(), func(*cohortIndex) error { return os.ErrPermission })
	if err != os.ErrPermission {
		t.Fatalf("callback error relabeled: %v", err)
	}
}
