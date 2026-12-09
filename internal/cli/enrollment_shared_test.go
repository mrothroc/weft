//go:build unix

package cli

import (
	"os/exec"
	"testing"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

type explicitEnrollmentFixture struct {
	root   string
	inputs fixtureInputs
}

func (f explicitEnrollmentFixture) shared() enrollmenttest.Fixture {
	return enrollmenttest.Fixture{Root: f.root, Inputs: enrollmenttest.Inputs{Inputs: f.inputs.Inputs}}
}
func newEnrollmentFixtureExplicit(t *testing.T, base ...fixtureInputs) explicitEnrollmentFixture {
	t.Helper()
	inputs := make([]enrollmenttest.Inputs, len(base))
	for i, v := range base {
		inputs[i] = enrollmenttest.Inputs{Inputs: v.Inputs}
	}
	f := enrollmenttest.NewFixture(t, inputs...)
	return explicitEnrollmentFixture{root: f.Root, inputs: fixtureInputs{f.Inputs.Inputs}}
}

func enrollmentInputsWithDriver(t *testing.T, base fixtureInputs) fixtureInputs {
	t.Helper()
	if base.Getenv("GO_WEFT_ENROLL_TEST_BINARY") != "" {
		return base
	}
	// Resolve the shared default once. Each child still verifies the executable.
	driver := cliartifact.RequiredCLIExecutable(t)
	return fixtureEnvironment(base, "GO_WEFT_ENROLL_TEST_BINARY", driver)
}
func (f *explicitEnrollmentFixture) setenv(k, v string) {
	f.inputs = fixtureEnvironment(f.inputs, k, v)
}
func (f explicitEnrollmentFixture) seed(t *testing.T) adhoclease.Config {
	t.Helper()
	return f.shared().Seed(t, admissionstore.New)
}
func (f explicitEnrollmentFixture) invoke(t *testing.T, args ...string) ([]byte, []byte, error) {
	t.Helper()
	return f.shared().Invoke(t, args...)
}
func enrollmentChildExplicit(t *testing.T, i fixtureInputs, marker string, args ...string) *exec.Cmd {
	t.Helper()
	return enrollmenttest.Child(t, enrollmenttest.Inputs{Inputs: i.Inputs}, marker, args...)
}
func enrollmentResultFromOutput(t *testing.T, root string, out, diag []byte, e error) enrollmentResult {
	t.Helper()
	return enrollmenttest.ResultFromOutput(t, root, out, diag, e)
}

type enrollmentResult = enrollmenttest.Result

func enrollmentKind(t *testing.T, out, diag []byte, err error, kind string) {
	t.Helper()
	enrollmenttest.RequireKind(t, out, diag, err, kind)
}
func buildEnrollmentOverlay(t *testing.T, c map[string][]byte) string {
	t.Helper()
	return enrollmenttest.BuildOverlay(t, c)
}
func enrollmentOverlayBase(t *testing.T) map[string]string {
	t.Helper()
	return enrollmenttest.OverlayBase(t)
}
func checkConcurrentEnrollmentOutcome(results []enrollmentConcurrentResult) (enrollmentResult, error) {
	shared := make([]enrollmenttest.ConcurrentResult, len(results))
	for i, r := range results {
		shared[i] = enrollmenttest.ConcurrentResult{Out: r.out, Diag: r.diag, Cause: r.cause, Err: r.err}
	}
	return enrollmenttest.CheckConcurrentOutcome(shared)
}

type enrollmentConcurrentCause = enrollmenttest.ConcurrentCause

func enrollmentFailureTraceOverlay(t *testing.T, c map[string][]byte) {
	t.Helper()
	enrollmenttest.FailureTraceOverlay(t, c)
}

func (f explicitEnrollmentFixture) enroll(t *testing.T, args ...string) enrollmentResult {
	t.Helper()
	return f.shared().Enroll(t, args...)
}
