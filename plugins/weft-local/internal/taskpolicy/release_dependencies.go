package taskpolicy

import (
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// Release-dependency deploy policy.
//
// Release ordering comes only from explicit release dependencies (releases
// add_dep); train: and phase: labels group and number releases and block
// nothing (KB 17e65ab5). A dependency orders DEPLOYS: release A cannot deploy
// while a release it depends on has not reached a success terminal state of
// the release lifecycle. It never gates claiming or starting work on A
// (KB 93417419).

// ReleaseDependencyEvidence is plain data describing a release-dependency
// evaluation. It is the seam between the policy and the release_shipped
// deploy gate, so the gate stays pure over its DTO.
type ReleaseDependencyEvidence struct {
	// Blocked is true when the release may not deploy yet.
	Blocked bool
	// Reason is the actionable, operator-facing explanation when Blocked.
	Reason string
	// ArchivedBlockers names, as "name (id)", each depended-on release that
	// satisfied its dependency by a success terminal other than deployed
	// (today: archived), so the pass is visible in the deploy record.
	ArchivedBlockers []string
}

// EvaluateReleaseDependencies decides whether rel may deploy, given the
// releases it depends on (already loaded) and the set of release statuses
// that are success terminals of the release lifecycle. An empty satisfying
// set means the lifecycle could not say what "shipped" means, so the
// evaluation fails closed.
func EvaluateReleaseDependencies(rel *model.Release, blockers []model.Release, satisfied map[string]bool) ReleaseDependencyEvidence {
	if len(satisfied) == 0 {
		return ReleaseDependencyEvidence{
			Blocked: true,
			Reason: fmt.Sprintf(
				"release %s: the release lifecycle declares no success terminal state, so its dependencies cannot be verified; fix the release lifecycle definition and retry the deploy",
				releaseLabel(rel)),
		}
	}
	var pending, archived []string
	for _, b := range blockers {
		switch {
		case !satisfied[b.Status]:
			pending = append(pending, fmt.Sprintf("%s (%s, status %s)", b.Name, b.ID, b.Status))
		case b.Status != string(model.ReleaseStatusDeployed):
			archived = append(archived, fmt.Sprintf("%s (%s)", b.Name, b.ID))
		}
	}
	if len(pending) == 0 {
		return ReleaseDependencyEvidence{ArchivedBlockers: archived}
	}
	return ReleaseDependencyEvidence{
		Blocked: true,
		Reason: fmt.Sprintf(
			"release %s depends on release(s) that have not shipped: %s. Deploy them first, or, if one will not ship, remove the dependency with `weft releases remove_dep`",
			releaseLabel(rel), strings.Join(pending, "; ")),
		ArchivedBlockers: archived,
	}
}

func releaseLabel(rel *model.Release) string {
	if rel == nil {
		return "<unknown>"
	}
	if rel.Name == "" {
		return rel.ID
	}
	return fmt.Sprintf("%s (%s)", rel.Name, rel.ID)
}
