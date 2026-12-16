package reviewer

import "slices"

// SameReviewedScope reports whether two requests describe the same reviewed
// scope. It is the one scope-equality rule shared by the deploy gate and the
// attestation service so the two can never disagree about which prior step
// reviewed the same material.
//
// The reviewer identity (version, input id, run, reviewer id, trust kind,
// provider tuple, adapter provenance, model and focus) legitimately differs
// between slots and is deliberately not compared. Project, release, base ref,
// head commit, root, roster, guidance and policy digest must all agree.
func SameReviewedScope(a, b Request) bool {
	return a.ProjectID == b.ProjectID &&
		a.ReleaseID == b.ReleaseID &&
		a.BaseRef == b.BaseRef &&
		a.HeadCommit == b.HeadCommit &&
		a.Root == b.Root &&
		a.Guidance == b.Guidance &&
		a.PolicySHA256 == b.PolicySHA256 &&
		slices.Equal(a.Roster.TaskIDs, b.Roster.TaskIDs) &&
		slices.Equal(a.Roster.Files, b.Roster.Files)
}
