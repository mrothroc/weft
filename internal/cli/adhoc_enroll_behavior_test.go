//go:build unix

package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocEnrollErrorKinds(t *testing.T) {
	f := newEnrollmentFixture(t)
	out, diag, e := f.invoke(t, "--rotate")
	enrollmentKind(t, out, diag, e, "adhoc_enrollment_missing")
	if _, e = os.Stat(filepath.Join(f.root, ".weft")); !os.IsNotExist(e) {
		t.Fatal("missing rotation created journal")
	}
	t.Run("maintenance-runtime", testAdhocEnrollMaintenanceRuntimeFailure)
}

func TestAdhocEnrollRotateTwice(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newEnrollmentFixtureExplicit(t, base)
	first := f.enroll(t)
	second := f.enroll(t, "--rotate")
	third := f.enroll(t, "--rotate")
	if first.IssuerID != second.IssuerID || first.IssuerID != third.IssuerID || first.IssuerEpoch == second.IssuerEpoch || second.IssuerEpoch == third.IssuerEpoch || first.IssuerEpoch == third.IssuerEpoch {
		t.Fatal("two successful rotates must be two new epochs with one issuer")
	}
	if f.enroll(t) != third {
		t.Fatal("plain repeat did not retain latest rotation")
	}
	cfg := enrollmentConfig(t, f.root, f.inputs)
	r, e := adhoclease.OpenExistingIssuer(t.Context(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	b, e := r.ReferenceBootstrapForKey(t.Context(), "fixture-provider", "")
	if e != nil {
		t.Fatal(e)
	}
	for _, key := range b.Keys {
		if key.IssuerEpoch != third.IssuerEpoch || key.HistoryOnly {
			t.Fatal("export owner did not select latest epoch")
		}
	}
}

func TestAdhocEnrollPartialRefuses(t *testing.T) {
	base := captureFixtureInputs()
	cliartifact.ParallelProcessParent(t)
	base = enrollmentInputsWithDriver(t, base)
	for _, part := range []string{"witness", "key", "lock", "anchor", "corrupt_witness", "unknown_schema", "current_key_id"} {
		t.Run(part, func(t *testing.T) {
			cliartifact.ParallelProcess(t)
			f := newEnrollmentFixtureExplicit(t, base)
			cfg := f.seed(t)
			switch part {
			case "witness", "key", "lock", "anchor":
				name := map[string]string{"witness": "witness.json", "lock": "continuity.lock", "anchor": "continuity.lock.anchor"}[part]
				if part == "key" {
					matches, e := filepath.Glob(filepath.Join(cfg.IssuerDirectory, "*.key"))
					if e != nil || len(matches) != 1 {
						t.Fatal("key fixture")
					}
					name = filepath.Base(matches[0])
				}
				if e := os.Remove(filepath.Join(cfg.IssuerDirectory, name)); e != nil {
					t.Fatal(e)
				}
			case "corrupt_witness":
				if e := os.WriteFile(filepath.Join(cfg.IssuerDirectory, "witness.json"), []byte("corrupt"), 0600); e != nil {
					t.Fatal(e)
				}
			default:
				db, e := sql.Open("sqlite", cfg.Path)
				if e != nil {
					t.Fatal(e)
				}
				q := `UPDATE _dispatch_admission_meta SET value='unknown' WHERE key='schema_version'`
				if part == "current_key_id" {
					q = `UPDATE adhoc_issuer_epochs SET key_id='incorrect' WHERE current=1`
				}
				_, e = db.Exec(q)
				ce := db.Close()
				if e != nil || ce != nil {
					t.Fatalf("corruption setup: %v %v", e, ce)
				}
			}
			before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
			for _, args := range [][]string{nil, {"--rotate"}} {
				out, diag, e := f.invoke(t, args...)
				if e == nil || len(out) != 0 {
					t.Fatalf("partial root was accepted: %s %s", out, diag)
				}
				var envelope map[string]any
				if json.Unmarshal(diag, &envelope) != nil || !bytes.Contains(diag, []byte(`"error_kind"`)) {
					t.Fatalf("untyped partial refusal: %s", diag)
				}
				if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
					t.Fatal("partial refusal repaired or mutated state")
				}
			}
		})
	}
}

func TestAdhocEnrollOverlapRefusal(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	for _, location := range []string{"source", "runtime", "alias"} {
		t.Run(location, func(t *testing.T) {
			f := newB1EnrollmentFixture(t, base)
			parent := f.root
			if location == "runtime" {
				parent = f.inputs.Getenv(runtimepath.Env)
			}
			directory, e := os.OpenRoot(parent)
			if e != nil {
				t.Fatal(e)
			}
			mkdirErr := directory.Mkdir("authority", 0700)
			closeErr := directory.Close()
			if mkdirErr != nil || closeErr != nil {
				t.Fatalf("create overlap fixture: mkdir=%v close=%v", mkdirErr, closeErr)
			}
			target := filepath.Join(parent, "authority")
			if location == "alias" {
				alias := filepath.Join(t.TempDir(), "alias")
				if e := os.Symlink(target, alias); e != nil {
					t.Fatal(e)
				}
				target = alias
			}
			f.setenv(runtimepath.AuthorityEnv, target)
			out, diag, e := f.invoke(t)
			enrollmentKind(t, out, diag, e, "adhoc_reference_bootstrap_required")
			entries, e := os.ReadDir(target)
			if e != nil || len(entries) != 0 {
				t.Fatal("overlap refusal allocated per-issuer state")
			}
		})
	}
}

func TestAdhocEnrollConcurrent(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	t.Run("simultaneous", func(t *testing.T) {
		f := newB1EnrollmentFixture(t, base)
		changes := map[string][]byte{}
		enrollmentFailureTraceOverlay(t, changes)
		recorderEnv, mergeRecorder := enrollmentNaturalRecorder(t, changes, f.root, f.inputs)
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", buildB1EnrollmentOverlay(t, f.inputs, changes))
		start := make(chan struct{})
		results := make(chan enrollmentConcurrentResult, 2)
		paths := []string{filepath.Join(t.TempDir(), "first.cause"), filepath.Join(t.TempDir(), "second.cause")}
		for i := 0; i < 2; i++ {
			go func() {
				<-start
				cmd := enrollmentChildExplicit(t, f.inputs, "enroll-cli", "adhoc", "enroll", "--root", f.root, "--json")
				cmd.Env = append(cmd.Env, "GO_WEFT_ENROLL_CAUSE_TRACE="+paths[i])
				cmd.Env = append(cmd.Env, recorderEnv(i)...)
				var out, diag bytes.Buffer
				cmd.Stdout = &out
				cmd.Stderr = &diag
				err := cmd.Run()
				cause, _ := os.ReadFile(paths[i])
				results <- enrollmentConcurrentResult{out: out.Bytes(), diag: diag.Bytes(), cause: cause, err: err}
			}()
		}
		close(start)
		var all []enrollmentConcurrentResult
		var diagnostics []string
		for i := 0; i < 2; i++ {
			r := <-results
			all = append(all, r)
			diagnostics = append(diagnostics, fmt.Sprintf("process %d: err=%v stdout=%q stderr=%q cause=%q", i+1, r.err, r.out, r.diag, r.cause))
		}
		mergeRecorder()
		winner, err := checkConcurrentEnrollmentOutcome(all)
		if err != nil {
			t.Fatalf("both concurrent enrollments must succeed with a shared identity: %v\n%s", err, strings.Join(diagnostics, "\n"))
		}
		if f.enroll(t) != winner {
			t.Fatal("subsequent enrollment did not retain issuer identity")
		}
	})
}

func TestAdhocEnrollRotateLiveGrant(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	fixture := newIssuerProcessFixture(t, "normal", true, base)
	f := explicitEnrollmentFixture{root: fixture.root, inputs: fixture.inputs}
	first := f.enroll(t)
	before := enrollmentFiles(t, fixture.cfg.IssuerDirectory)
	out, diag, e := f.invoke(t, "--rotate")
	enrollmentKind(t, out, diag, e, "adhoc_reference_recovery_required")
	if first != f.enroll(t) {
		t.Fatal("busy rotation retired the current epoch")
	}
	db, e := sql.Open("sqlite", "file:"+fixture.cfg.Path+"?mode=ro&_pragma=query_only(1)")
	if e != nil {
		t.Fatal(e)
	}
	var drain int
	e = db.QueryRow(`SELECT draining FROM adhoc_issuer_epochs WHERE current=1`).Scan(&drain)
	ce := db.Close()
	if e != nil || ce != nil || drain != 1 {
		t.Fatalf("busy rotation did not durably retain drain: %d %v %v", drain, e, ce)
	}
	after := enrollmentFiles(t, fixture.cfg.IssuerDirectory)
	var keysBefore, keysAfter int
	for p := range before {
		if strings.HasSuffix(p, ".key") {
			keysBefore++
		}
	}
	for p := range after {
		if strings.HasSuffix(p, ".key") {
			keysAfter++
		}
	}
	if keysBefore != keysAfter {
		t.Fatal("busy rotation generated a successor key")
	}
	s, e := adhoclease.Open(t.Context(), fixture.cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if e = s.RotateReferenceIssuer(t.Context()); e == nil {
		t.Fatal("live grant became retireable after reopen")
	}
}

func TestAdhocEnrollSupportedMarker(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newEnrollmentFixtureExplicit(t, base)
	cfg := f.seed(t)
	db, err := sql.Open("sqlite", cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE _dispatch_admission_meta SET value='2' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
	f.enroll(t)
	if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
		t.Fatal("verified supported predecessor enrollment was migrated")
	}
}

func TestAdhocEnrollDBSelector(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	for _, environment := range []bool{false, true} {
		t.Run(fmt.Sprint(environment), func(t *testing.T) {
			f := newB1EnrollmentFixture(t, base)
			var args []string
			if environment {
				f.setenv("WEFT_DB", filepath.Join(t.TempDir(), "other.db"))
			} else {
				args = []string{"--db", filepath.Join(t.TempDir(), "other.db")}
			}
			out, diag, err := f.invoke(t, args...)
			enrollmentKind(t, out, diag, err, "adhoc_enrollment_invalid_argument")
			if _, err = os.Lstat(filepath.Join(f.root, ".weft")); !os.IsNotExist(err) {
				t.Fatal("provider DB selector initialized host journal")
			}
		})
	}
}

func TestAdhocEnrollDefaultOverlap(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newB1EnrollmentFixture(t, base)
	f.setenv("HOME", f.root)
	f.setenv(runtimepath.AuthorityEnv, "")
	out, diag, err := f.invoke(t)
	enrollmentKind(t, out, diag, err, "adhoc_reference_bootstrap_required")
	if _, err = os.Lstat(filepath.Join(f.root, ".weft")); !os.IsNotExist(err) {
		t.Fatal("default overlap allocated source state")
	}
	independent := t.TempDir()
	if err = os.Chmod(independent, 0700); err != nil {
		t.Fatal(err)
	}
	f.setenv(runtimepath.AuthorityEnv, independent)
	f.enroll(t)
}

func TestAdhocEnrollAlias(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newEnrollmentFixtureExplicit(t, base)
	cfg := f.seed(t)
	want := f.enroll(t)
	before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
	alias := filepath.Join(t.TempDir(), "source-alias")
	if err := os.Symlink(f.root, alias); err != nil {
		t.Fatal(err)
	}
	out, diag, err := (explicitEnrollmentFixture{root: alias, inputs: f.inputs}).invoke(t)
	if err != nil {
		t.Fatalf("physical alias: %v %s", err, diag)
	}
	var got enrollmentResult
	if err = json.Unmarshal(out, &got); err != nil || got != want {
		t.Fatal("physical alias changed issuer or source root")
	}
	if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
		t.Fatal("alias reenrollment churned authority")
	}
}
