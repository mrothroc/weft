package storage

import "context"

// UnassignedReporter is an optional snapshot capability of the local store.
// Stores without it must refuse the inventory rather than report a false zero.
type UnassignedReporter interface {
	ReportUnassigned(context.Context, int, int) (*UnassignedReport, error)
}

type UnassignedItem struct {
	EntityType         string  `json:"entity_type"`
	ID                 string  `json:"id"`
	Reason             string  `json:"reason"`
	EffectiveProjectID *string `json:"effective_project_id"`
}

type UnassignedReport struct {
	Found      int              `json:"found"`
	Reported   int              `json:"reported"`
	ActedOn    int              `json:"acted_on"`
	DryRun     bool             `json:"dry_run"`
	Counts     map[string]int   `json:"counts"`
	Items      []UnassignedItem `json:"items"`
	Pagination struct {
		Limit   int  `json:"limit"`
		Offset  int  `json:"offset"`
		Count   int  `json:"count"`
		HasMore bool `json:"has_more"`
	} `json:"pagination"`
	AppliedFilters struct {
		IncludeArchived bool `json:"include_archived"`
	} `json:"applied_filters"`
}

// EmptyUnassignedReport initializes the counts and pagination for an empty snapshot.
func EmptyUnassignedReport(limit, offset int) *UnassignedReport {
	report := &UnassignedReport{
		Counts: map[string]int{"releases": 0, "tasks": 0, "epics": 0, "journeys": 0, "designs": 0, "decisions": 0},
		Items:  []UnassignedItem{},
	}
	report.Pagination.Limit = limit
	report.Pagination.Offset = offset
	return report
}
