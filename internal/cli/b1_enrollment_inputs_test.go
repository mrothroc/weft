//go:build unix

package cli

import "testing"

func newB1EnrollmentFixture(t *testing.T, inputs fixtureInputs) explicitEnrollmentFixture {
	t.Helper()
	return newEnrollmentFixtureExplicit(t, inputs)
}
