//go:build unix

package processtest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocEnrollmentBootstrapOwnerHandoff(t *testing.T) {
	binary := buildEnrollmentWALOverlay(t)
	t.Run("converges", func(t *testing.T) { testBootstrapOwnerHandoff(t, binary, false) })
	t.Run("different_root", func(t *testing.T) { testBootstrapOwnerHandoff(t, binary, true) })
	t.Run("native_wait", func(t *testing.T) {
		f := enrollmenttest.NewFixture(t)
		cfg := f.Seed(t, admissionstore.New)
		lease, err := enrollmentlock.Acquire(t.Context(), cfg.Path)
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Close()
		f.Setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		loser := enrollmenttest.StartBarrier(t, f,
			enrollmenttest.WALFault{Protocol: enrollmenttest.WALHandoff, Mode: enrollmenttest.WALOwnerHandoff, Role: enrollmenttest.WALLoser},
			"enrollment-wal-proof", "handoff_wait", cfg.Path)
		// The attested child can reach only the native lock in this arm.
		// Keep the real parent lock held until the child reports contention.
		loser.Expect(t, 'L')
		lease.Close()
		loser.Expect(t, 0)
		if err := loser.Cmd.Wait(); err != nil {
			t.Fatalf("native handoff: %v %s", err, loser.Diag.Bytes())
		}
	})
}

func testBootstrapOwnerHandoff(t *testing.T, binary string, differentRoot bool) {
	t.Helper()
	f := enrollmenttest.NewFixture(t)
	f.Setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
	creator := enrollmenttest.StartBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALHandoff, Mode: enrollmenttest.WALOwnerHandoff, Role: enrollmenttest.WALCreator})
	creator.Expect(t, 'K')
	contender := f
	if differentRoot {
		contender.Setenv(runtimepath.AuthorityEnv, filepath.Join(t.TempDir(), "other"))
	}
	loser := enrollmenttest.StartBarrier(t, contender, enrollmenttest.WALFault{Protocol: enrollmenttest.WALHandoff, Mode: enrollmenttest.WALOwnerHandoff, Role: enrollmenttest.WALLoser})
	loser.Expect(t, 'E')
	creator.Resume(t)
	creator.Expect(t, 'P')
	loser.Resume(t)
	stage := loser.Event(t)
	if stage != 'J' && stage != 'L' {
		t.Fatalf("expected real initializer W or native O wait, got %q", stage)
	}
	t.Logf("contender boundary %c (J=initializer writer, L=native owner wait)", stage)
	creator.Resume(t)
	ce := creator.Cmd.Wait()
	if differentRoot {
		// After native contention the fresh eligibility read must see the
		// winner's root before even taking the initializer writer (J).
		if stage != 'L' {
			t.Fatalf("contender entered initializer before ownership: %q", stage)
		}
		loser.Expect(t, 0)
		le := loser.Cmd.Wait()
		enrollmenttest.ResultFromOutput(t, f.Root, creator.Out.Bytes(), creator.Diag.Bytes(), ce)
		enrollmenttest.RequireKind(t, loser.Out.Bytes(), loser.Diag.Bytes(), le, "adhoc_enrollment_authority_root_mismatch")
		if _, err := os.Lstat(contender.Inputs.AuthorityDir); !os.IsNotExist(err) {
			t.Fatalf("contender created authority root: %v", err)
		}
		return
	}
	if stage == 'J' {
		loser.Resume(t)
	} else {
		loser.Expect(t, 'J')
		loser.Resume(t)
	}
	le := loser.Cmd.Wait()
	t.Logf("creator err=%v stderr=%s cause=%s", ce, creator.Diag.Bytes(), creator.Cause())
	t.Logf("contender err=%v stderr=%s cause=%s", le, loser.Diag.Bytes(), loser.Cause())
	enrollmenttest.BothResults(t, f, creator, loser, ce, le)
}

func TestAdhocEnrollmentPreDatabaseOwner(t *testing.T) {
	binary := buildEnrollmentWALOverlay(t)
	for _, mode := range []string{"before_directory", "after_directory", "after_file", "after_anchor"} {
		for _, present := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/present=%v", mode, present), func(t *testing.T) {
				f := enrollmenttest.NewFixture(t)
				f.Setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
				path := filepath.Join(f.Root, ".weft", "daemon.db")
				if present {
					if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
						t.Fatal(err)
					}
				}
				a := enrollmenttest.StartBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALPreDatabase, Mode: enrollmenttest.WALMode(mode), Role: enrollmenttest.WALCreator})
				wanted := map[string]byte{"before_directory": 'N', "after_directory": 'M', "after_file": 'F', "after_anchor": 'A'}[mode]
				a.Expect(t, wanted)
				b := enrollmenttest.StartBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALPreDatabase, Mode: enrollmenttest.WALMode(mode), Role: enrollmenttest.WALLoser})
				b.Expect(t, 'D')
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("database created before genesis barrier: %v", err)
				}
				a.Resume(t)
				a.Expect(t, 'L')
				b.Resume(t)
				be, ae := b.Cmd.Wait(), a.Cmd.Wait()
				enrollmenttest.BothResults(t, f, a, b, ae, be)
			})
		}
	}
}
