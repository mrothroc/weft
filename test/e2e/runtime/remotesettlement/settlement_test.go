package remotesettlement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

// Policy is deliberately provider vocabulary. These ports supply fixture task
// context, not a second executor or a tokenless lifecycle mutation path.
type policy struct{}

func (policy) Get(context.Context, string) (*dispatch.DispatchTask, error) {
	return &dispatch.DispatchTask{ID: "task", Status: "paused"}, nil
}
func (policy) EscalatedState() string { return "paused" }
func (policy) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "simple-pipeline", nil
}
func (policy) ReopenForRedispatch(context.Context, string, string, string) error {
	return errors.New("legacy reopen prohibited")
}
func (policy) RestoreEscalated(context.Context, string, string) error {
	return errors.New("legacy restore prohibited")
}
func (policy) Hydrate(context.Context, map[string]any) (*executor.Quest, error) {
	return &executor.Quest{Task: executor.TaskIdentity{ID: "task"}}, nil
}

func startProvider(t *testing.T, path string) *plugin.StdioTransport {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tr := plugin.NewStdioTransportNamed(binary, "settlement-fixture")
	tr.SetEnv("WEFT_SETTLEMENT_FIXTURE", path)
	if err = tr.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err = plugin.Handshake(tr, nil); err != nil {
		_ = tr.Close()
		t.Fatal(err)
	}
	tr.StartReadLoop()
	t.Cleanup(func() { _ = tr.Close() })
	return tr
}

func TestRemoteSettlement(t *testing.T) {
	root, path := t.TempDir(), filepath.Join(t.TempDir(), "provider.json")
	tr := startProvider(t, path)
	sequence := 0
	lose := true
	invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		sequence++
		response, err := tr.Send(ctx, &transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: method, Params: raw, RequestID: fmt.Sprintf("request-%d", sequence)})
		if err != nil {
			return nil, err
		}
		if response == nil {
			return nil, errors.New("nil fixture response")
		}
		if response.Error != nil {
			return nil, response.Error
		}
		if lose && method == daemonproto.MethodDispatchSettlementApply {
			lose = false
			return nil, errors.New("lost provider acknowledgement")
		}
		return response.Result, nil
	}
	resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML}))
	if err != nil {
		t.Fatal(err)
	}
	q := mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine"} })
	deps := mcp.DaemonToolDeps{ProjectRoot: root, AdmissionScope: "remote-fixture", Enqueuer: q, EscalationProvider: mcp.NewProtocolEscalationProvider(invoke, root), DispatchDeps: &mcp.DispatchDeps{Lifecycle: policy{}, Hydrator: policy{}}, ProcessResolver: resolver, ConsumerLiveness: consumerliveness.NewProtocolClient(invoke, func() string { return "remote-fixture" })}
	call := func() (*gomcp.CallToolResult, map[string]any) {
		t.Helper()
		tool := mcp.NewDaemonToolWithDeps(executor.NewExecutorRegistry(), deps)
		request := gomcp.CallToolRequest{}
		request.Params.Name = "daemon"
		request.Params.Arguments = map[string]any{"action": "redispatch", "task_id": "task", "model": "model", "executor": "engine", "admission_key": "occurrence"}
		result, err := tool.Handle(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		fields := map[string]any{}
		for _, content := range result.Content {
			if text, ok := content.(gomcp.TextContent); ok {
				if err = json.Unmarshal([]byte(text.Text), &fields); err != nil {
					t.Fatalf("dispatch did not retain structured outcome: %s", text.Text)
				}
				break
			}
		}
		return result, fields
	}
	first, before := call()
	if !first.IsError || before["submission_outcome"] != "accepted" || before["run_id"] == "" {
		t.Fatalf("lost acknowledgement=%+v", before)
	}
	if _, err = invoke(t.Context(), "fixture_rotate", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err = tr.Close(); err != nil {
		t.Fatal(err)
	}
	tr = startProvider(t, path)
	again, after := call()
	if again.IsError || before["run_id"] != after["run_id"] || before["session_id"] != after["session_id"] || before["admission_key"] != after["admission_key"] {
		t.Fatalf("same-key recovery=%+v", after)
	}
	raw, err := invoke(t.Context(), "fixture_resolution_count", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var count struct {
		Count int `json:"count"`
	}
	if err = json.Unmarshal(raw, &count); err != nil || count.Count != 1 {
		t.Fatalf("physical resolution count=%d error=%v", count.Count, err)
	}
	// A final host-ack replay must need no provider at all.
	_ = tr.Close()
	final, last := call()
	if final.IsError || last["run_id"] != before["run_id"] {
		t.Fatalf("acknowledged replay called provider: %+v", last)
	}
	rows, err := os.ReadDir(filepath.Join(root, ".weft"))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Name() == "sdlc.db" {
			t.Fatal("remote execution opened a local domain store")
		}
	}
}
