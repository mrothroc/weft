//go:build unix

package processtest

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

// An ENROLLING observation must not expose a half-published continuity pair.
// All barriers observe actual operations; no error or liveness is substituted.
func TestAdhocEnrollContinuityPublicationOwnerWait(t *testing.T) {
	binary := buildEnrollmentWALOverlay(t)
	t.Run("converges", func(t *testing.T) { testPublicationConverges(t, binary) })
	t.Run("base_continuity_entry", func(t *testing.T) {
		f, cfg := pendingWALProofFixture(t, binary, false)
		probe := enrollmenttest.StartBarrier(t, f,
			enrollmenttest.WALFault{Protocol: enrollmenttest.WALPublication, Mode: enrollmenttest.WALContinuityPublication, Role: enrollmenttest.WALLoser},
			"enrollment-wal-proof", "continuity", cfg.IssuerDirectory)
		expectWALProof(t, probe, 'C')
	})
	t.Run("base_pending_refusal", func(t *testing.T) {
		f, cfg := pendingWALProofFixture(t, binary, true)
		probe := enrollmenttest.StartBarrier(t, f,
			enrollmenttest.WALFault{Protocol: enrollmenttest.WALPublication, Mode: enrollmenttest.WALContinuityPublication, Role: enrollmenttest.WALLoser},
			"enrollment-wal-proof", "pending", cfg.Path)
		// E identifies the actual committed receipt. The failed owner open
		// then returns that typed ENROLLING observation without kernel wait.
		probe.Expect(t, 'E')
		expectWALProof(t, probe, 'R')
	})
}

func expectWALProof(t *testing.T, probe *enrollmenttest.BarrierChild, event byte) {
	t.Helper()
	probe.Expect(t, event)
	probe.Expect(t, 0)
	if err := probe.Cmd.Wait(); err != nil {
		t.Fatalf("WAL proof %q: %v stdout=%q stderr=%q", event, err, probe.Out.Bytes(), probe.Diag.Bytes())
	}
}

func pendingWALProofFixture(t *testing.T, binary string, breakOwner bool) (enrollmenttest.Fixture, adhoclease.Config) {
	t.Helper()
	f := enrollmenttest.NewFixture(t)
	path := filepath.Join(f.Root, ".weft", "daemon.db")
	if err := admissionstore.New(path).Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	cfg := enrollmenttest.Config(t, f.Inputs, f.Root, admissionstore.New)
	f.Setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
	owner := enrollmenttest.StartBarrier(t, f,
		enrollmenttest.WALFault{Protocol: enrollmenttest.WALPublication, Mode: enrollmenttest.WALContinuityPublication, Role: enrollmenttest.WALCreator})
	owner.Expect(t, 'P')
	// Leave the real committed receipt and half-published continuity pair.
	if err := owner.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := owner.Cmd.Wait(); err == nil {
		t.Fatal("paused publication creator unexpectedly succeeded")
	}
	if breakOwner {
		// Fail the actual descriptor-pair check before the native wait path.
		anchor := filepath.Join(filepath.Dir(path), enrollmentlock.Name(path)+".anchor")
		if err := os.Remove(anchor); err != nil {
			t.Fatal(err)
		}
	}
	return f, cfg
}

func testPublicationConverges(t *testing.T, binary string) {
	t.Helper()
	f := enrollmenttest.NewFixture(t)
	path := filepath.Join(f.Root, ".weft", "daemon.db")
	if err := admissionstore.New(path).Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	cfg := enrollmenttest.Config(t, f.Inputs, f.Root, admissionstore.New)
	f.Setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
	owner := enrollmenttest.StartBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALPublication, Mode: enrollmenttest.WALContinuityPublication, Role: enrollmenttest.WALCreator})
	owner.Expect(t, 'P')
	lock := filepath.Join(cfg.IssuerDirectory, "continuity.lock")
	if info, err := os.Lstat(lock); err != nil || !info.Mode().IsRegular() {
		t.Fatal("owner has not published the continuity file", err)
	}
	if _, err := os.Lstat(lock + ".anchor"); !os.IsNotExist(err) {
		t.Fatal("owner did not stop before anchor publication", err)
	}
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	if err != nil {
		t.Fatal(err)
	}
	var receipts, tables int
	err = db.QueryRow(`SELECT (SELECT count(*) FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'),(SELECT count(*) FROM sqlite_master WHERE name='adhoc_continuity')`).Scan(&receipts, &tables)
	closeErr := db.Close()
	if err != nil || closeErr != nil || receipts != 1 || tables != 0 {
		t.Fatalf("publication boundary receipt=%d continuity=%d query=%v close=%v", receipts, tables, err, closeErr)
	}
	t.Log("owner P: receipt committed; continuity.lock exists; anchor absent; no continuity table")
	contender := enrollmenttest.StartBarrier(t, f, enrollmenttest.WALFault{Protocol: enrollmenttest.WALPublication, Mode: enrollmenttest.WALContinuityPublication, Role: enrollmenttest.WALLoser})
	contender.Expect(t, 'E')
	stage := contender.Event(t)
	t.Logf("contender observed ENROLLING, then %c (L=owner wait, C=continuity entry, R=terminal pending refusal)", stage)
	var contenderErr error
	switch stage {
	case 'L':
	case 'C':
		contender.Expect(t, 'R')
		contenderErr = contender.Cmd.Wait()
	case 'R':
		contenderErr = contender.Cmd.Wait()
	default:
		t.Fatalf("unexpected publication stage %q", stage)
	}
	if stage != 'L' {
		t.Logf("terminal rollback cause chain=%v; cause=%s", enrollmentPublicationRollbackCause(contender.Cause()), contender.Cause())
		// The owner holds its lock across publication, so a converging
		// contender must wait for it; C and R both end in a refusal.
		owner.Resume(t)
		_ = owner.Cmd.Wait()
		t.Fatalf("publication contender did not wait for the owner: stage %q", stage)
	}
	owner.Resume(t)
	ownerErr := owner.Cmd.Wait()
	if stage == 'L' {
		contenderErr = contender.Cmd.Wait()
	}
	enrollmenttest.BothResults(t, f, owner, contender, ownerErr, contenderErr)
}

func enrollmentPublicationRollbackCause(trace []byte) bool {
	var Root enrollmenttest.ConcurrentCause
	for _, line := range bytes.Split(trace, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("typed-cause: ")) {
			if json.Unmarshal(bytes.TrimPrefix(line, []byte("typed-cause: ")), &Root) != nil {
				return false
			}
			break
		}
	}
	var contains func(enrollmenttest.ConcurrentCause, string, string) bool
	contains = func(n enrollmenttest.ConcurrentCause, typ, state string) bool {
		if n.Type == typ && (state == "" || n.State == state) {
			return true
		}
		for _, c := range n.Children {
			if contains(c, typ, state) {
				return true
			}
		}
		return false
	}
	var chain func(enrollmenttest.ConcurrentCause, []string) bool
	chain = func(n enrollmenttest.ConcurrentCause, types []string) bool {
		if len(types) == 0 {
			return n.Kind == "adhoc_reference_journal_rollback"
		}
		if n.Type != types[0] {
			return false
		}
		for _, c := range n.Children {
			if chain(c, types[1:]) {
				return true
			}
		}
		return false
	}
	var joined func(enrollmenttest.ConcurrentCause) bool
	joined = func(n enrollmenttest.ConcurrentCause) bool {
		if n.Joined && contains(n, "*adhoclease.issuerRecoveryStateError", "ENROLLING") {
			var visit func(enrollmenttest.ConcurrentCause) bool
			visit = func(c enrollmenttest.ConcurrentCause) bool {
				if chain(c, []string{"*adhoclease.continuityValidationError", "*adhoclease.storeFailureContext", "*errors.joinError", "*adhoclease.authorityRecoveryError"}) {
					return true
				}
				for _, child := range c.Children {
					if visit(child) {
						return true
					}
				}
				return false
			}
			if visit(n) {
				return true
			}
		}
		for _, c := range n.Children {
			if joined(c) {
				return true
			}
		}
		return false
	}
	return joined(Root)
}
