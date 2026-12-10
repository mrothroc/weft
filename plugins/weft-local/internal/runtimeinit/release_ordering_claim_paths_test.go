package runtimeinit_test

import (
	"testing"
)

// AC3: a task in a phase-3 release whose phase-1 sibling is undeployed is
// claimable on every path with no release dependency declared. Red at
// 3ad4dca1f on the status-update path and the ad hoc state edge, where a
// label-ordering check refused; plain claim already admitted.
func TestReleaseOrdering_LowerPhaseUndeployed_EveryClaimPathAdmits(t *testing.T) {
	for path, err := range claimPaths(t, true, false) {
		if err != nil {
			t.Errorf("%s refused a phase-3 claim behind an undeployed phase-1 release: %v (train: and phase: labels must block nothing, KB 17e65ab5)", path, err)
		}
	}
}
