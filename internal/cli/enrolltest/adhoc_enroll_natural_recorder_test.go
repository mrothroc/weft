//go:build unix

package enrolltest

import (
	"testing"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

func enrollmentNaturalRecorder(t *testing.T, c map[string][]byte, root string, inputs fixtureInputs) (func(int) []string, func()) {
	t.Helper()
	return enrollmenttest.NaturalRecorder(t, c, root, enrollmenttest.Inputs{Inputs: inputs.Inputs})
}
