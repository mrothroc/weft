package mcp_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
)

// This file is the agreement arm of the start-state ask. The host resolves a
// workflow to enqueue; the plugin answers with a start state derived from the
// definition IT resolved. Nothing so far forces the two definitions to be the
// same one, so the host copies a start state that may belong to another
// workflow — the divergence the worker then refuses.
//
// The host cannot see the plugin's resolution directly, so the plugin REPORTS
// the identity of the definition it mapped against (a plugin-owned fact on the
// RESULT, not a host-supplied input). applyPluginStartState refuses unless the
// reported identity equals the identity the host is enqueuing. "Cannot be shown
// to agree" is a refusal: a report that is missing or empty cannot be evaluated,
// so it is refused rather than passed.

// asAliasProviderKey is a provider KEY that differs from the process name the
// YAML declares. The two are distinct namespaces: the key is what a caller asks
// for, the declared name is what gets resolved. Every comparison in this file is
// about the RESOLVED name, and this fixture is what makes the difference
// observable.
const asAliasProviderKey = "as-alias-key"

const asAliasResolvedName = "as-resolved-name"

var asAliasYAML = []byte(`process:
  name: as-resolved-name
  version: "1.0"
  description: "declared name differs from the provider key it is registered under"
states:
  - name: intake
  - name: enrichment
    terminal: true
    terminal_kind: success
    terminal_order: 0
initial: intake
transitions:
  - from: intake
    to: [enrichment]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
`)

// startStateProcessTool builds a tool whose host-side resolver knows exactly one
// workflow: asAliasProviderKey, which resolves to the definition DECLARING
// asAliasResolvedName.
func startStateProcessTool(t *testing.T, enqueuer *mockEnqueuer, resolver mcp.WorkflowStartStateResolver) *mcp.DaemonTool {
	t.Helper()
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})
	procResolver, err := process.NewProcessResolver(t.Context(), t.TempDir(), process.NewProcessProviderFromMap(map[string][]byte{
		asAliasProviderKey: asAliasYAML,
	}))
	if err != nil {
		t.Fatalf("build the host-side process resolver: %v", err)
	}
	dispatchDeps := mcp.DispatchDeps{
		Hydrator:  &mockHydrator{},
		Lifecycle: &mockLifecycle{status: "intake"},
	}
	return mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:                   enqueuer,
		LocalEnqueuer:              enqueuer,
		DispatchDeps:               &dispatchDeps,
		ProcessResolver:            procResolver,
		PrerequisitePolicy:         allowPrerequisitePolicy,
		WorkflowStartStateResolver: resolver,
	})
}

// enqueueAsAliasKey drives one enqueue naming the provider key, and returns the
// result. The lease is observable through the recording enqueuer.
func enqueueAsAliasKey(t *testing.T, tool *mcp.DaemonTool) *gomcp.CallToolResult {
	t.Helper()
	return callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "as-agreement-task",
		"executor": "test-exec",
		"workflow": asAliasProviderKey,
	})
}

// TestApplyPluginStartState_AgreeingProcessApplies is the positive arm: the
// plugin reports the definition it mapped against, and that definition is the
// one the host resolved, so the answer is applied.
func TestApplyPluginStartState_AgreeingProcessApplies(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
		StartState:  "intake",
		Source:      daemonproto.WorkflowStartSourceInitial,
		ProcessName: asAliasResolvedName,
	}}
	tool := startStateProcessTool(t, enqueuer, fake)

	result := enqueueAsAliasKey(t, tool)
	if result.IsError {
		t.Fatalf("an agreeing answer was refused; enqueue returned: %s", daemonResultText(t, result))
	}
	if fake.calls != 1 {
		t.Fatalf("resolver calls = %d, want 1", fake.calls)
	}
	if enqueuer.lastReq.Workflow == nil {
		t.Fatal("expected Workflow in the enqueue request, got nil")
	}
	if got := enqueuer.lastReq.Workflow.StartState; got != "intake" {
		t.Errorf("StartState = %q, want %q (the plugin's answer)", got, "intake")
	}
}

// TestApplyPluginStartState_DifferentProcessRefuses is the defect's guard: the
// plugin answers about a definition the host is NOT enqueuing. The start state
// it produced is meaningless for the lease, so the host refuses and names both
// processes. It must also submit nothing — an enqueue is the failure mode, not
// an acceptable outcome with a warning.
func TestApplyPluginStartState_DifferentProcessRefuses(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
		StartState:  "claimed",
		Source:      daemonproto.WorkflowStartSourceStatusMatch,
		ProcessName: "some-other-workflow",
	}}
	tool := startStateProcessTool(t, enqueuer, fake)

	result := enqueueAsAliasKey(t, tool)
	if !result.IsError {
		t.Fatalf("a start state derived from a DIFFERENT workflow was enqueued; got success: %s", daemonResultText(t, result))
	}
	text := daemonResultText(t, result)
	for _, want := range []string{asAliasResolvedName, "some-other-workflow"} {
		if !strings.Contains(text, want) {
			t.Errorf("refusal %q must name both processes; missing %q", text, want)
		}
	}
	if !strings.Contains(text, "refus") {
		t.Errorf("refusal %q must say the host refused", text)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("a lease was submitted (task %q) despite the mismatch", enqueuer.lastReq.TaskID)
	}
}

// TestApplyPluginStartState_AbsentProcessRefuses: the plugin reported no
// identity at all. The host cannot show that the answer came from the workflow
// it is enqueuing, and inability to evaluate is not a pass.
func TestApplyPluginStartState_AbsentProcessRefuses(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
		StartState: "intake",
		Source:     daemonproto.WorkflowStartSourceInitial,
		// ProcessName deliberately empty.
	}}
	tool := startStateProcessTool(t, enqueuer, fake)

	result := enqueueAsAliasKey(t, tool)
	if !result.IsError {
		t.Fatalf("an answer reporting no process was accepted, so the agreement cannot be shown; got success: %s", daemonResultText(t, result))
	}
	text := daemonResultText(t, result)
	if !strings.Contains(text, asAliasResolvedName) {
		t.Errorf("refusal %q must name the process the host was enqueuing", text)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("a lease was submitted (task %q) despite the missing identity", enqueuer.lastReq.TaskID)
	}
}

// TestApplyPluginStartState_ComparesResolvedNameNotRequestedName is the trap
// guard. The requested name (asAliasProviderKey) and the resolved definition's
// name (asAliasResolvedName) are DIFFERENT here, by construction of the fixture.
//
// A host that compared the plugin's report against spec.ProcessName would refuse
// the agreeing subtest below — and would do so for every real repository whose
// project.ProcessName differs from the name declared in its process file, which
// is the repo this task ships in. Comparing the RESOLVED name is what makes the
// comparison meaningful at all.
func TestApplyPluginStartState_ComparesResolvedNameNotRequestedName(t *testing.T) {
	t.Run("reporting the resolved name applies", func(t *testing.T) {
		enqueuer := &mockEnqueuer{}
		fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
			StartState:  "intake",
			Source:      daemonproto.WorkflowStartSourceInitial,
			ProcessName: asAliasResolvedName,
		}}
		tool := startStateProcessTool(t, enqueuer, fake)

		result := enqueueAsAliasKey(t, tool)
		if result.IsError {
			t.Fatalf("the plugin reported the definition it actually resolved (%q) and was still refused; enqueue returned: %s", asAliasResolvedName, daemonResultText(t, result))
		}
		if enqueuer.lastReq.Workflow == nil || enqueuer.lastReq.Workflow.ProcessName != asAliasProviderKey {
			t.Fatalf("lease workflow = %+v, want the requested name %q preserved on the spec", enqueuer.lastReq.Workflow, asAliasProviderKey)
		}
	})

	t.Run("reporting the requested name is not a match", func(t *testing.T) {
		enqueuer := &mockEnqueuer{}
		fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
			StartState:  "intake",
			Source:      daemonproto.WorkflowStartSourceInitial,
			ProcessName: asAliasProviderKey,
		}}
		tool := startStateProcessTool(t, enqueuer, fake)

		result := enqueueAsAliasKey(t, tool)
		if !result.IsError {
			t.Fatalf("the plugin reported the REQUESTED name (%q) rather than the definition it resolved (%q) and the answer was applied anyway; got success: %s", asAliasProviderKey, asAliasResolvedName, daemonResultText(t, result))
		}
		if enqueuer.lastReq.TaskID != "" {
			t.Errorf("a lease was submitted (task %q) despite the mismatch", enqueuer.lastReq.TaskID)
		}
	})
}

// asProjectFileName is the process name DECLARED INSIDE the project's tier-1
// file. It is deliberately different from the name the project's metadata
// carries (asProjectConfiguredName), which is the shape the real repository has:
// .weft/process.yaml declares `weft-development` while the project row names
// something else.
const asProjectFileName = "as-file-process"

// asProjectConfiguredName is what ProjectProcessNameForTask answers — the name
// a resolver would REQUEST, and never the name a tier-1 file resolves to.
const asProjectConfiguredName = "as-configured-process"

var asProjectFileYAML = []byte(`process:
  name: as-file-process
  version: "1.0"
  description: "tier-1 project process file"
states:
  - name: intake
  - name: review
  - name: enrichment
    terminal: true
    terminal_kind: success
    terminal_order: 0
initial: intake
transitions:
  - from: intake
    to: [review]
  - from: review
    to: [enrichment]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
`)

// writeProjectFile lays down .weft/process.yaml (tier 1) under root.
func writeProjectFile(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "process.yaml"), asProjectFileYAML, 0o600); err != nil {
		t.Fatalf("write the project process file: %v", err)
	}
}

// TestEnqueue_ProjectFileAutoSelectedAgrees is the no-false-refusal arm, and it
// is the trap in the comparison design. A tier-1 file is present, so BOTH ends
// resolve the FILE regardless of the names they were handed: the host via
// ActiveProjectWorkflow, the plugin via its own loader. The project metadata's
// name (asProjectConfiguredName) never appears on either side.
//
// A host that compared the plugin's report against the requested name
// (asProjectConfiguredName) would refuse this legitimate dispatch — and would do
// so for every repository whose project name differs from its file's declared
// name, which is the repository this task ships in and which the release
// capstones exercise.
func TestEnqueue_ProjectFileAutoSelectedAgrees(t *testing.T) {
	root := t.TempDir()
	writeProjectFile(t, root)

	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
	enqueuer := &mockEnqueuer{}
	procResolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatalf("build the host-side process resolver: %v", err)
	}

	// The plugin reports the definition the FILE declares, because the file
	// wins inside the loader on both sides.
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
		StartState:  "review",
		Source:      daemonproto.WorkflowStartSourceStatusMatch,
		ProcessName: asProjectFileName,
	}}
	dispatchDeps := mcp.DispatchDeps{
		Hydrator:  &mockHydrator{},
		Lifecycle: &mockLifecycle{processName: asProjectConfiguredName, status: "review"},
	}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:                   enqueuer,
		LocalEnqueuer:              enqueuer,
		DispatchDeps:               &dispatchDeps,
		ProcessResolver:            procResolver,
		PrerequisitePolicy:         allowPrerequisitePolicy,
		WorkflowStartStateResolver: fake,
	})

	// NO workflow argument: the active project file is auto-selected.
	result := callDaemonTool(t, tool, map[string]any{
		"executor": "test-exec",
		"action":   "enqueue",
		"task_id":  "as-project-file-task",
	})
	if result.IsError {
		t.Fatalf("a legitimate project-file dispatch was refused (the comparison used the requested name instead of the resolved one); enqueue returned: %s", daemonResultText(t, result))
	}
	if enqueuer.lastReq.Workflow == nil {
		t.Fatal("expected Workflow in the enqueue request, got nil")
	}
	wf := enqueuer.lastReq.Workflow
	if wf.ProcessName != asProjectFileName {
		t.Errorf("lease ProcessName = %q, want the auto-selected file name %q", wf.ProcessName, asProjectFileName)
	}
	if wf.StartState != "review" {
		t.Errorf("StartState = %q, want %q (the plugin's answer, which the file's definition declares)", wf.StartState, "review")
	}
	if fake.calls != 1 {
		t.Errorf("resolver calls = %d, want 1", fake.calls)
	}
}

// TestEnqueue_ProjectFileAutoSelectedRejectsTheConfiguredName is the near-miss
// control for the arm above: the same fixture, but the plugin reports the name
// the PROJECT carries rather than the definition it resolved. That is exactly
// the shape a plugin would report if it echoed its requested name, and it must
// be refused — otherwise the comparison would not be testing anything.
func TestEnqueue_ProjectFileAutoSelectedRejectsTheConfiguredName(t *testing.T) {
	root := t.TempDir()
	writeProjectFile(t, root)

	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
	enqueuer := &mockEnqueuer{}
	procResolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatalf("build the host-side process resolver: %v", err)
	}

	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
		StartState:  "review",
		Source:      daemonproto.WorkflowStartSourceStatusMatch,
		ProcessName: asProjectConfiguredName,
	}}
	dispatchDeps := mcp.DispatchDeps{
		Hydrator:  &mockHydrator{},
		Lifecycle: &mockLifecycle{processName: asProjectConfiguredName, status: "review"},
	}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:                   enqueuer,
		LocalEnqueuer:              enqueuer,
		DispatchDeps:               &dispatchDeps,
		ProcessResolver:            procResolver,
		PrerequisitePolicy:         allowPrerequisitePolicy,
		WorkflowStartStateResolver: fake,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":  "enqueue",
		"task_id": "as-project-file-task-2",
	})
	if !result.IsError {
		t.Fatalf("a plugin reporting the project's configured name (%q) instead of the resolved file name (%q) was accepted; got success: %s", asProjectConfiguredName, asProjectFileName, daemonResultText(t, result))
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("a lease was submitted (task %q) despite the mismatch", enqueuer.lastReq.TaskID)
	}
}

// TestEnqueue_ProjectFilePresentCollisionStaysHard is the ADR 0009 collision
// arm (AC 3): while a tier-1/tier-2 file is present, an EXPLICITLY named
// workflow that differs from the file is still a hard error, and the text is
// unchanged. The agreement check never runs on this path — the resolver refuses
// before the ask — which is precisely why it cannot regress under it.
func TestEnqueue_ProjectFilePresentCollisionStaysHard(t *testing.T) {
	root := t.TempDir()
	writeProjectFile(t, root)

	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
	enqueuer := &mockEnqueuer{}
	procResolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatalf("build the host-side process resolver: %v", err)
	}
	// If the ask were reached at all, it would answer a DIFFERENT definition
	// and the agreement check would be the thing refusing. It must not be.
	fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
		StartState:  "review",
		Source:      daemonproto.WorkflowStartSourceStatusMatch,
		ProcessName: asProjectFileName,
	}}
	dispatchDeps := mcp.DispatchDeps{
		Hydrator:  &mockHydrator{},
		Lifecycle: &mockLifecycle{processName: asProjectConfiguredName, status: "review"},
	}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:                   enqueuer,
		LocalEnqueuer:              enqueuer,
		DispatchDeps:               &dispatchDeps,
		ProcessResolver:            procResolver,
		PrerequisitePolicy:         allowPrerequisitePolicy,
		WorkflowStartStateResolver: fake,
	})

	const differing = "as-explicit-different"
	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "as-collision-task",
		"executor": "test-exec",
		"workflow": differing,
	})
	if !result.IsError {
		t.Fatalf("a differing explicit workflow name beside a project file was accepted; got success: %s", daemonResultText(t, result))
	}
	text := daemonResultText(t, result)
	want := fmt.Sprintf("requested process %q conflicts with active workflow file %q (process %q); omit --workflow or pass --workflow %s",
		differing, filepath.Join(root, ".weft", "process.yaml"), asProjectFileName, asProjectFileName)
	if !strings.Contains(text, want) {
		t.Errorf("collision error text changed or is missing.\nwant substring: %s\ngot: %s", want, text)
	}
	if fake.calls != 0 {
		t.Errorf("resolver calls = %d, want 0: the collision must refuse before the plugin is asked", fake.calls)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("a lease was submitted (task %q) despite the collision", enqueuer.lastReq.TaskID)
	}
}
