package pluginserver

import (
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

func activeReleaseFixtureApproval() service.CreateOption {
	return service.WithReleaseAdditionApproval(fixtureReleaseAdditionPair())
}

func fixtureReleaseAdditionPair() taskpolicy.ReleaseAdditionApproval {
	actor, reason := "fixture operator", "seed task for scheduler release integration"
	return taskpolicy.ReleaseAdditionApproval{ApprovedBy: &actor, Reason: &reason}
}
