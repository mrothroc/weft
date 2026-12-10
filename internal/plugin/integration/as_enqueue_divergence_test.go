package integration_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	internalmcp "wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
)

// asDivergenceProcessName is the CALLER-SUPPLIED workflow name. It is a name the
// HOST-side resolver knows and the PLUGIN-side resolver never consults: the
// plugin resolves the task's project process (here the bundled
// software-engineering default) because the enqueue wire carries no workflow
// name.
const asDivergenceProcessName = "as-explicit-foreign"

// asDivergenceExplicitYAML is the definition the HOST resolves for the explicit
// name. Its vocabulary is deliberately disjoint from the SDLC task-status set:
// `claimed` is a task status and a state in software-engineering, and it is NOT
// a state here. That absence is what the worker refuses on.
const asDivergenceExplicitYAML = `process:
  name: as-explicit-foreign
  version: "1.0"
  description: "explicitly named process, authored without any SDLC status name"
states:
  - name: intake
  - name: enrichment
  - name: archived
    terminal: true
    terminal_kind: success
    terminal_order: 0
initial: intake
transitions:
  - from: intake
    to: [enrichment]
  - from: enrichment
    to: [archived]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
`

// TestASEnqueueWorkflowDivergence_RealStdio drives the enqueue divergence end to
// end and asserts the REFUSAL that closes it (ADR 0015, option (b)).
//
// The two ends resolve independently: the host resolves the spec for the
// CALLER-SUPPLIED workflow name, while the plugin answers the status-to-start-
// state ask against ITS OWN resolution of the task's workflow. Nothing used to
// force those to agree, so the plugin's start state could reach a lease whose
// embedded process YAML does not declare it and the WORKER, not the enqueue,
// was the thing that refused.
//
// The host now refuses at enqueue: the plugin reports which definition it
// mapped against, and the host demands that this is the definition it is
// enqueuing. The assertions below establish the divergent fixture is still real
// (the plugin really does answer from a different definition), then that the
// host refuses it, and that nothing reaches the queue for the worker to refuse.
//
// Fixture:
//   - NO tier-1/tier-2 project process file anywhere (.weft/process.yaml absent
//     on both sides), so neither resolver hits ADR 0009's collision error;
//   - an explicit --workflow whose name DIFFERS from the task project's
//     configured process (the plugin's bundled software-engineering default);
//   - a task status ("claimed") that names a state in the project's configured
//     process but NOT in the explicitly named one.
func TestASEnqueueWorkflowDivergence_RealStdio(t *testing.T) {
	homeDir := t.TempDir()
	dbPath := t.TempDir() + "/weft.db"

	projectID, taskID := aqSeedRealTask(t, homeDir, dbPath)
	if projectID == "" || taskID == "" {
		t.Fatal("fixture seeding produced an empty project or task id")
	}

	// No WEFT_PROJECT_ROOT: neither resolver sees a project process file, so the
	// plugin resolves its bundled software-engineering default for the task and
	// the host resolves the explicitly named process out of its own provider.
	transport := spawnStagedWeftLocalAt(t, homeDir, dbPath, "")
	router := aqRouterFor(t, transport)

	const status = "claimed" // a task status AND a software-engineering state; absent from asDivergenceExplicitYAML

	// Observation 1: what the PLUGIN answers for this task, and WHICH definition
	// it says it answered about. The answer is derived from software-engineering
	// (the task project's configured process: a real status_match there), and the
	// reported identity must be that definition's own name.
	pluginResolver := pluginruntime.NewProtocolWorkflowStartStateResolver(router)
	if pluginResolver == nil {
		t.Fatal("plugin resolver is nil; the ask cannot be observed")
	}
	answer, err := pluginResolver.ResolveWorkflowStartState(t.Context(), internalmcp.WorkflowStartStateRequest{
		TaskID: taskID,
		Status: stringPtr(status),
	})
	if err != nil {
		t.Fatalf("the plugin declined the ask (%v); this fixture needs a mapped answer to show the divergence", err)
	}
	if answer.StartState != status {
		t.Fatalf("plugin StartState = %q, want %q: the plugin must resolve the task project's configured process (software-engineering), where %q IS a state", answer.StartState, status, status)
	}
	const pluginProcess = "software-engineering"
	if answer.ProcessName != pluginProcess {
		t.Fatalf("plugin reported ProcessName = %q, want %q: the identity the host checks is the definition the plugin actually mapped against, which here is the task project's configured process and NOT the host's explicit --workflow name %q",
			answer.ProcessName, pluginProcess, asDivergenceProcessName)
	}
	t.Logf("plugin resolved the task's workflow to %q, where %q is a state: start_state=%q source=%q process_name=%q",
		pluginProcess, status, answer.StartState, answer.Source, answer.ProcessName)

	// Observation 2: what the HOST does with it. The host is enqueuing a
	// DIFFERENT definition, so the plugin's answer cannot be shown to belong to
	// it and the enqueue must be refused — before any lease exists.
	enqueuer := newAQRecordingEnqueuer()
	hostResolver, err := process.NewProcessResolver(t.Context(), t.TempDir(), process.NewProcessProviderFromMap(map[string][]byte{
		asDivergenceProcessName: []byte(asDivergenceExplicitYAML),
	}))
	if err != nil {
		t.Fatalf("build host-side process resolver: %v", err)
	}
	tool := internalmcp.NewDaemonToolWithDeps(aqTestRegistry(t), internalmcp.DaemonToolDeps{ProjectRoot: t.TempDir(),

		LocalEnqueuer: enqueuer,
		DispatchDeps: &internalmcp.DispatchDeps{
			Hydrator:  &aqHydrator{},
			Lifecycle: &aqLifecycle{status: status},
		},
		ProcessResolver:            hostResolver,
		PrerequisitePolicy:         aqAllowPrerequisite,
		WorkflowStartStateResolver: pluginResolver,
	})

	req := gomcp.CallToolRequest{}
	req.Params.Name = "daemon"
	req.Params.Arguments = map[string]any{
		"action":   "enqueue",
		"task_id":  taskID,
		"workflow": asDivergenceProcessName,
	}
	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("DaemonTool.Handle returned a transport-level error: %v", err)
	}
	if !result.IsError {
		t.Fatalf("enqueue was ACCEPTED although the plugin answered about %q while the host enqueued %q; the worker, not the enqueue, would be the thing refusing a start state %q that %q does not declare. tool result: %s",
			pluginProcess, asDivergenceProcessName, status, asDivergenceProcessName, aqResultText(t, result))
	}

	// The refusal must name BOTH processes: an operator has to be able to see
	// which two workflows disagreed without correlating two log lines.
	failure := aqResultText(t, result)
	for _, wantPart := range []string{pluginProcess, asDivergenceProcessName} {
		if !strings.Contains(failure, wantPart) {
			t.Errorf("refusal text does not name %q, so it does not say which workflows disagreed: %s", wantPart, failure)
		}
	}
	if !strings.Contains(failure, "refusing") {
		t.Errorf("refusal text does not say the host refused rather than enqueue a state derived from another workflow: %s", failure)
	}
	t.Logf("host refused the divergent enqueue: %s", failure)

	// Observation 3: NOTHING reached the queue. This is the point of moving the
	// decision to the enqueue: the worker must never be handed a lease whose
	// start state its own definition does not declare.
	if enqueuer.lastReq.TaskID != "" || enqueuer.lastReq.Workflow != nil {
		t.Fatalf("a lease was submitted despite the refusal: task=%q workflow=%+v; the invariant is that the divergent start state never reaches a queue for the worker to refuse",
			enqueuer.lastReq.TaskID, enqueuer.lastReq.Workflow)
	}

	// And the former third observation is now unreachable by construction: the
	// runner would still fail closed on such a lease (that arm remains covered
	// by the worker's own unit tests), but there is no longer a lease to build.
	if err := runnerStillRefusesADivergentLease(t, taskID, status); err != nil {
		t.Fatalf("the worker's own fail-closed check is gone as well: %v", err)
	}
}

// runnerStillRefusesADivergentLease is a GUARD, not the test's subject: it
// proves the worker-level fail-closed check this change makes unreachable by
// keeping its input reachable. If a later refactor removes that check, the
// defence-in-depth behind the enqueue refusal is silently gone and this fails —
// without making the point above depend on the worker's internals.
func runnerStillRefusesADivergentLease(t *testing.T, taskID, status string) error {
	t.Helper()
	runner := worker.NewWorkflowRunner(
		&asNoopBackend{},
		func(string) (executor.RuntimeEngine, error) { return nil, nil },
		&asStaticProvisioner{rootDir: t.TempDir()},
		nil,
	)
	lease := &executor.TaskLease{
		TaskID:         taskID,
		LeaseToken:     "as-divergence",
		RequiredEngine: "test-exec",
		TaskSpec:       []byte("{}"),
		Workflow: &executor.WorkflowSpec{
			ProcessName: asDivergenceProcessName,
			ProcessYAML: asDivergenceExplicitYAML,
			StartState:  status,
			TargetState: "archived",
		},
	}
	runErr := runner.RunWorkflow(t.Context(), lease)
	if runErr == nil {
		return fmt.Errorf("the worker ACCEPTED a start state %q that process %q does not declare; the fail-closed check every lease still depends on has been removed", status, asDivergenceProcessName)
	}
	want := fmt.Sprintf("state %q is not a state in process %q; refusing to run (role=start)", status, asDivergenceProcessName)
	if !strings.Contains(runErr.Error(), want) {
		return fmt.Errorf("worker refusal = %q, want it to contain %q", runErr.Error(), want)
	}
	return nil
}

func stringPtr(s string) *string { return &s }

// asStaticProvisioner is a Provisioner returning a fixed workspace root; the
// runner only needs a root to resolve the lease's embedded process YAML from.
type asStaticProvisioner struct{ rootDir string }

func (p *asStaticProvisioner) Provision(_ context.Context, _ executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{RootDir: p.rootDir}, nil
}

func (p *asStaticProvisioner) Cleanup(_ context.Context, _ *executor.Workspace) error { return nil }

// asNoopBackend satisfies executor.TaskSource; the refusal under test happens
// before any report call.
type asNoopBackend struct{}

func (b *asNoopBackend) AckTask(_ context.Context, _ string) error                   { return nil }
func (b *asNoopBackend) Progress(_ context.Context, _ string, _ int, _ string) error { return nil }
func (b *asNoopBackend) Complete(_ context.Context, _ string, _ executor.RunResult) error {
	return nil
}
func (b *asNoopBackend) Fail(_ context.Context, _, _ string) error { return nil }
func (b *asNoopBackend) Escalate(_ context.Context, _ string, _ executor.EscalationEvent) error {
	return nil
}
