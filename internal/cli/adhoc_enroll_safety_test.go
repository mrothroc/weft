//go:build darwin || linux

package cli

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/adhoclegacy"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocEnrollThenLazyDispatchKeepsIssuer(t *testing.T) {
	for _, firstDispatch := range []bool{false, true} {
		t.Run(fmt.Sprint(firstDispatch), func(t *testing.T) {
			f := newEnrollmentFixture(t)
			root, engine, _, a, deps := cliWorkflowFixture(t)
			f.root = root
			run := func() {
				out, err := dispatch.NewService(dispatch.Deps{ProjectRoot: root, Adhoc: a, ProcessResolver: deps.ProcessResolver}).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "fixture work", Executor: "fixture"}})
				if err != nil || out.Result == nil {
					t.Fatalf("actual taskless dispatch: %v", err)
				}
			}
			if firstDispatch {
				run()
			}
			first := f.enroll(t)
			cfg := enrollmentConfig(t, f.root)
			before := enrollmentFiles(t, cfg.IssuerDirectory)
			if !firstDispatch {
				run()
			}
			if engine.calls == 0 {
				t.Fatal("taskless dispatch never reached controlled engine")
			}
			if first != f.enroll(t) {
				t.Fatal("lazy dispatch replaced issuer")
			}
			after := enrollmentFiles(t, cfg.IssuerDirectory)
			for path, state := range before {
				if filepath.Ext(path) == ".key" || strings.Contains(filepath.Base(path), "continuity.lock") {
					if !reflect.DeepEqual(state, after[path]) {
						t.Fatal("dispatch changed retained key/lock identity")
					}
				}
			}
		})
	}
}

func TestAdhocEnrollRestoredJournalRefuses(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newEnrollmentFixtureExplicit(t, base)
	f.seed(t)
	cfg := enrollmentConfig(t, f.root, f.inputs)
	old, e := os.ReadFile(cfg.Path)
	if e != nil {
		t.Fatal(e)
	}
	f.enroll(t, "--rotate")
	// Materialize the new committed WAL before replacing the main file with the
	// older image. Otherwise the newer WAL would still be the logical database.
	db, e := sql.Open("sqlite", cfg.Path)
	if e != nil {
		t.Fatal(e)
	}
	var busy, frames, checkpointed int
	e = db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &checkpointed)
	closeErr := db.Close()
	if e != nil || closeErr != nil || busy != 0 {
		t.Fatalf("rollback fixture checkpoint: %v %v busy=%d", e, closeErr, busy)
	}
	if e = writeIssuerFixtureFile(cfg.Path, old, 0600); e != nil {
		t.Fatal(e)
	}
	before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
	for _, args := range [][]string{nil, {"--rotate"}} {
		out, diag, e := f.invoke(t, args...)
		enrollmentKind(t, out, diag, e, "adhoc_reference_journal_rollback")
		if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
			t.Fatal("rollback refusal reset trust")
		}
	}
}

func TestAdhocEnrollPreEnrollmentClone(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newB1EnrollmentFixture(t, base)
	path := filepath.Join(f.root, ".weft", "daemon.db")
	if e := admissionstore.New(path).Initialize(t.Context()); e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	clone := explicitEnrollmentFixture{root: t.TempDir(), inputs: f.inputs}
	if e = os.Mkdir(filepath.Join(clone.root, ".weft"), 0700); e != nil {
		t.Fatal(e)
	}
	if e = writeIssuerFixtureFile(filepath.Join(clone.root, ".weft", "daemon.db"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	out, diag, e := clone.invoke(t)
	enrollmentKind(t, out, diag, e, "adhoc_reference_journal_rollback")
	entries, e := os.ReadDir(f.inputs.Getenv(runtimepath.AuthorityEnv))
	if e != nil || len(entries) != 0 {
		t.Fatal("clone allocated external state before provenance refusal")
	}
	f.enroll(t)
}

func TestAdhocEnrollLegacy(t *testing.T) {
	base := captureFixtureInputs()
	cliartifact.ParallelProcessParent(t)
	base = enrollmentInputsWithDriver(t, base)
	for _, block := range []string{"none", "grant", "binding", "pending", "uncertain", "process"} {
		t.Run(block, func(t *testing.T) {
			cliartifact.ParallelProcess(t)
			f := newB1EnrollmentFixture(t, base)
			path := filepath.Join(f.root, ".weft", "daemon.db")
			if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
				t.Fatal(e)
			}
			adhoclegacy.CreateJournal(t, path)
			if block != "none" {
				db, e := sql.Open("sqlite", path)
				if e != nil {
					t.Fatal(e)
				}
				q := map[string]string{"grant": `UPDATE adhoc_grants SET state='active'`, "binding": `UPDATE adhoc_task_bindings SET phase='held'`, "pending": `UPDATE adhoc_operations SET state='pending'`, "uncertain": `UPDATE adhoc_operations SET state='uncertain'`, "process": `UPDATE adhoc_execution_drains SET phase='unknown'`}[block]
				_, e = db.Exec(q)
				ce := db.Close()
				if e != nil || ce != nil {
					t.Fatalf("legacy fixture: %v %v", e, ce)
				}
				out, diag, e := f.invoke(t)
				enrollmentKind(t, out, diag, e, "adhoc_reference_legacy_recovery_required")
				return
			}
			got := f.enroll(t)
			if got.IssuerID != "legacy-authority" {
				t.Fatal("legacy identity replaced")
			}
			if f.enroll(t) != got {
				t.Fatal("legacy reenrolled")
			}
		})
	}
}

func TestAdhocEnrollRuntimeIsolation(t *testing.T) {
	TestAdhocEnrollFixtureIsolationControl(t)
	base := captureFixtureInputs()
	t.Parallel()
	f := newB1EnrollmentFixture(t, base)
	for _, path := range []string{f.root, f.inputs.Getenv("HOME"), f.inputs.Getenv(runtimepath.Env), f.inputs.Getenv(runtimepath.AuthorityEnv)} {
		temporary, e := filepath.EvalSymlinks(os.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		relative, e := filepath.Rel(temporary, path)
		if e != nil || !filepath.IsLocal(relative) || relative == "." {
			t.Fatal("fixture escaped temporary namespace")
		}
	}
	f.enroll(t)
	f.enroll(t)
	f.enroll(t, "--rotate")
}
