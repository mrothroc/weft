package mcp

import (
	"encoding/json"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestAdhocRenderNonSuccessWithoutErrorIsError(t *testing.T) {
	for _, kind := range []executor.TerminalReportKind{executor.TerminalReportFail, executor.TerminalReportEscalate, ""} {
		t.Run(string(kind), func(t *testing.T) {
			out := dispatch.DispatchOutcome{RunID: "fixture", Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Kind: kind, Confirmed: kind != ""}}}
			result, err := renderAdhocDispatchOutcome(out, nil)
			if err != nil || result == nil || !result.IsError {
				t.Fatalf("non-success terminal rendered as success: kind=%q result=%+v err=%v", kind, result, err)
			}
		})
	}
}
func TestAdhocRenderConfirmedCompleteIsSuccess(t *testing.T) {
	out := dispatch.DispatchOutcome{RunID: "fixture", Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportComplete, Confirmed: true}}, Result: &dispatch.ResultReference{RepositoryLocator: "/repo", RefName: "refs/heads/main", HeadCommit: "head", BaseCommit: "base"}}
	result, err := renderAdhocDispatchOutcome(out, nil)
	if err != nil || result.IsError {
		t.Fatalf("complete refused: %+v %v", result, err)
	}
}

// A confirmed complete without retained result evidence is an infrastructure
// error, not a success: the reference is part of the completion contract.
func TestAdhocRenderConfirmedCompleteWithoutResultIsError(t *testing.T) {
	out := dispatch.DispatchOutcome{RunID: "fixture", Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportComplete, Confirmed: true}}}
	result, err := renderAdhocDispatchOutcome(out, nil)
	if err != nil || result == nil || !result.IsError {
		t.Fatalf("completion without a result reference rendered as success: %+v %v", result, err)
	}
}

func TestAdhocEnqueueGuardDiagnostic(t *testing.T) {
	refusal := daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	for _, tc := range []struct {
		name string
		tool *DaemonTool
	}{
		{"store", &DaemonTool{noProjectStore: refusal}},
		{"binding", &DaemonTool{validateBindings: func(string) error { return refusal }}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var request gomcp.CallToolRequest
			request.Params.Arguments = map[string]any{"action": "enqueue", "placement": "adhoc", "task_id": "task"}
			result, err := tc.tool.Handle(t.Context(), request)
			if err != nil || result == nil || !result.IsError {
				t.Fatalf("expected a dispatch refusal: %v", err)
			}
			var out AdhocDispatchResult
			line := result.Content[0].(gomcp.TextContent).Text
			if err := json.Unmarshal([]byte(line), &out); err != nil || out.AdhocDiagnostic == nil ||
				out.ErrorKind != refusal.ErrorKind() || out.Cause == "" || out.NextStep == "" {
				t.Fatalf("expected typed diagnostic: %s (%v)", line, err)
			}
		})
	}
}
