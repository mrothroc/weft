//go:build unix

package processtest

import (
	"bytes"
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

func (f explicitEnrollmentFixture) faultChild(t *testing.T, fault enrollmenttest.OrdinaryFault, marker string, args ...string) *exec.Cmd {
	t.Helper()
	return enrollmenttest.FaultChild(t, f.shared().Inputs, fault, marker, args...)
}

func (f explicitEnrollmentFixture) invokeFault(t *testing.T, fault enrollmenttest.OrdinaryFault, args ...string) ([]byte, []byte, error) {
	t.Helper()
	cmd := f.faultChild(t, fault, "enroll-cli", append([]string{"adhoc", "enroll", "--root", f.root, "--json"}, args...)...)
	var out, diag bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diag
	err := cmd.Run()
	return out.Bytes(), diag.Bytes(), err
}

func (f explicitEnrollmentFixture) enrollFault(t *testing.T, fault enrollmenttest.OrdinaryFault, args ...string) enrollmentResult {
	t.Helper()
	out, diag, err := f.invokeFault(t, fault, args...)
	return enrollmentResultFromOutput(t, f.root, out, diag, err)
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
func buildEnrollmentOverlay(t *testing.T) string {
	t.Helper()
	return enrollmenttest.OrdinaryBinary(t)
}
func checkConcurrentEnrollmentOutcome(results []enrollmentConcurrentResult) (enrollmentResult, error) {
	shared := make([]enrollmenttest.ConcurrentResult, len(results))
	for i, r := range results {
		shared[i] = enrollmenttest.ConcurrentResult{Out: r.out, Diag: r.diag, Cause: r.cause, Err: r.err}
	}
	return enrollmenttest.CheckConcurrentOutcome(shared)
}

type enrollmentConcurrentResult struct {
	out, diag, cause []byte
	err              error
}

func enrollmentConfigExplicit(t *testing.T, i fixtureInputs, root string) adhoclease.Config {
	t.Helper()
	return enrollmenttest.Config(t, enrollmenttest.Inputs{Inputs: i.Inputs}, root, admissionstore.New)
}
func (f explicitEnrollmentFixture) enroll(t *testing.T, args ...string) enrollmentResult {
	t.Helper()
	return f.shared().Enroll(t, args...)
}
func buildEnrollmentWALOverlay(t *testing.T) string {
	t.Helper()
	return enrollmenttest.BuildWALOverlay(t)
}

type enrollmentBuffer struct{ *bytes.Buffer }
type enrollmentBarrierChild struct {
	*enrollmenttest.BarrierChild
	cmd       *exec.Cmd
	out, diag enrollmentBuffer
}

func startEnrollmentBarrier(t *testing.T, f explicitEnrollmentFixture, fault enrollmenttest.WALFault, args ...string) *enrollmentBarrierChild {
	t.Helper()
	c := enrollmenttest.StartBarrier(t, f.shared(), fault, args...)
	return &enrollmentBarrierChild{BarrierChild: c, cmd: c.Cmd, out: enrollmentBuffer{&c.Out}, diag: enrollmentBuffer{&c.Diag}}
}
func (c *enrollmentBarrierChild) event(t *testing.T) byte { t.Helper(); return c.Event(t) }
func (c *enrollmentBarrierChild) resume(t *testing.T)     { t.Helper(); c.Resume(t) }
func (c *enrollmentBarrierChild) collectWhilePaused(t *testing.T) {
	t.Helper()
	c.CollectWhilePaused(t)
}
func (c *enrollmentBarrierChild) expect(t *testing.T, b byte) { t.Helper(); c.Expect(t, b) }
func (c *enrollmentBarrierChild) cause() []byte               { return c.Cause() }
func enrollmentBothResults(t *testing.T, f explicitEnrollmentFixture, a, b *enrollmentBarrierChild, ae, be error) {
	t.Helper()
	enrollmenttest.BothResults(t, f.shared(), a.BarrierChild, b.BarrierChild, ae, be)
}
func enrollmentLogicalSnapshot(t *testing.T, p string) []string {
	t.Helper()
	return enrollmenttest.LogicalSnapshot(t, p)
}
func enrollmentConcurrentResults(t *testing.T, a, b *enrollmentBarrierChild, ae, be error) {
	t.Helper()
	enrollmenttest.ConcurrentResults(t, a.BarrierChild, b.BarrierChild, ae, be)
}
