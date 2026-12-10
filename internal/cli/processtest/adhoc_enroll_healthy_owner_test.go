//go:build unix

package processtest

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

func TestAdhocEnrollHealthyBypassesOwnerInfrastructure(t *testing.T) {
	cliartifact.ParallelProcessParent(t)
	f := newEnrollmentFixtureExplicit(t)
	cfg := f.seed(t)
	f.setenv("GO_WEFT_ENROLL_TEST_BINARY", buildEnrollmentOverlay(t))
	fault := enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.HealthyOwner}
	first := f.enrollFault(t, fault)
	var err error
	for _, name := range []string{enrollmentlock.Name(cfg.Path), enrollmentlock.Name(cfg.Path) + ".anchor"} {
		if err = os.Remove(filepath.Join(filepath.Dir(cfg.Path), name)); err != nil {
			t.Fatal(err)
		}
	}
	before := enrollmenttest.LogicalSnapshot(t, cfg.Path)
	if second := f.enrollFault(t, fault); first != second {
		t.Fatal("healthy missing-pair identity changed")
	}
	for _, name := range []string{enrollmentlock.Name(cfg.Path), enrollmentlock.Name(cfg.Path) + ".anchor"} {
		if _, err = os.Lstat(filepath.Join(filepath.Dir(cfg.Path), name)); !os.IsNotExist(err) {
			t.Fatal("healthy root repaired owner pair", name, err)
		}
	}
	after := enrollmenttest.LogicalSnapshot(t, cfg.Path)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("healthy missing-pair inspection changed source")
	}
	for _, action := range []string{"provision", "acquire", "sync"} {
		t.Run(action, func(t *testing.T) {
			cliartifact.ParallelProcess(t)
			enrollmentProofPanic(t, f, fault, action, filepath.Join(t.TempDir(), "journal"),
				"healthy root reached owner infrastructure: "+action)
		})
	}
}

func enrollmentProofPanic(t *testing.T, f explicitEnrollmentFixture, fault enrollmenttest.OrdinaryFault, action, argument, want string) {
	t.Helper()
	child := f.faultChild(t, fault, "enrollment-proof-control", action, argument)
	// Child uses the ordinary driver entry and processes the proof suffix
	// before the normal command parser.
	out, err := child.CombinedOutput()
	if err == nil || !bytes.Contains(out, []byte("panic: "+want)) {
		t.Fatalf("%s proof did not panic at %q: %v %s", action, want, err, out)
	}
}
