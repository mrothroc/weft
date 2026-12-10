package guidance

import "wefthq.dev/weft/internal/mcp"

// EmptyCatalogGuidance is the next step for any empty project catalog.
func EmptyCatalogGuidance() mcp.PatternGuidance {
	command := "weft projects create --name <name>"
	return mcp.PatternGuidance{
		NextStepRequired: true, StepNumber: 1, TotalSteps: 1,
		RequiredActions: []mcp.ActionStep{mcp.Step(command, "Create your first project")},
		Guidance:        "No projects found. Next step: " + command,
	}
}
