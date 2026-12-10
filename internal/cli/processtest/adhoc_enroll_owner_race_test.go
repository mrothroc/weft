//go:build unix

package processtest

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// Extend the existing private driver overlay; every readiness event observes a
// real operation, and the held writer and receipt are released only by a pipe.
func testAdhocEnrollmentOwnerWindows(t *testing.T) {
	t.Helper()
	binary := buildEnrollmentWALOverlay(t)
	t.Run("base_receipt_writer", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		f := enrollmenttest.NewFixture(t)
		path := filepath.Join(f.Root, ".weft", "daemon.db")
		if err := admissionstore.New(path).Initialize(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.Setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		owner := enrollmenttest.StartBarrier(t, f,
			enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALOwnerReceipt, Role: enrollmenttest.WALCreator})
		owner.Expect(t, 'W')
		probe := enrollmenttest.StartBarrier(t, f,
			enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALOwnerReceipt, Role: enrollmenttest.WALLoser},
			"enrollment-wal-proof", "receipt_writer", path)
		expectWALProof(t, probe, 'X')
		owner.Resume(t)
		err := owner.Cmd.Wait()
		enrollmenttest.ResultFromOutput(t, f.Root, owner.Out.Bytes(), owner.Diag.Bytes(), err)
	})
	t.Run("base_receipt_pending", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		f, cfg := pendingWALProofFixture(t, binary, true)
		probe := enrollmenttest.StartBarrier(t, f,
			enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALOwnerPending, Role: enrollmenttest.WALLoser},
			"enrollment-wal-proof", "pending", cfg.Path)
		expectWALProof(t, probe, 'R')
	})
	for _, tc := range []struct {
		name, mode  string
		owner, base byte
	}{
		{"window_A_receipt_writer", "owner_receipt", 'W', 'X'},
		{"window_B_receipt_before_directory", "owner_pending", 'P', 'R'},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cliartifact.ParallelProcess(t)
			f := newEnrollmentFixtureExplicit(t)
			authority := filepath.Join(t.TempDir(), "authority")
			f.setenv(runtimepath.AuthorityEnv, authority)
			path := filepath.Join(f.root, ".weft", "daemon.db")
			if err := admissionstore.New(path).Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
			f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
			owner := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALMode(tc.mode), Role: enrollmenttest.WALCreator})
			owner.expect(t, tc.owner)
			if _, err := os.Lstat(authority); !os.IsNotExist(err) {
				t.Fatalf("owner created authority parent before barrier: %v", err)
			}
			reader, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
			if err != nil {
				t.Fatal(err)
			}
			var receipts int
			err = reader.QueryRowContext(t.Context(), "SELECT count(*) FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'").Scan(&receipts)
			closeErr := reader.Close()
			wantReceipts := 0
			if tc.mode == "owner_pending" {
				wantReceipts = 1
			}
			if err != nil || closeErr != nil || receipts != wantReceipts {
				t.Fatalf("barrier receipt count=%d want=%d query=%v close=%v", receipts, wantReceipts, err, closeErr)
			}
			t.Logf("owner paused at %c: %s", tc.owner, tc.name)
			contender := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALMode(tc.mode), Role: enrollmenttest.WALLoser})
			stage := contender.event(t)
			if stage != tc.base && stage != 'L' {
				t.Fatalf("contender stage=%q want base=%q or native wait=L", stage, tc.base)
			}
			t.Logf("contender reached %c while owner remains paused", stage)
			var contenderErr error
			if stage == tc.base {
				contenderErr = contender.cmd.Wait()
				kind := "adhoc_enrollment_preparation_busy"
				if tc.mode == "owner_pending" {
					kind = "adhoc_enrollment_recovery_required"
					if !bytes.Contains(contender.cause(), []byte("state: ENROLLING")) {
						t.Fatal("pending window did not observe ENROLLING")
					}
				} else if !bytes.Contains(contender.cause(), []byte("sqlite: 5\n")) {
					t.Fatal("writer window did not observe real SQLite BUSY")
				}
				enrollmentKind(t, contender.out.Bytes(), contender.diag.Bytes(), contenderErr, kind)
			}
			owner.resume(t)
			ownerErr := owner.cmd.Wait()
			if stage == 'L' {
				contenderErr = contender.cmd.Wait()
			}
			enrollmentBothResults(t, f, owner, contender, ownerErr, contenderErr)
		})
	}
	for _, tc := range []struct{ name, mode string }{
		{"absent_then_wal_namespace_busy", "namespace_busy"},
		{"namespace_owner_deadline", "namespace_deadline"},
		{"namespace_without_witness", "namespace_direct"},
		{"namespace_pair_appears", "namespace_pair_race"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cliartifact.ParallelProcess(t)
			f := newEnrollmentFixtureExplicit(t)
			f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
			loser := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALMode(tc.mode), Role: enrollmenttest.WALLoser})
			loser.expect(t, 'N')
			creator := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALMode(tc.mode), Role: enrollmenttest.WALCreator})
			creator.expect(t, 'W')
			t.Log("N: absent loser paused; W: creator holds exclusive WAL publication connection")
			loser.resume(t)
			if tc.mode != "namespace_direct" {
				loser.expect(t, 'B')
				t.Log("B: real locator query observed SQLITE_BUSY while W remains held")
			}
			stage := loser.event(t)
			if stage == 0 {
				loserErr := loser.cmd.Wait()
				cause := loser.cause()
				// Reap the creator before reporting the expected base-side failure.
				creator.resume(t)
				creatorErr := creator.cmd.Wait()
				requireNamespaceExitOne(t, loserErr)
				enrollmentKind(t, loser.out.Bytes(), loser.diag.Bytes(), loserErr, "adhoc_enrollment_unavailable")
				node := namespaceCause(t, cause)
				if !namespaceProbeBusy(node) {
					// Not the base refusal: the contender waited without L.
					t.Fatalf("namespace contender stage=%q want native O wait L; exited without the base ProbeError -> sqlite Code 5 refusal: %s", stage, cause)
				}
				if creatorErr != nil {
					t.Fatalf("creator failed: %v %s %s", creatorErr, creator.diag.Bytes(), creator.cause())
				}
				t.Logf("RED: loser exited unavailable before L; ProbeError -> sqlite Code 5 verified; cause=%s", cause)
				t.Fatal("namespace contender must wait at L instead of exiting before ownership")
			}
			if stage != 'L' {
				t.Fatalf("namespace contender stage=%q want native O wait L", stage)
			}
			t.Log("L: genuine native owner-lock wait while W remains held")
			if tc.mode == "namespace_deadline" {
				loser.expect(t, 0)
				loserErr := loser.cmd.Wait()
				cause := loser.cause()
				creator.resume(t)
				creatorErr := creator.cmd.Wait()
				requireNamespaceExitOne(t, loserErr)
				enrollmentKind(t, loser.out.Bytes(), loser.diag.Bytes(), loserErr, "adhoc_enrollment_unavailable")
				var public struct {
					Error struct{ Code string }
				}
				if err := json.Unmarshal(loser.diag.Bytes(), &public); err != nil || public.Error.Code != "INTERNAL" {
					t.Fatalf("deadline refusal lost typed INTERNAL envelope: %s (%v)", loser.diag.Bytes(), err)
				}
				if !namespaceHasCause(namespaceCause(t, cause), "context.deadlineExceededError") || !bytes.Contains(cause, []byte("deadline-exceeded: true\n")) {
					t.Fatalf("owner bound lost context.DeadlineExceeded: %s", cause)
				}
				t.Logf("GREEN AC6: typed unavailable with errors.Is(DeadlineExceeded), before W release; creator cleanup=%v; cause=%s", creatorErr, cause)
				return
			}
			creator.resume(t)
			creatorErr := creator.cmd.Wait()
			loser.expect(t, 'Q')
			loser.expect(t, 0)
			loserErr := loser.cmd.Wait()
			enrollmentBothResults(t, f, creator, loser, creatorErr, loserErr)
			t.Logf("GREEN: L -> Q with qualified=false; both peers share issuer identity: %s", loser.out.Bytes())
		})
	}
	t.Run("abandoned_receipt_after_owner_death", func(t *testing.T) {
		cliartifact.ParallelProcess(t)
		f := newEnrollmentFixtureExplicit(t)
		authority := filepath.Join(t.TempDir(), "authority")
		f.setenv(runtimepath.AuthorityEnv, authority)
		path := filepath.Join(f.root, ".weft", "daemon.db")
		if err := admissionstore.New(path).Initialize(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		owner := startEnrollmentBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALOwnerPending, Role: enrollmenttest.WALCreator})
		owner.expect(t, 'P')
		if err := owner.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = owner.cmd.Wait()
		before := enrollmentLogicalSnapshot(t, path)
		out, diag, err := f.invoke(t)
		enrollmentKind(t, out, diag, err, "adhoc_enrollment_recovery_required")
		if !bytes.Contains(diag, []byte("ENROLLING")) {
			t.Fatal("abandoned receipt lost state")
		}
		if after := enrollmentLogicalSnapshot(t, path); !reflect.DeepEqual(before, after) {
			t.Fatal("abandoned receipt was changed")
		}
		if _, err = os.Lstat(authority); !os.IsNotExist(err) {
			t.Fatal("abandoned enrollment created authority material", err)
		}
	})

}

type namespaceCauseNode struct {
	Type      string
	Code      int
	Truncated bool
	Children  []namespaceCauseNode
}

func namespaceCause(t *testing.T, raw []byte) namespaceCauseNode {
	t.Helper()
	_, rest, ok := bytes.Cut(raw, []byte("typed-cause: "))
	if !ok {
		t.Fatalf("missing typed cause: %s", raw)
	}
	line, _, _ := bytes.Cut(rest, []byte{'\n'})
	var node namespaceCauseNode
	if err := json.Unmarshal(line, &node); err != nil {
		t.Fatalf("invalid typed cause: %v %s", err, raw)
	}
	var check func(namespaceCauseNode)
	check = func(n namespaceCauseNode) {
		if n.Truncated {
			t.Fatal("truncated namespace cause")
		}
		for _, child := range n.Children {
			check(child)
		}
	}
	check(node)
	return node
}

func namespaceProbeBusy(n namespaceCauseNode) bool {
	if n.Type == "*admissionstore.adhocBootstrapProbeError" && len(n.Children) == 1 && n.Children[0].Type == "*sqlite.Error" && n.Children[0].Code == 5 {
		return true
	}
	for _, child := range n.Children {
		if namespaceProbeBusy(child) {
			return true
		}
	}
	return false
}

func namespaceHasCause(n namespaceCauseNode, kind string) bool {
	if n.Type == kind {
		return true
	}
	for _, child := range n.Children {
		if namespaceHasCause(child, kind) {
			return true
		}
	}
	return false
}

func requireNamespaceExitOne(t *testing.T, err error) {
	t.Helper()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("expected command exit 1, not success/watchdog kill: %v", err)
	}
}
