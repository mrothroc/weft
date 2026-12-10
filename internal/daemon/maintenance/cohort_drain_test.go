package maintenance

import (
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func TestM0KnownDrainRetainsLeaderAnchor(t *testing.T) {
	r, _, intent := cohortFixture(t)
	lock := publishCohortIntent(t, r, intent)
	// A completed core post-join receipt retains its original leader anchor;
	// Owned is not a list of currently live processes.
	anchor := execproc.ProcessIdentity{PID: 42, Birth: "original-birth"}
	receipt := execproc.ProcessEvidence{Nonce: "observed", Leader: anchor, Owned: []execproc.ProcessIdentity{anchor}, Joined: true, DrainKnown: true}
	if err := lock.CheckQuiescent(t.Context(), Census{Complete: true, Processes: []execproc.ProcessEvidence{receipt}}); err != nil {
		t.Fatal("proven drain rejected because it retained an anchor", err)
	}
}
