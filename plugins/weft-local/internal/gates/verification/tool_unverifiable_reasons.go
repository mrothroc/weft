package verification

// toolUnverifiableKind is the EnvironmentError kind every tool refusal shares.
// The reason code is the only thing that distinguishes the many checks.
const toolUnverifiableKind = "tool_unverifiable"

// Reason codes carried by a tool_unverifiable refusal. Each name identifies
// the exact check that refused, so a failure can be traced from its message
// alone. The codes are stable and greppable; they never carry tool output or
// filesystem paths (those would leak into the violation and the log line).
const (
	// resolveTool checks, in evaluation order.
	resolveReasonWorkspaceUnresolvable = "workspace_unresolvable"
	resolveReasonSearchPathUnsafe      = "search_path_unsafe"
	resolveReasonLstatFailed           = "lstat_failed"
	resolveReasonDirUnresolvable       = "dir_unresolvable"
	resolveReasonDirInsideWorkspace    = "dir_inside_workspace"
	resolveReasonTargetUnresolvable    = "target_unresolvable"
	resolveReasonTargetInsideWorkspace = "target_inside_workspace"
	resolveReasonNotExecutable         = "not_executable"

	// probeVersion checks, in evaluation order.
	probeReasonContextEnded = "context_ended"
	probeReasonTimeout      = "timeout"
	probeReasonExitStatus   = "exit_status"
	probeReasonFailed       = "probe_failed"
	probeReasonTruncated    = "truncated"
	probeReasonStderr       = "stderr"
	probeReasonUnparseable  = "unparseable"
)
