//go:build unix

package processtest

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

func TestAdhocEnrollCrashMatrices(t *testing.T) {
	cliartifact.ParallelProcess(t)
	binary := buildEnrollmentOverlay(t)
	for _, rotate := range []bool{false, true} {
		for _, stage := range []enrollmenttest.DurabilityStage{enrollmenttest.Enrolling, enrollmenttest.BeforeGenesis, enrollmenttest.Prepared, enrollmenttest.DatabaseCommit, enrollmenttest.Finalized} {
			if rotate && (stage == enrollmenttest.Enrolling || stage == enrollmenttest.BeforeGenesis) {
				continue
			}
			if !rotate && stage == enrollmenttest.Prepared {
				continue
			}
			name := "enroll/" + string(stage)
			if rotate {
				name = "rotate/" + string(stage)
			}
			t.Run(name, func(t *testing.T) {
				f := newEnrollmentFixtureExplicit(t)
				if rotate {
					f.seed(t)
				}
				f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
				occurrence := enrollmenttest.First
				if rotate {
					occurrence = enrollmenttest.Second
				}
				trace := filepath.Join(t.TempDir(), "occurrence")
				fault := enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.ContinuityCrash, Durability: stage, Occurrence: occurrence, Path: trace}
				var args []string
				if rotate {
					args = []string{"--rotate"}
				}
				_, diag, e := f.invokeFault(t, fault, args...)
				exit, ok := e.(*exec.ExitError)
				if !ok || exit.ExitCode() != 77 {
					t.Fatalf("did not reach durability boundary %s: %v %s", stage, e, diag)
				}
				if raw, err := os.ReadFile(trace); err != nil || string(raw) != fmt.Sprintf("%s:%d", stage, occurrence) {
					t.Fatalf("durability occurrence for %s: %q %v", stage, raw, err)
				}
				cfg := enrollmentConfigExplicit(t, f.inputs, f.root)
				before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
				if stage == enrollmenttest.Finalized {
					f.enrollFault(t, enrollmenttest.OrdinaryFault{})
				} else {
					out, diag, e := f.invokeFault(t, enrollmenttest.OrdinaryFault{})
					if e == nil || len(out) != 0 || !bytes.Contains(diag, []byte(`"error_kind"`)) {
						t.Fatalf("unfinished state accepted or untyped: %v %s %s", e, out, diag)
					}
				}
				if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
					t.Fatal("post-crash repeat changed retained state")
				}
			})
		}
	}
}

func TestAdhocEnrollKeyCrashMatrix(t *testing.T) {
	cliartifact.ParallelProcess(t)
	binary := buildEnrollmentOverlay(t)
	for _, rotate := range []bool{false, true} {
		for _, stage := range []enrollmenttest.KeyStage{enrollmenttest.KeySync, enrollmenttest.DirectorySync} {
			name := "enroll/" + string(stage)
			if rotate {
				name = "rotate/" + string(stage)
			}
			t.Run(name, func(t *testing.T) {
				f := newEnrollmentFixtureExplicit(t)
				var first enrollmentResult
				if rotate {
					first = f.enrollFault(t, enrollmenttest.OrdinaryFault{})
				}
				f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
				fault := enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.KeyCrash, Key: stage}
				var args []string
				if rotate {
					args = []string{"--rotate"}
				}
				_, diag, err := f.invokeFault(t, fault, args...)
				exit, ok := err.(*exec.ExitError)
				if !ok || exit.ExitCode() != 77 {
					t.Fatalf("key durability boundary not reached: %v %s", err, diag)
				}
				cfg := enrollmentConfigExplicit(t, f.inputs, f.root)
				before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
				if rotate {
					if f.enrollFault(t, enrollmenttest.OrdinaryFault{}) != first {
						t.Fatal("orphan key was adopted as current epoch")
					}
					keys, err := filepath.Glob(filepath.Join(cfg.IssuerDirectory, "*.key"))
					if err != nil || len(keys) != 2 {
						t.Fatal("rotation orphan was lost or extra key minted")
					}
				} else {
					out, diag, err := f.invokeFault(t, enrollmenttest.OrdinaryFault{})
					enrollmentKind(t, out, diag, err, "adhoc_enrollment_recovery_required")
				}
				if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
					t.Fatal("key-crash inspection repaired or pruned authority")
				}
			})
		}
	}
}
