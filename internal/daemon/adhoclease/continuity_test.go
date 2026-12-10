package adhoclease

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/plugin/transport"
)

// TestContinuityValidationHasSingleOwner detects source references to native
// continuity locking/validation primitives outside the sole boundary, including
// aliases, method values and method expressions. It scans all platform files
// and initializers. It cannot detect reflection, dynamically constructed calls,
// code in other packages, or arbitrary new handwritten validation algorithms.
// Prevent the mistake at its single owner, and detect any bypass. See
// docs/architecture/mutation-proof-method.md. Closed primitive-internal edges
// are explicit; a whole file is never exempt.
func TestContinuityValidationHasSingleOwner(t *testing.T) {
	sources, err := continuityProductionSources()
	if err != nil {
		t.Fatal(err)
	}
	if problems := continuityOwnershipViolations(sources); len(problems) != 0 {
		t.Fatalf("continuity ownership violations:\n%s", strings.Join(problems, "\n"))
	}
}

func TestContinuityOwnershipGuardRejectsBypasses(t *testing.T) {
	for name, source := range map[string]string{
		"direct":            `package adhoclease; func leak(){lockContinuity(nil,"root")}`,
		"alias":             `package adhoclease; func leak(){raw:=lockContinuity;_ = raw}`,
		"method_value":      `package adhoclease; func leak(w *Continuity){raw:=w.recover;_ = raw}`,
		"method_expression": `package adhoclease; func leak(){raw:=(*Continuity).Check;_ = raw}`,
		"initializer":       `package adhoclease; var raw = lockExistingContinuity`,
		"validation":        `package adhoclease; func leak(){verifyCommittedIssuer(nil,nil,nil)}`,
		"windows":           `package adhoclease; func leak(){lockContinuity(nil,"root")}`,
		"raw_flock":         `package adhoclease; func leak(){unix.Flock(1,2)}`,
		"proof":             `package adhoclease; func leak(){_ = continuityScopeProof{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			filename := "leak.go"
			if name == "windows" {
				filename = "leak_windows.go"
			}
			sources := map[string][]byte{"continuity_validation.go": []byte(`package adhoclease; func withContinuityValidation(){}`), filename: []byte(source)}
			problems := continuityOwnershipViolations(sources)
			if len(problems) == 0 {
				t.Fatal("guard accepted bypass mutation")
			}
			if !strings.Contains(strings.Join(problems, "\n"), filename+":") {
				t.Fatalf("guard did not attribute bypass to source: %v", problems)
			}
		})
	}
	legal := map[string][]byte{"continuity_validation.go": []byte(`package adhoclease; func withContinuityValidation(){lockContinuity(nil,"root");verifyCommittedIssuer(nil,nil,nil)}`)}
	if problems := continuityOwnershipViolations(legal); len(problems) != 0 {
		t.Fatalf("guard rejected owner positive control: %v", problems)
	}
	// The owner's filename does not exempt a sibling declaration.
	legal["continuity_validation.go"] = []byte(`package adhoclease;func withContinuityValidation(){};func leak(){lockContinuity(nil,"root")}`)
	if len(continuityOwnershipViolations(legal)) == 0 {
		t.Fatal("guard exempted entire owner file")
	}
}

func TestContinuityOwnershipGuardMutation(t *testing.T) {
	sources, err := continuityProductionSources()
	if err != nil {
		t.Fatal(err)
	}
	// Mutate an in-memory copy of the real corpus: never write the checkout.
	sources["mutation_bypass.go"] = []byte(`package adhoclease; func injectedAcquisition(){lockContinuity(nil,"root")}`)
	problems := strings.Join(continuityOwnershipViolations(sources), "\n")
	if !strings.Contains(problems, "mutation_bypass.go:1:") || !strings.Contains(problems, "primitive reference outside continuity boundary: lockContinuity") {
		t.Fatalf("real-corpus direct-acquisition mutation escaped guard:\n%s", problems)
	}
}

func newContinuityFixture(t *testing.T) (*Continuity, *sql.DB, string) {
	t.Helper()
	root := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(root, "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err = db.Exec(`CREATE TABLE effects(id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	w, err := OpenContinuity(t.Context(), db, filepath.Join(root, "issuer"), "issuer", filepath.Join(root, "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	return w, db, root
}

func TestAdhocReferenceJournalRollbackCannotRetire(t *testing.T) {
	w, db, _ := newContinuityFixture(t)
	old, err := w.readDB(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Write(t.Context(), "issue", func(c *sql.Conn) error {
		_, e := c.ExecContext(t.Context(), `INSERT INTO effects VALUES('R')`)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	// Restore the old transactional image in place, leaving the external witness.
	if _, err = db.Exec(`DELETE FROM effects`); err != nil {
		t.Fatal(err)
	}
	if err = w.storeDB(t.Context(), db, old); err != nil {
		t.Fatal(err)
	}
	if err = w.Check(t.Context()); err == nil {
		t.Fatal("restored journal allowed hard retirement")
	}
	if err = w.Write(t.Context(), "fence", func(*sql.Conn) error { t.Error("rollback reached retirement mutation"); return nil }); err == nil {
		t.Fatal("fence ignored rollback")
	}
}

func TestAdhocReferencePreparedPreviousRecoveryNeedsNoDBWrite(t *testing.T) {
	w, db, _ := newContinuityFixture(t)
	previous, err := w.readDB(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	target, err := w.next(previous, "issue")
	if err != nil {
		t.Fatal(err)
	}
	if err = w.save(continuityRecord{Version: 1, State: "prepared", Head: previous, Target: &target}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`PRAGMA query_only=ON`); err != nil {
		t.Fatal(err)
	}
	if err = w.Check(t.Context()); err != nil {
		t.Fatalf("witness-only recovery required DB write: %v", err)
	}
	r, err := w.load()
	if err != nil {
		t.Fatal(err)
	}
	if r.State != "committed" || r.Head != previous || r.Target != nil {
		t.Fatal("did not restore exact committed previous head")
	}
}

func TestAdhocReferenceWitnessPermissionsFailClosed(t *testing.T) {
	w, _, _ := newContinuityFixture(t)
	if err := os.Chmod(w.directory, 0755); err != nil {
		t.Fatal(err)
	}
	if err := w.Check(t.Context()); err == nil {
		t.Fatal("permissive witness directory accepted")
	}
	if err := os.Chmod(w.directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(w.directory, "witness.json"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := w.Check(t.Context()); err == nil {
		t.Fatal("permissive witness file accepted")
	}
}

func TestAdhocReferenceWitnessFsyncMeasurement(t *testing.T) {
	w, _, _ := newContinuityFixture(t)
	start := time.Now()
	const count = 20
	for range count {
		if err := w.Write(context.Background(), "measurement", func(*sql.Conn) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("witness transitions=%d file_fsyncs=%d directory_fsyncs=%d total=%s mean=%s", count, 2*count, 2*count, time.Since(start), time.Since(start)/count)
}

func TestAdhocReferenceContinuityCheckpointCrashMatrix(t *testing.T) {
	for _, state := range []string{"prepared-previous", "prepared-target", "committed-target", "committed-rollback", "prepared-divergent"} {
		t.Run(state, func(t *testing.T) {
			w, db, _ := newContinuityFixture(t)
			previous, err := w.readDB(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			target, err := w.next(previous, "issue")
			if err != nil {
				t.Fatal(err)
			}
			record := continuityRecord{Version: 1, State: "prepared", Head: previous, Target: &target}
			if state == "committed-target" || state == "committed-rollback" {
				record = continuityRecord{Version: 1, State: "committed", Head: target}
			}
			if err = w.save(record); err != nil {
				t.Fatal(err)
			}
			expected := previous
			if state == "prepared-target" || state == "committed-target" {
				expected = target
			}
			if state == "prepared-divergent" {
				expected, err = w.next(previous, "other")
				if err != nil {
					t.Fatal(err)
				}
			}
			if err = w.storeDB(t.Context(), db, expected); err != nil {
				t.Fatal(err)
			}
			err = w.Check(t.Context())
			if state == "committed-rollback" || state == "prepared-divergent" {
				if err == nil {
					t.Fatal("accepted non-recoverable checkpoint")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			after, err := w.load()
			if err != nil {
				t.Fatal(err)
			}
			if after.State != "committed" || after.Head != expected || after.Target != nil {
				t.Fatal("recovery published the wrong committed head")
			}
			if err = w.Check(t.Context()); err != nil {
				t.Fatal("recovery was not idempotent", err)
			}
			next, err := w.next(expected, "issue")
			if err != nil {
				t.Fatal(err)
			}
			if next.Digest == target.Digest {
				t.Fatal("unpublished transition identity reused")
			}
		})
	}
}
func TestAdhocReferenceMissingWitnessAndCloneRefuse(t *testing.T) {
	for _, fault := range []string{"missing-witness", "anchor-mismatch", "attachment-clone", "symlink-directory", "permissive-lock", "symlink-witness"} {
		t.Run(fault, func(t *testing.T) {
			w, db, root := newContinuityFixture(t)
			switch fault {
			case "missing-witness":
				if err := os.Remove(filepath.Join(w.directory, "witness.json")); err != nil {
					t.Fatal(err)
				}
			case "anchor-mismatch":
				h, err := w.readDB(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				h.AnchorID = "changed"
				if err = w.storeDB(t.Context(), db, h); err != nil {
					t.Fatal(err)
				}
			case "attachment-clone":
				other := filepath.Join(root, "clone.db")
				if err := os.WriteFile(other, nil, 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := OpenContinuity(t.Context(), db, w.directory, "issuer", other); err == nil {
					t.Fatal("clone adopted original witness")
				}
				return
			case "symlink-directory":
				prior := w.directory + ".prior"
				if err := os.Rename(w.directory, prior); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(prior, w.directory); err != nil {
					t.Fatal(err)
				}
			case "symlink-witness":
				path := filepath.Join(w.directory, "witness.json")
				target := path + ".prior"
				if err := os.Rename(path, target); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			case "permissive-lock":
				if err := w.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(filepath.Join(w.directory, "continuity.lock"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Check(t.Context()); err == nil {
				t.Fatal("unsafe witness accepted")
			}
		})
	}
}

func TestAdhocReferenceIssueCrashBoundaries(t *testing.T) {
	for _, point := range []string{"witness_file_sync", "witness_directory_sync", "prepared", "database_commit", "finalized"} {
		t.Run(point, func(t *testing.T) {
			w, db, _ := newContinuityFixture(t)
			reached := false
			w.checkpoint = func(stage string) error {
				if stage == point {
					reached = true
					return errors.New("injected durable-boundary failure")
				}
				return nil
			}
			err := w.Write(t.Context(), "issue", func(c *sql.Conn) error {
				_, e := c.ExecContext(t.Context(), `INSERT INTO effects VALUES('issued')`)
				return e
			})
			if !reached || err == nil {
				t.Fatal("checkpoint failure permitted publication", point, err)
			}
			w.checkpoint = nil
			if err = w.Check(t.Context()); err != nil {
				t.Fatal("exact crash checkpoint did not recover", point, err)
			}
			var n int
			if err = db.QueryRow(`SELECT count(*) FROM effects`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			expected := 0
			if point == "database_commit" || point == "finalized" {
				expected = 1
			}
			if n != expected {
				t.Fatalf("%s effects=%d want=%d", point, n, expected)
			}
		})
	}
}

func TestAdhocReferenceLargeHistoryCheckpointDoesNotAggregate(t *testing.T) {
	w, db, _ := newContinuityFixture(t)
	if _, err := db.Exec(`CREATE TABLE adhoc_issued_references(request BLOB NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	// Valid individual public requests exceed the aggregate digest limit only in
	// combination; the full host/native test separately exercises real issuance.
	i := conformancetest.NewAdhocIssuer(t)
	scope := daemonproto.AdhocEffectScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", TaskRef: "subject", TaskLifetime: "lifetime", TaskGeneration: "1", SourceRoot: "/source"}
	var bytes int
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Error(err)
		}
	}()
	for n := 0; n < 66; n++ {
		op := i.Operation(scope, "progress", fmt.Sprintf("history-%d", n))
		op.Command = json.RawMessage(`{"message":"` + strings.Repeat("x", 1<<20) + `"}`)
		p := i.Sign(t, op)
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > transport.DefaultMaxFrameBytes {
			t.Fatal("individual history record exceeds transport limit")
		}
		bytes += len(raw)
		if _, err = tx.Exec(`INSERT INTO adhoc_issued_references(request) VALUES(?)`, raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if bytes <= 64<<20 {
		t.Fatal("large history fixture did not exceed public limit")
	}
	var files, dirs int
	w.checkpoint = func(stage string) error {
		switch stage {
		case "witness_file_sync":
			files++
		case "witness_directory_sync":
			dirs++
		}
		return nil
	}
	start := time.Now()
	if err := w.Write(t.Context(), "fence", func(*sql.Conn) error { return nil }); err != nil {
		t.Fatal("history aggregation blocked checkpoint", err)
	}
	raw, err := os.ReadFile(filepath.Join(w.directory, "witness.json"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := w.readDB(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	head, _ := json.Marshal(h)
	summary, _ := json.Marshal(h.Summary)
	if len(raw) > continuityRecordLimit || len(head) > continuityPreimageLimit || len(summary) > continuityPreimageLimit || files != 2 || dirs != 2 {
		t.Fatalf("unbounded witness work: file=%d head=%d summary=%d syncs=%d/%d", len(raw), len(head), len(summary), files, dirs)
	}
	t.Logf("retained request bytes=%d witness bytes=%d head=%d summary=%d file_syncs=%d dir_syncs=%d checkpoint=%s", bytes, len(raw), len(head), len(summary), files, dirs, time.Since(start))
}
