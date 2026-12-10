package mcp_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
)

type workflowEscalationProvider struct {
	escalation *escalation.Escalation
}

// resolvedProcessNameFor reports the definition name a plugin resolving the SAME
// workflow would report: the RESOLVED definition's name for the name the host
// requested. It exists because the host compares the plugin's reported process
// with the resolved name (never the requested one) — a tier-1 file or a provider
// alias makes the two differ — so a stub answering an agreeing start state must
// report the resolved name to stay honest.
func resolvedProcessNameFor(t *testing.T, resolver *process.ProcessResolver, requested string) string {
	t.Helper()
	resolved, err := resolver.Resolve(requested)
	if err != nil {
		t.Fatalf("resolve %q for the stub's reported process: %v", requested, err)
	}
	return resolved.Definition.Name
}

func (p *workflowEscalationProvider) ListPendingEscalations(context.Context) ([]*escalation.Escalation, error) {
	return []*escalation.Escalation{p.escalation}, nil
}

func (p *workflowEscalationProvider) ResolveEscalation(context.Context, string, string, string) (*escalation.Escalation, error) {
	return p.escalation, nil
}

func TestHandleRedispatch_ProjectWorkflow(t *testing.T) {
	const data = "# preserve these bytes\nprocess: {name: availability}\ninitial: working\nstates:\n - {name: working, executor_action: execute}\n - {name: checked, terminal: true, terminal_kind: success}\ntransitions:\n - {from: working, to: [checked]}\n"
	for _, tc := range []struct {
		name, file, projectName, wantName, wantError string
	}{
		{name: "active_file", file: data, wantName: "availability"},
		{name: "no_workflow", wantError: "task resume-task has no configured workflow process to resume"},
		{name: "project_workflow", projectName: "default", wantName: "default"},
		{name: "invalid_file", file: "process: [", projectName: "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, ".weft", "process.yaml")
			if tc.file != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.file), 0600); err != nil {
					t.Fatal(err)
				}
			}
			resolver, err := process.NewProcessResolver(context.Background(), root, nil)
			if err != nil {
				t.Fatal(err)
			}
			reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
			enqueuer := &mockEnqueuer{}
			lifecycle := &recordingLifecycle{mockLifecycle: mockLifecycle{processName: tc.projectName}}
			deps := mcp.DispatchDeps{Hydrator: &mockHydrator{}, Lifecycle: lifecycle}
			provider := &workflowEscalationProvider{escalation: &escalation.Escalation{
				ID: "resume-escalation", TaskID: "resume-task", ExecutorName: "test-exec",
				Metadata: map[string]string{"workflow_state": "checked"},
			}}
			// ADR 0015: the host no longer applies the escalation's
			// workflow_state itself. This test is about ProcessName/YAML
			// preservation, so the plugin is stubbed to answer the same state
			// the metadata records; the arms proving the host FORWARDS rather
			// than applies it are in daemon_redispatch_startstate_test.go.
			// The reported process is the definition the resolver actually
			// produces for the spec: the tier-1 file's declared name when a file
			// is present, else the resolved provider/default name. The arms here
			// run both shapes, so the stub must report what a plugin resolving
			// the SAME definition would report. The refusing arms never reach the
			// agreement check, so an empty report is fine there.
			reportedProcess := ""
			if tc.wantError == "" && tc.name != "invalid_file" {
				reportedProcess = resolvedProcessNameFor(t, resolver, tc.projectName)
			}
			startState := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
				StartState:  "checked",
				Source:      daemonproto.WorkflowStartSourceRecordedState,
				ProcessName: reportedProcess,
			}}
			tool := newReceiptDaemonTool(reg, mcp.DaemonToolDeps{
				Enqueuer: enqueuer, LocalEnqueuer: enqueuer, DispatchDeps: &deps,
				ConsumerLiveness: LiveTestConsumer(),
				ProjectRoot:      LiveTestProjectRoot(t),
				ProcessResolver:  resolver, EscalationProvider: provider,
				WorkflowStartStateResolver: startState,
			})
			result := callDaemonTool(t, tool, map[string]any{"action": "redispatch", "task_id": "resume-task", "model": "gpt-5"})
			text := daemonResultText(t, result)
			if tc.wantError != "" || tc.name == "invalid_file" {
				if !result.IsError {
					t.Fatalf("expected refusal, got %s", text)
				}
				if tc.wantError != "" && text != tc.wantError {
					t.Errorf("error = %q, want %q", text, tc.wantError)
				}
				if tc.name == "invalid_file" && !strings.Contains(text, path) {
					t.Errorf("error %q missing path %q", text, path)
				}
				if enqueuer.lastReq.TaskID != "" {
					t.Fatal("refused workflow was enqueued")
				}
			} else {
				if result.IsError {
					t.Fatal(text)
				}
				wf := enqueuer.lastReq.Workflow
				if wf == nil || wf.ProcessName != tc.wantName || wf.StartState != "checked" {
					t.Fatalf("workflow = %+v", wf)
				}
				if tc.file != "" && wf.ProcessYAML != tc.file {
					t.Fatalf("workflow YAML = %q, want %q", wf.ProcessYAML, tc.file)
				}
				if tc.file == "" {
					resolved, err := resolver.Resolve(tc.projectName)
					if err != nil {
						t.Fatal(err)
					}
					if wf.ProcessYAML != string(resolved.RawYAML) {
						t.Fatal("project workflow YAML changed")
					}
				}
			}
			if tc.file != "" && lifecycle.invoked {
				t.Fatal("file tier must take precedence over project lookup")
			}
		})
	}
}

// Lookup failures refuse both enqueue and redispatch.
type failingWorkflowLifecycle struct{ mockLifecycle }

func (failingWorkflowLifecycle) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "", errors.New("project lookup unavailable")
}

func TestWorkflowSelection_ProjectLookupFailure(t *testing.T) {
	for _, action := range []string{"enqueue", "redispatch"} {
		t.Run(action, func(t *testing.T) {
			reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
			enqueuer := &mockEnqueuer{}
			deps := mcp.DispatchDeps{Hydrator: &mockHydrator{}, Lifecycle: &failingWorkflowLifecycle{}}
			provider := &workflowEscalationProvider{escalation: &escalation.Escalation{ID: "resume-escalation", TaskID: "resume-task"}}
			tool := newReceiptDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
				Enqueuer: enqueuer, LocalEnqueuer: enqueuer, DispatchDeps: &deps,
				EscalationProvider: provider, PrerequisitePolicy: allowPrerequisitePolicy,
			})
			result := callDaemonTool(t, tool, map[string]any{"action": action, "task_id": "resume-task", "model": "gpt-5", "executor": "test-exec"})
			text := daemonResultText(t, result)
			if action == "redispatch" {
				if !result.IsError || text != "resolving workflow for task resume-task: project lookup unavailable" {
					t.Fatalf("redispatch result: %s", text)
				}
				if enqueuer.lastReq.TaskID != "" {
					t.Fatal("lookup failure was enqueued")
				}
				return
			}
			if !result.IsError || enqueuer.lastReq.TaskID != "" || !strings.Contains(text, "dispatch_workflow_required") ||
				!strings.Contains(text, "Could not read the task project's process_name.") {
				t.Fatalf("enqueue lookup failure: %s", text)
			}
		})
	}
}
