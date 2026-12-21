//go:build unix

package enrolltest

import (
	"os/exec"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

type explicitEnrollmentFixture struct {
	root   string
	inputs fixtureInputs
}

func (f explicitEnrollmentFixture) shared() enrollmenttest.Fixture {
	return enrollmenttest.Fixture{Root: f.root, Inputs: f.inputs}
}
func newEnrollmentFixtureExplicit(t *testing.T, base ...fixtureInputs) explicitEnrollmentFixture {
	t.Helper()
	f := enrollmenttest.NewFixture(t, base...)
	return explicitEnrollmentFixture{root: f.Root, inputs: f.Inputs}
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
	return enrollmenttest.Child(t, i, marker, args...)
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

type fixtureInputs = enrollmenttest.Inputs

func captureFixtureInputs() fixtureInputs { return enrollmenttest.CaptureInputs() }
func fixtureEnvironment(i fixtureInputs, k, v string) fixtureInputs {
	return enrollmenttest.WithEnvironment(i, k, v)
}
