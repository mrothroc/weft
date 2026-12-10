//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocEnrollScopeRefusalBeforePlacementAllocation(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	for _, shape := range []string{"journal-link", "parent-link", "journal-directory"} {
		t.Run(shape, func(t *testing.T) {
			fixture := newB1EnrollmentFixture(t, base)
			fixture.setenv("HOME", fixture.root)
			fixture.setenv(runtimepath.AuthorityEnv, "")
			outside := t.TempDir()
			if err := os.WriteFile(filepath.Join(outside, "daemon.db"), []byte("must not open"), 0600); err != nil {
				t.Fatal(err)
			}
			parent := filepath.Join(fixture.root, ".weft")
			journal := filepath.Join(parent, "daemon.db")
			if shape == "parent-link" {
				if err := os.Symlink(outside, parent); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
				if shape == "journal-link" {
					if err := os.Symlink(filepath.Join(outside, "daemon.db"), journal); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.Mkdir(journal, 0700); err != nil {
						t.Fatal(err)
					}
				}
			}
			before := enrollmentFiles(t, outside)
			out, diag, err := fixture.invoke(t)
			enrollmentKind(t, out, diag, err, "adhoc_reference_scope_mismatch")
			if after := enrollmentFiles(t, outside); !reflect.DeepEqual(before, after) {
				t.Fatal("scope refusal created or changed state")
			}
			layout, err := fixture.inputs.Layout()
			if err != nil {
				t.Fatal(err)
			}
			if _, err = os.Lstat(filepath.Join(layout.Root, "maintenance")); !os.IsNotExist(err) {
				t.Fatal("scope refusal allocated tracking state", err)
			}
			entries, err := os.ReadDir(fixture.root)
			if err != nil || len(entries) != 1 || entries[0].Name() != ".weft" {
				t.Fatalf("source changed: %v %v", entries, err)
			}
		})
	}
}
