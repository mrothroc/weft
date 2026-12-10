package e2eutil

import (
	"testing"
)

// createProjectAndTask is a helper that creates a project and task via MCP,
// returning both IDs. It uses the provided MCP session.
func CreateProjectAndTask(t *testing.T, s *MCPSession, projectName, taskTitle string) (projectID, taskID string) {
	t.Helper()

	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   projectName,
	})
	proj := ToolObject(t, projRaw)
	projectID = StringField(t, proj, "id")

	taskRaw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       taskTitle,
	})
	task := ToolObject(t, taskRaw)
	taskID = StringField(t, task, "id")

	return projectID, taskID
}
