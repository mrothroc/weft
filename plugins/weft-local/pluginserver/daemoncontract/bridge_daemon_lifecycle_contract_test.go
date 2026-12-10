package daemoncontract_test

import (
	"testing"
	"time"
)

// These tests pin the task_*/work_session_* wire shapes to the HOST client
// structs in internal/cli/daemon_lifecycle_plugin_backend.go. The host package
// is not importable from the plugin tree, so the host structs are re-declared
// verbatim in bridge_daemon_lifecycle_test.go (hostTaskIDParams,
// hostTaskCompleteParams, hostTaskFailParams, hostTaskLogProgressParams,
// hostTaskCreateEscalationParams, hostTaskListTimedOutParams/Result,
// hostWorkSessionBeginParams/Result, hostWorkSessionEndParams). If the plugin
// handler's JSON contract drifts from the host client, these tests fail. DO NOT
// edit a struct to make a test pass; if it must change, the host client changed
// too and both must move together.

func TestLifecycleContract_TaskIDShape(t *testing.T) {
	t.Parallel()
	assertKeys(t, jsonKeys(t, hostTaskIDParams{TaskID: "t1"}), []string{"task_id"})
}

func TestLifecycleContract_CompleteShape(t *testing.T) {
	t.Parallel()
	assertKeys(t, jsonKeys(t, hostTaskCompleteParams{TaskID: "t1", Summary: "s"}),
		[]string{"task_id", "summary"})
}

func TestLifecycleContract_FailShape(t *testing.T) {
	t.Parallel()
	assertKeys(t, jsonKeys(t, hostTaskFailParams{TaskID: "t1", Reason: "r"}),
		[]string{"task_id", "reason"})
}

func TestLifecycleContract_LogProgressShape(t *testing.T) {
	t.Parallel()
	assertKeys(t, jsonKeys(t, hostTaskLogProgressParams{TaskID: "t1", Percentage: 1, Notes: "n"}),
		[]string{"task_id", "percentage", "notes"})
}

func TestLifecycleContract_CreateEscalationShape(t *testing.T) {
	t.Parallel()
	assertKeys(t, jsonKeys(t, hostTaskCreateEscalationParams{
		TaskID:         "t1",
		Question:       "q",
		Options:        []string{"o"},
		ExecutorName:   "claude",
		Metadata:       map[string]string{"k": "v"},
		ContextSummary: "c",
		WorktreePath:   "/wt",
	}), []string{
		"task_id", "question", "options", "executor_name", "metadata",
		"context_summary", "worktree_path",
	})
}

func TestLifecycleContract_ListTimedOutShape(t *testing.T) {
	t.Parallel()
	assertKeys(t, jsonKeys(t, hostTaskListTimedOutParams{ClaimedBefore: time.Now()}),
		[]string{"claimed_before"})
	assertKeys(t, jsonKeys(t, hostTaskListTimedOutResult{TaskIDs: []string{"t1"}}),
		[]string{"task_ids"})
}

func TestLifecycleContract_WorkSessionBeginShape(t *testing.T) {
	t.Parallel()
	assertKeys(t, jsonKeys(t, hostWorkSessionBeginParams{TaskID: "t1", ExecutorName: "claude", RepoRoot: "/r"}),
		[]string{"task_id", "executor_name", "repo_root"})
	assertKeys(t, jsonKeys(t, hostWorkSessionBeginResult{SessionID: "s1"}),
		[]string{"session_id"})
}

func TestLifecycleContract_WorkSessionEndShape(t *testing.T) {
	t.Parallel()
	assertKeys(t, jsonKeys(t, hostWorkSessionEndParams{SessionID: "s1", Status: "ended"}),
		[]string{"session_id", "status"})
}
