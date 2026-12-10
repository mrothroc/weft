package plan

import (
	internalplan "wefthq.dev/weft/plugins/weft-local/internal/gates/plan"
	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

const (
	StatusNeedsDesign            = internalplan.StatusNeedsDesign
	StatusDesignReady            = internalplan.StatusDesignReady
	StatusReadyForImplementation = internalplan.StatusReadyForImplementation

	PriorityCritical = internalplan.PriorityCritical
	PriorityHigh     = internalplan.PriorityHigh
	PriorityMedium   = internalplan.PriorityMedium
	PriorityLow      = internalplan.PriorityLow

	DefaultThreshold = internalplan.DefaultThreshold

	AdvisoryMediumWeight = internalplan.AdvisoryMediumWeight
	AdvisoryLowWeight    = internalplan.AdvisoryLowWeight
	AdvisoryBudgetMin    = internalplan.AdvisoryBudgetMin
	AdvisoryBudgetMax    = internalplan.AdvisoryBudgetMax

	WSJFOrderUnavailable = internalplan.WSJFOrderUnavailable
)

var PlanDimensions = internalplan.PlanDimensions

type PlanTask = internalplan.PlanTask
type PlanInput = internalplan.PlanInput
type CompletenessGate = internalplan.CompletenessGate
type DesignCoverageGate = internalplan.DesignCoverageGate
type AdvisoriesGate = internalplan.AdvisoriesGate

func NewCompletenessGate() *CompletenessGate {
	return internalplan.NewCompletenessGate()
}

func NewDesignCoverageGate() *DesignCoverageGate {
	return internalplan.NewDesignCoverageGate()
}

func NewAdvisoriesGate() *AdvisoriesGate {
	return internalplan.NewAdvisoriesGate()
}

func BuildPlanInput(release weftlocalmodel.Release, tasks []weftlocalmodel.Task, depMap map[string][]string) PlanInput {
	return internalplan.BuildPlanInput(release, tasks, depMap)
}

func AdvisoryBudgetForInput(input PlanInput) float64 {
	return internalplan.AdvisoryBudgetForInput(input)
}

func AdvisoryBudgetForTaskCount(plannableTaskCount int) int {
	return internalplan.AdvisoryBudgetForTaskCount(plannableTaskCount)
}

func PlannableTaskCount(tasks []PlanTask) int {
	return internalplan.PlannableTaskCount(tasks)
}

func ModelTasksToPlanTasks(tasks []weftlocalmodel.Task, depMap map[string][]string) []PlanTask {
	return internalplan.ModelTasksToPlanTasks(tasks, depMap)
}
