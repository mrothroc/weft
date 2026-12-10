package daemoncontract_test

import (
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

func activeReleaseFixtureApproval(status string) service.CreateOption {
	var approval taskpolicy.ReleaseAdditionApproval
	if status == "in_progress" {
		actor, reason := "fixture operator", "seed task for daemon release integration"
		approval = taskpolicy.ReleaseAdditionApproval{ApprovedBy: &actor, Reason: &reason}
	}
	return service.WithReleaseAdditionApproval(approval)
}
