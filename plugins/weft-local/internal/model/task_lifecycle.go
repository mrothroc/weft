package model

// This file holds hand-written companions to the generator output in
// task_lifecycle_generated.go. It is NOT generated and is safe to edit.
//
// An earlier change introduced TaskStatusesTyped to resolve the only
// Task-model shape divergence flagged by an audit: the generator emits
// TaskStatuses() []string for parity with every other lifecycle, but one host
// consumer (internal/service/status.go) wants the typed-slice shape so it can
// build its transitions map keyed on model.TaskStatus. Rather than reshape
// the generator (which would force every Design/Release/Escalation call site
// to migrate), we keep the generated []string helper and add the typed
// helper alongside it. A subsequent host bridge re-exports TaskStatusesTyped
// under the host's existing model.TaskStatuses() []TaskStatus name so the
// host consumer keeps compiling unchanged.

// TaskStatusesTyped returns the generated status set in deterministic order
// as a typed []TaskStatus slice. The values are identical to TaskStatuses();
// only the element type differs. Use this when downstream code keys maps or
// switches on TaskStatus rather than the raw string form.
func TaskStatusesTyped() []TaskStatus {
	values := TaskStatuses()
	out := make([]TaskStatus, len(values))
	for i, v := range values {
		out[i] = TaskStatus(v)
	}
	return out
}
