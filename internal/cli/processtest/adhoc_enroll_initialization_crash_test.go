//go:build unix

package processtest

import (
	"database/sql"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocEnrollInitializationCrashMatrix(t *testing.T) {
	cliartifact.ParallelProcess(t)
	binary := buildEnrollmentOverlay(t)
	for _, stage := range []enrollmenttest.InitializationStage{enrollmenttest.JournalCreated, enrollmenttest.IdentityUncommitted, enrollmenttest.IdentityCommitted, enrollmenttest.DirectoryAllocated} {
		t.Run(string(stage), func(t *testing.T) {
			f := newEnrollmentFixtureExplicit(t)
			f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
			fault := enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.InitializeCrash, Initialization: stage}
			out, diag, err := f.invokeFault(t, fault)
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 77 || len(out) != 0 {
				t.Fatalf("initialization boundary not reached before publication: %v %s", err, diag)
			}
			if stage == enrollmenttest.DirectoryAllocated {
				assertEnrollmentDirectoryAllocatedBeforeLockExplicit(t, f.inputs)
			}
			path := filepath.Join(f.root, ".weft", "daemon.db")
			if stage == enrollmenttest.JournalCreated || stage == enrollmenttest.IdentityUncommitted {
				first := f.enrollFault(t, enrollmenttest.OrdinaryFault{})
				if first != f.enrollFault(t, enrollmenttest.OrdinaryFault{}) {
					t.Fatal("healed abandoned journal changed issuer identity")
				}
				return
			}
			if stage == enrollmenttest.IdentityCommitted {
				db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=query_only(1)")
				if err != nil {
					t.Fatal(err)
				}
				var identity string
				err = db.QueryRow(`SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&identity)
				closeErr := db.Close()
				if err != nil || closeErr != nil {
					t.Fatalf("committed identity: %v %v", err, closeErr)
				}
				if f.enrollFault(t, enrollmenttest.OrdinaryFault{}).IssuerID != identity {
					t.Fatal("eligible never-enrolled journal identity was reset")
				}
				return
			}
			before := enrollmentFiles(t, path, f.inputs.Getenv(runtimepath.AuthorityEnv))
			for _, args := range [][]string{nil, {"--rotate"}} {
				out, diag, err := f.invokeFault(t, enrollmenttest.OrdinaryFault{}, args...)
				enrollmentKind(t, out, diag, err, "adhoc_enrollment_recovery_required")
				if !reflect.DeepEqual(before, enrollmentFiles(t, path, f.inputs.Getenv(runtimepath.AuthorityEnv))) {
					t.Fatal("initialization crash was repaired or reset")
				}
			}
		})
	}
}
