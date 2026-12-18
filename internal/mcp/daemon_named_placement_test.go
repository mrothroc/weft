package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
)

type namedPlacementFunc func(context.Context, string) (dispatch.NamedPlacementProvider, error)

func (f namedPlacementFunc) ResolvePlacement(ctx context.Context, name string) (dispatch.NamedPlacementProvider, error) {
	return f(ctx, name)
}

func TestDaemonNamedPlacementImageSelection(t *testing.T) {
	tool := NewDaemonTool(executor.NewExecutorRegistry())
	properties := tool.Definition().InputSchema.Properties
	placementSchema, _ := properties["placement"].(map[string]any)
	if _, ok := placementSchema["enum"]; ok {
		t.Error("placement schema excludes registered plugin names")
	}
	if properties["image_selection"] == nil {
		t.Error("image_selection missing from daemon schema")
	}

	var req gomcp.CallToolRequest
	req.Params.Arguments = map[string]any{"placement": "edge", "image_selection": "images/testing"}
	input, err := decodeDispatchInput(req)
	if err != nil || input.Placement != "edge" || input.ImageSelection != "images/testing" {
		t.Errorf("named input placement=%q image_selection=%q, err=%v", input.Placement, input.ImageSelection, err)
	}
	req.Params.Arguments["image_selection"] = 123
	if _, err := decodeDispatchInput(req); err == nil || !strings.Contains(err.Error(), "image_selection must be a string") {
		t.Errorf("want image_selection type error, got %v", err)
	}
}

func TestDaemonNamedPlacementRefusalAcrossSurfaces(t *testing.T) {
	refusal := &daemonproto.PlacementOwnerMismatchError{Placement: "edge", TaskOwner: "task-provider"}
	calls := 0
	tool := NewDaemonToolWithDeps(executor.NewExecutorRegistry(), DaemonToolDeps{
		Placements: namedPlacementFunc(func(_ context.Context, name string) (dispatch.NamedPlacementProvider, error) {
			calls++
			if name != "edge" {
				t.Fatalf("placement = %q, want edge", name)
			}
			return dispatch.NamedPlacementProvider{Owner: "edge-provider", TaskOwner: refusal.TaskOwner}, nil
		}),
	})
	var got *daemonproto.PlacementOwnerMismatchError
	if _, err := tool.DispatchTask(t.Context(), DispatchParams{TaskID: "task", Placement: "edge", ImageSelection: "images/testing"}); !errors.As(err, &got) || *got != *refusal {
		t.Fatalf("DispatchTask lost typed refusal: %T %v", err, err)
	}

	var req gomcp.CallToolRequest
	req.Params.Arguments = map[string]any{"action": "enqueue", "task_id": "task", "placement": "edge"}
	out, err := tool.Handle(t.Context(), req)
	if err != nil || out == nil || !out.IsError {
		t.Fatalf("want MCP isError result, got %+v, %v", out, err)
	}
	body, _ := resultText(out)
	var wire transport.ProtocolError
	if err := json.Unmarshal([]byte(body), &wire); err != nil {
		t.Fatal(err)
	}
	decoded, err := daemonproto.DecodePlacementResolutionError(&wire, "edge")
	if err != nil || !errors.As(decoded, &got) || *got != *refusal || calls != 2 {
		t.Fatalf("MCP refusal=%s decoded=%v err=%v resolver calls=%d", body, decoded, err, calls)
	}
}

func TestDaemonNamedPlacementProviderRefusalHidesDiagnostics(t *testing.T) {
	refusal := &daemonproto.PlacementProviderRefusalError{
		Placement: "edge", ProviderCode: "ENGINE_NOT_IN_IMAGE", Retryable: true,
		ProviderDetails: map[string]any{"diagnostic": "provider details marker"},
	}
	out := renderPlacementRefusal(fmt.Errorf("provider message marker: %w", refusal))
	if out == nil || !out.IsError {
		t.Fatalf("want MCP isError result, got %+v", out)
	}
	body, _ := resultText(out)
	for _, want := range []string{daemonproto.CodePlacementProviderRefused, "ENGINE_NOT_IN_IMAGE", `"retryable":true`, `"placement":"edge"`} {
		if !strings.Contains(body, want) {
			t.Errorf("MCP refusal %s missing %q", body, want)
		}
	}
	if strings.Contains(body, "marker") || strings.Contains(body, "provider_details") {
		t.Fatalf("MCP refusal exposed provider diagnostics: %s", body)
	}
}

func TestDaemonNamedPlacementTerminalProjection(t *testing.T) {
	for _, settled := range []bool{true, false} {
		t.Run(fmt.Sprintf("settled=%t", settled), func(t *testing.T) {
			var accepted daemonproto.EnqueueResult
			receiptReads := 0
			contract := daemonproto.PlacementProviderContractResult{
				Placement: "edge", Contract: daemonproto.PlacementProviderContractV1, RunContractVersion: daemonproto.RunContractVersion,
				WorkerRunContractVersion: daemonproto.WorkerRunContractVersion, ExecutionSettingsVersion: coreexecutor.ExecutionSettingsVersion,
				RunStateVersion: 1, DelegatedGatesVersion: 1, ManagedWorkspace: true, DedupNamespaceID: "edge-ledger",
				ExecutorDefaults: coreexecutor.ExecutionSettingsSnapshot{"fixture": {Adapter: "codex"}},
			}
			call := func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				switch method {
				case daemonproto.MethodPlacementProviderContract:
					return json.Marshal(contract)
				case daemonproto.MethodEnqueue:
					_, req, err := daemonproto.DecodePlacementEnqueueParams(raw, contract)
					if err != nil {
						return nil, err
					}
					accepted = daemonproto.EnqueueResult{RunContractVersion: contract.RunContractVersion, RunAdmission: req.Run, AdmissionKey: req.AdmissionKey, DedupNamespaceID: contract.DedupNamespaceID, Status: "accepted"}
					return json.Marshal(accepted)
				case daemonproto.MethodPlacementUploadWorkspace:
					var req daemonproto.WorkspaceUploadRequest
					if err := json.Unmarshal(raw, &req); err != nil {
						return nil, err
					}
					return json.Marshal(daemonproto.WorkspaceUploadReceipt{WorkspaceUploadRequest: req, WorkspaceUploadResult: daemonproto.WorkspaceUploadResult{ArtifactURI: "archive/1", SHA256: strings.Repeat("a", 64)}})
				case daemonproto.MethodPlacementTerminalReceipt:
					receiptReads++
					result := daemonproto.PlacementTerminalReceiptResult{PlacementTerminalReceiptParams: daemonproto.PlacementTerminalReceiptParams{RunAdmission: accepted.RunAdmission, AdmissionKey: accepted.AdmissionKey, DedupNamespaceID: accepted.DedupNamespaceID}}
					if settled {
						event := &coreexecutor.RunEvent{
							SchemaVersion: 1, RunID: accepted.RunAdmission.RunID, Attempt: 1, EventID: "event",
							Producer: "worker", Sequence: 1, LeaseGeneration: "generation", Kind: "terminal_outcome",
							Timestamp: accepted.RunAdmission.DispatchedAt, EvidenceLevel: "observed", Durability: "required",
							Payload: json.RawMessage(`{"Kind":"complete","Result":{"success":true},"result_reference":null,"result_absence_reason":"provider_reported"}`),
						}
						result.Receipt = &coreexecutor.EventReceipt{EventID: event.EventID, Sequence: event.Sequence, Accepted: true, Guarantee: "journaled", Event: event}
						result.ReportedResult = coreexecutor.ProviderResultOverSize
					}
					return json.Marshal(result)
				default:
					t.Fatalf("unexpected placement call %q", method)
					return nil, nil
				}
			}
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			tool := NewDaemonToolWithDeps(executor.NewExecutorRegistry(), DaemonToolDeps{
				ProjectRoot: root, ProcessResolver: fixtureresolver.New(t),
				DispatchDeps:       &DispatchDeps{Hydrator: stubDispatchHydrator{}, Lifecycle: stubDispatchLifecycle{}},
				PrerequisitePolicy: allowDispatchPrerequisitePolicy,
				SourceRevision:     func(context.Context, string) (string, error) { return strings.Repeat("a", 40), nil },
				Placements: namedPlacementFunc(func(context.Context, string) (dispatch.NamedPlacementProvider, error) {
					return dispatch.NamedPlacementProvider{Owner: "edge-provider", Component: "daemon", SameOwner: true, Call: call}, nil
				}),
			})
			var req gomcp.CallToolRequest
			req.Params.Arguments = map[string]any{"action": "enqueue", "task_id": "task", "placement": "edge", "admission_key": "key", "workflow": "simple-pipeline"}
			out, err := tool.Handle(t.Context(), req)
			if err != nil || out == nil || out.IsError {
				t.Fatalf("want accepted MCP result, got %+v, %v", out, err)
			}
			body, _ := resultText(out)
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(body), &fields); err != nil {
				t.Fatal(err)
			}
			if string(fields["workspace_state"]) != `"staged"` || string(fields["admission_key"]) != `"key"` || fields["run_id"] == nil {
				t.Fatalf("acceptance fields missing: %s", body)
			}
			if settled {
				const want = `{"kind":"complete","provider_completion":{"provider_id":"edge-provider","source":"provider_reported","delivery_evidence":"none","reported_result":"over_size"}}`
				if string(fields["terminal"]) != want {
					t.Errorf("MCP terminal = %s, want %s", fields["terminal"], want)
				}
			} else if fields["terminal"] != nil {
				t.Errorf("unobserved terminal present: %s", fields["terminal"])
			}
			if receiptReads != 1 {
				t.Errorf("terminal receipt reads = %d, want 1", receiptReads)
			}
		})
	}
}

func TestDaemonNamedPlacementAdmissionKeyRefusal(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const marker = "private-marker"
	contract := daemonproto.PlacementProviderContractResult{
		Placement: "edge", Contract: daemonproto.PlacementProviderContractV1, RunContractVersion: daemonproto.RunContractVersion,
		WorkerRunContractVersion: daemonproto.WorkerRunContractVersion, ExecutionSettingsVersion: coreexecutor.ExecutionSettingsVersion,
		RunStateVersion: 1, DelegatedGatesVersion: 1, ManagedWorkspace: true, DedupNamespaceID: "edge-ledger",
		ExecutorDefaults: coreexecutor.ExecutionSettingsSnapshot{"fixture": {Adapter: "codex"}},
	}
	provider := dispatch.NamedPlacementProvider{Owner: "fixture", Component: "daemon", SameOwner: true, Call: func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method != daemonproto.MethodPlacementProviderContract {
			t.Fatalf("unexpected call %s", method)
		}
		return json.Marshal(contract)
	}}
	tool := NewDaemonToolWithDeps(executor.NewExecutorRegistry(), DaemonToolDeps{
		ProjectRoot: root, ProcessResolver: fixtureresolver.New(t),
		DispatchDeps:       &DispatchDeps{Hydrator: stubDispatchHydrator{}, Lifecycle: stubDispatchLifecycle{}},
		PrerequisitePolicy: allowDispatchPrerequisitePolicy,
		SourceRevision:     func(context.Context, string) (string, error) { return strings.Repeat("a", 40), nil },
		Placements:         namedPlacementFunc(func(context.Context, string) (dispatch.NamedPlacementProvider, error) { return provider, nil }),
	})
	var req gomcp.CallToolRequest
	req.Params.Arguments = map[string]any{"action": "enqueue", "task_id": "task", "placement": "edge", "admission_key": "key", "workflow": "simple-pipeline"}
	input, err := decodeDispatchInput(req)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := tool.ForegroundDispatchService(nil).PrepareDispatch(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	prepared.FinalizeSession(t.Context())
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{
		"UPDATE dispatch_admissions SET provider_admission_key=?",
		"UPDATE dispatch_enqueue_submissions SET provider_admission_key=?",
	} {
		if _, err := tx.Exec(stmt, strings.Repeat(marker, 40)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	out, err := tool.Handle(t.Context(), req)
	if err != nil || out == nil || !out.IsError {
		t.Fatalf("expected MCP refusal: %v", err)
	}
	body, _ := resultText(out)
	var wire transport.ProtocolError
	if json.Unmarshal([]byte(body), &wire) != nil || wire.Code != daemonproto.CodeInvalidParams ||
		wire.ErrorKind() != "admission_key_too_long" || wire.Details["rule"] != "admission_key" ||
		wire.Details["max_bytes"] != float64(512) || wire.Details["retryable"] != false || wire.Details["placement"] != "edge" ||
		!strings.Contains(wire.Message, "admission_key") || !strings.Contains(wire.Message, "512 bytes") || strings.Contains(body, marker) {
		t.Errorf("missing safe MCP diagnostic: %s", body)
	}
	_, err = tool.DispatchTask(t.Context(), DispatchParams{TaskID: "task", Placement: "edge", AdmissionKey: "key", Workflow: "simple-pipeline"})
	displayed := dispatch.PlacementRefusalForDisplay(err)
	if displayed == nil || displayed.Message != wire.Message || strings.Contains(err.Error(), marker) {
		t.Errorf("missing safe CLI diagnostic: %v", err)
	}

	// Provider-controlled text must stay private even with matching details.
	wire.Message = marker
	masked, err := namedDispatchFailure("edge", &wire)
	if err != nil || masked == nil || !masked.IsError {
		t.Fatal("expected masked provider failure")
	}
	if text, _ := resultText(masked); strings.Contains(text, marker) || !strings.Contains(text, "provider request failed") {
		t.Fatal("provider diagnostics escaped")
	}
}
