package daemoncontract_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// asStartStateProjectFile declares a process name that NO caller requests, and
// declares the state `needs_design` (a name the lifecycle vocabulary also uses,
// so the status carrier below maps by name rather than by fallback).
const asStartStateProjectFile = `process:
  name: as-plugin-file-process
  version: "1.0"
  description: "tier-1 override for the start-state identity test"
states:
  - name: needs_design
  - name: enrichment
    terminal: true
    terminal_kind: success
    terminal_order: 0
initial: needs_design
transitions:
  - from: needs_design
    to: [enrichment]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
`

// TestDaemonDispatchMCP_WorkflowStartStateReportsTheResolvedProcess is the
// plugin half of the agreement check (ADR 0015, option (b)).
//
// The host refuses an enqueue unless the plugin's answer says WHICH definition
// the mapping was made against and that name is the one the host is enqueuing.
// The plugin therefore has to report the definition's own name — not the name it
// requested — because on BOTH ends a tier-1/tier-2 project file decides what is
// actually resolved, and the loader ignores the requested name whenever such a
// file exists.
//
// The fixture makes the two names differ observably: the project requests
// "default" while the file it resolves to declares
// `process.name: as-plugin-file-process`. A bridge that reported the requested
// name would still answer the correct start state, so a mapping-only test could
// not see it — only the reported identity distinguishes them.
//
// This test drives the REAL handler over the REAL stdio protocol against the
// production backend built by RegisterDaemonDispatchMCPHandlers, so the identity
// is asserted after marshalling onto the wire, which is where a unit test of the
// mapping rule stops looking.
func TestDaemonDispatchMCP_WorkflowStartStateReportsTheResolvedProcess(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	writeProjectProcessFile(t, h.root, asStartStateProjectFile)

	// The requested name resolves to the project file above, whose declared
	// name is deliberately something no caller ever asks for.
	proj, err := h.projSvc.Create(context.Background(), model.CreateProject{
		Name:        "resolved-process",
		ProcessName: "default",
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	task, err := h.taskSvc.Create(context.Background(), model.CreateTask{
		ProjectID: proj.ID,
		Title:     "resolved-process task",
		Priority:  "high",
		// A status that IS a state of the resolved definition, so the mapping
		// succeeds and the identity assertion is about the identity alone.
		Status: string(model.TaskStatusNeedsDesign),
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	var got daemonproto.WorkflowStartStateResult
	if err := json.Unmarshal(mustDispatchMCPResult(t,
		h.Call(daemonproto.MethodWorkflowStartState, daemonproto.WorkflowStartStateParams{
			TaskID: task.ID,
			Status: stringPtr(string(model.TaskStatusNeedsDesign)),
		})), &got); err != nil {
		t.Fatalf("decode workflow_start_state result: %v", err)
	}

	if got.StartState != string(model.TaskStatusNeedsDesign) {
		t.Errorf("StartState = %q, want %q", got.StartState, model.TaskStatusNeedsDesign)
	}
	const wantResolved = "as-plugin-file-process"
	if got.ProcessName != wantResolved {
		t.Fatalf("ProcessName = %q, want %q: the plugin requested %q, and the tier-1 file takes precedence inside the loader, so %q is what the mapping was actually made against. "+
			"Reporting the REQUESTED name would make the host's agreement check compare two different things and refuse a dispatch both ends agree on",
			got.ProcessName, wantResolved, "default", wantResolved)
	}
}

// writeProjectProcessFile lays down a tier-1 .weft/process.yaml under root.
func writeProjectProcessFile(t *testing.T, root, yaml string) {
	t.Helper()
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "process.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatalf("write the project process file: %v", err)
	}
}

func stringPtr(s string) *string { return &s }
