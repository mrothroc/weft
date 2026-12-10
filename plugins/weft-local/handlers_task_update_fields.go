package weftlocal

import "wefthq.dev/weft/plugins/weft-local/internal/model"

// taskUpdateInput decodes tool vocabulary at the boundary. Storage commands
// carry assignment and lifecycle values through their own typed contract.
type taskUpdateInput struct {
	ReleaseID          *string           `json:"release_id,omitempty"`
	Status             *model.TaskStatus `json:"status,omitempty"`
	Priority           *string           `json:"priority,omitempty"`
	AssignedTo         *string           `json:"assigned_agent,omitempty"`
	NeedsDesign        *bool             `json:"needs_design,omitempty"`
	EstimatedHours     *float64          `json:"estimated_hours,omitempty"`
	Description        *string           `json:"description,omitempty"`
	AcceptanceCriteria *string           `json:"acceptance_criteria,omitempty"`
}

type singleTaskUpdateInput struct {
	taskUpdateInput
	taskWSJFParams
	Title *string `json:"name,omitempty"`
}

// batchTaskFields gives the advertised envelope precedence over update.
func batchTaskFields(legacy, advertised *taskUpdateInput) model.BatchTaskUpdate {
	input := advertised
	if input == nil {
		input = legacy
	}
	if input == nil {
		return model.BatchTaskUpdate{}
	}
	return model.BatchTaskUpdate{
		ReleaseID: input.ReleaseID, Status: input.Status, Priority: input.Priority,
		AssignedTo: input.AssignedTo, NeedsDesign: input.NeedsDesign, EstimatedHours: input.EstimatedHours,
		Description: input.Description, AcceptanceCriteria: input.AcceptanceCriteria,
	}
}
