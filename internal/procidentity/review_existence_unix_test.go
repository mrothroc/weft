//go:build unix

package procidentity

import (
	"errors"
	"testing"
)

// kill(pid, 0) with a non-positive pid targets a process group or every
// process, so it can never establish that a named process is gone.
func TestReviewCensusExistenceRefusesNonPositivePID(t *testing.T) {
	for _, pid := range []int{0, -1} {
		err := censusExistence(pid)
		if !errors.Is(err, ErrProcessUnverifiable) {
			t.Fatalf("pid %d not refused as unverifiable: %v", pid, err)
		}
		if errors.Is(err, ErrProcessGone) {
			t.Fatalf("pid %d wrongly reported gone: %v", pid, err)
		}
	}
}
