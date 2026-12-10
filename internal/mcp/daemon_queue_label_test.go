package mcp_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
)

// TestEnqueueQueueLabelNamesSelectedEnqueuer and
// TestRedispatchQueueLabelNamesSelectedEnqueuer pin the `queue` envelope field
// on both enqueue call sites to the enqueuer that was ACTUALLY selected. Both
// previously hardcoded "remote", so a local (weft-local SQLite) dispatch was
// reported as remote.
//
// The label is a pure function of the dispatch deps, so the same table drives
// both call sites; the two tests differ only in the action they invoke. The
// vocabulary is the three-valued one documented on WorkerInfo.Source
// ("local"/"remote"/"cloud"), not a new one: target=cloud reports "cloud", a
// configured remote dispatch provider reports "remote", and the local SQLite
// queue reports "local".
var queueLabelCases = []struct {
	name        string
	hasRemote   bool
	hasLocal    bool
	wantQueue   string
	wantErrText string
}{
	{name: "remote_only", hasRemote: true, wantQueue: "remote"},
	{name: "local_only", hasLocal: true, wantQueue: "local"},
	{name: "both_prefer_remote", hasRemote: true, hasLocal: true, wantQueue: "remote"},
	{name: "neither_errors", wantErrText: "enqueue unavailable: no enqueuer configured"},
}

func TestEnqueueQueueLabelNamesSelectedEnqueuer(t *testing.T) {
	for _, tc := range queueLabelCases {
		t.Run(tc.name, func(t *testing.T) {
			reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
			remote, local := &mockEnqueuer{}, &mockEnqueuer{}
			deps := mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
				DispatchDeps:       &mcp.DispatchDeps{Hydrator: &mockHydrator{}, Lifecycle: &mockLifecycle{}},
				PrerequisitePolicy: allowPrerequisitePolicy,
			}
			if tc.hasRemote {
				deps.Enqueuer = remote
			}
			if tc.hasLocal {
				deps.LocalEnqueuer = local
			}
			tool := newAdhocDaemonTool(reg, deps)

			result := callDaemonTool(t, tool, map[string]any{
				"action":   "enqueue",
				"task_id":  "label-task",
				"workflow": "simple-pipeline",
				"executor": "test-exec",
			})
			text := daemonResultText(t, result)

			if tc.wantErrText != "" {
				if !result.IsError || text != tc.wantErrText {
					t.Fatalf("result = %q, want error %q", text, tc.wantErrText)
				}
				return
			}
			if result.IsError {
				t.Fatalf("enqueue failed: %s", text)
			}
			var parsed struct {
				Status string `json:"status"`
				Queue  string `json:"queue"`
			}
			if err := json.Unmarshal([]byte(text), &parsed); err != nil {
				t.Fatalf("unmarshal %q: %v", text, err)
			}
			if parsed.Status != "enqueued" {
				t.Fatalf("status = %q, want enqueued", parsed.Status)
			}
			if parsed.Queue != tc.wantQueue {
				t.Errorf("queue = %q, want %q", parsed.Queue, tc.wantQueue)
			}
			// The label must name the enqueuer that actually received the task.
			wantUsed, other := local, remote
			if tc.wantQueue == "remote" {
				wantUsed, other = remote, local
			}
			if wantUsed.lastReq.TaskID != "label-task" {
				t.Errorf("selected enqueuer (%s) did not receive the task", tc.wantQueue)
			}
			if other.lastReq.TaskID != "" {
				t.Errorf("non-selected enqueuer received the task")
			}
		})
	}
}

func TestRedispatchQueueLabelNamesSelectedEnqueuer(t *testing.T) {
	const workflow = "process: {name: label-flow}\ninitial: working\nstates:\n - {name: working, executor_action: execute}\n - {name: checked, terminal: true, terminal_kind: success}\ntransitions:\n - {from: working, to: [checked]}\n"

	for _, tc := range queueLabelCases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, ".weft", "process.yaml")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(workflow), 0600); err != nil {
				t.Fatal(err)
			}
			resolver, err := process.NewProcessResolver(context.Background(), root, nil)
			if err != nil {
				t.Fatal(err)
			}

			reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
			remote, local := &mockEnqueuer{}, &mockEnqueuer{}
			deps := mcp.DaemonToolDeps{
				DispatchDeps: &mcp.DispatchDeps{Hydrator: &mockHydrator{}, Lifecycle: &mockLifecycle{}},
				// The liveness guard is not the subject here; wire a live consumer so
				// redispatch proceeds to the enqueuer selection under test.
				ConsumerLiveness: LiveTestConsumer(),
				ProjectRoot:      LiveTestProjectRoot(t),
				ProcessResolver:  resolver,
				EscalationProvider: &workflowEscalationProvider{escalation: &escalation.Escalation{
					ID: "label-escalation", TaskID: "label-task", ExecutorName: "test-exec",
					Metadata: map[string]string{"workflow_state": "checked"},
				}},
			}
			if tc.hasRemote {
				deps.Enqueuer = remote
			}
			if tc.hasLocal {
				deps.LocalEnqueuer = local
			}
			tool := newReceiptDaemonTool(reg, deps)

			result := callDaemonTool(t, tool, map[string]any{
				"action":  "redispatch",
				"task_id": "label-task",
				"model":   "gpt-5",
			})
			text := daemonResultText(t, result)

			if tc.wantErrText != "" {
				if !result.IsError || text != tc.wantErrText {
					t.Fatalf("result = %q, want error %q", text, tc.wantErrText)
				}
				return
			}
			if result.IsError {
				t.Fatalf("redispatch failed: %s", text)
			}
			var parsed struct {
				Status string `json:"status"`
				Queue  string `json:"queue"`
			}
			if err := json.Unmarshal([]byte(text), &parsed); err != nil {
				t.Fatalf("unmarshal %q: %v", text, err)
			}
			if parsed.Status != "redispatched" {
				t.Fatalf("status = %q, want redispatched", parsed.Status)
			}
			if parsed.Queue != tc.wantQueue {
				t.Errorf("queue = %q, want %q", parsed.Queue, tc.wantQueue)
			}
			wantUsed, other := local, remote
			if tc.wantQueue == "remote" {
				wantUsed, other = remote, local
			}
			if wantUsed.lastReq.TaskID != "label-task" {
				t.Errorf("selected enqueuer (%s) did not receive the task", tc.wantQueue)
			}
			if other.lastReq.TaskID != "" {
				t.Errorf("non-selected enqueuer received the task")
			}
		})
	}
}

// TestRedispatchWorkspaceURIRemainsRemote pins the other branch of
// redispatchEnqueuerAndContract: a queued dehydration payload (workspace_uri)
// is push-dispatched to the remote provider regardless of the local enqueuer,
// so its label stays "remote" — it does not go through selectTaskEnqueuer.
func TestRedispatchWorkspaceURIRemainsRemote(t *testing.T) {
	const workflow = "process: {name: label-flow}\ninitial: working\nstates:\n - {name: working, executor_action: execute}\n - {name: checked, terminal: true, terminal_kind: success}\ntransitions:\n - {from: working, to: [checked]}\n"

	root := t.TempDir()
	path := filepath.Join(root, ".weft", "process.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(workflow), 0600); err != nil {
		t.Fatal(err)
	}
	resolver, err := process.NewProcessResolver(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}

	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
	remote, local := &mockEnqueuer{}, &mockEnqueuer{}
	tool := newReceiptDaemonTool(reg, mcp.DaemonToolDeps{
		Enqueuer:         remote,
		LocalEnqueuer:    local,
		ConsumerLiveness: LiveTestConsumer(),
		ProjectRoot:      LiveTestProjectRoot(t),
		DispatchDeps:     &mcp.DispatchDeps{Hydrator: &mockHydrator{}, Lifecycle: &mockLifecycle{}},
		ProcessResolver:  resolver,
		EscalationProvider: &workflowEscalationProvider{escalation: &escalation.Escalation{
			ID: "label-escalation", TaskID: "label-task", ExecutorName: "test-exec",
			Metadata: map[string]string{"workflow_state": "checked", "workspace_uri": "s3://bucket/patch.tar"},
		}},
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":  "redispatch",
		"task_id": "label-task",
		"model":   "gpt-5",
	})
	text := daemonResultText(t, result)
	if result.IsError {
		t.Fatalf("redispatch failed: %s", text)
	}
	var parsed struct {
		Queue string `json:"queue"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("unmarshal %q: %v", text, err)
	}
	if parsed.Queue != "remote" {
		t.Errorf("queue = %q, want remote for a workspace_uri dispatch", parsed.Queue)
	}
	if remote.lastReq.TaskID != "label-task" {
		t.Error("remote enqueuer did not receive the workspace_uri dispatch")
	}
	if local.lastReq.TaskID != "" {
		t.Error("local enqueuer received a workspace_uri dispatch")
	}
}
