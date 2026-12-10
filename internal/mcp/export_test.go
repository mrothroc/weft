package mcp

// ResolveWorkflowSpecForTest exposes resolveWorkflowSpec to external tests.
// The returned spec always starts at the resolved process's initial state;
// callers that need a non-initial start state obtain it from the plugin's
// workflow_start_state answer (ADR 0015). The second return value is the
// RESOLVED definition's name, which is the identity applyPluginStartState
// compares against the plugin's reported process.
func ResolveWorkflowSpecForTest(t *DaemonTool, workflowName string) (*WorkflowEnqueueSpec, string, error) {
	return t.resolveWorkflowSpec(workflowName)
}
