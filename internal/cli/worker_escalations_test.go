package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

type escalationTitleFixture struct{ mcp.DispatchLifecycle }

func (escalationTitleFixture) Get(_ context.Context, id string) (*mcp.DispatchTask, error) {
	if id == "item" {
		return &mcp.DispatchTask{Title: "Custom process"}, nil
	}
	return nil, nil
}

func TestWorkerEscalationsMCPCLIParity(t *testing.T) {
	created := time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)
	const populated = `{"escalations":[{"id":"decision","task_id":"item","title":"Custom process","executor_name":"fixture","model":"fixture-engine","gate_name":"fixture-gate","attempt_count":2,"question":"Choose","options":["go","wait"],"metadata":{"engine":"fixture-engine","gate_name":"fixture-gate","attempt_count":"2"},"created_at":"2026-10-29T00:00:00Z","age_seconds":7200}],"count":1}`
	const empty = `{"escalations":[],"count":0}`
	for _, name := range []string{"local", "remote", "empty"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			metadata := map[string]string{"engine": "fixture-engine", "gate_name": "fixture-gate", "attempt_count": "2"}
			options := []string{"go", "wait"}
			var provider escalation.EscalationProvider
			want := populated
			switch name {
			case "local":
				path := filepath.Join(root, "daemon.db")
				store, err := escalation.NewStore(path)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = store.Close() })
				if _, err := store.InsertEscalation(t.Context(), &escalation.Escalation{ID: "decision", TaskID: "item", ExecutorName: "fixture", Question: "Choose", CreatedAt: created, Options: options, Metadata: metadata}); err != nil {
					t.Fatal(err)
				}
				if _, err := store.InsertEscalation(t.Context(), &escalation.Escalation{ID: "resolved", Question: "Resolved", CreatedAt: created, ResolvedAt: &created}); err != nil {
					t.Fatal(err)
				}
				lazy := escalation.NewLazyStore(path)
				t.Cleanup(func() { _ = lazy.Close() })
				provider = lazy
			case "remote":
				remote, err := receiptprovider.OpenSettlement(filepath.Join(root, "fixture.json"), daemonproto.DispatchPendingEscalation{ID: "decision", TaskID: "item", ExecutorName: "fixture", Revision: "revision", Question: "Choose", CreatedAt: created, Options: options, Metadata: metadata})
				if err != nil {
					t.Fatal(err)
				}
				provider = mcp.NewProtocolEscalationProvider(remote.Invoke, root)
			case "empty":
				provider = escalation.NewLazyStore(filepath.Join(root, "absent.db"))
				want = empty
			}
			deps := mcp.DaemonToolDeps{ProjectRoot: root, EscalationProvider: provider, DispatchDeps: &mcp.DispatchDeps{Lifecycle: escalationTitleFixture{}}}
			deps.PendingEscalations = deps.PendingEscalationReader()
			deps.PendingEscalations.Now = func() time.Time { return created.Add(2 * time.Hour) }
			legacy := escalationToolReport(t, mcp.NewDaemonToolWithDeps(nil, deps), "list_escalations")
			assertEscalationReport(t, legacy, want)
			worker := escalationToolReport(t, mcp.NewWorkerToolWithDeps(nil, deps, nil), "escalations")
			assertEscalationReport(t, worker, legacy)
			cmd := newWorkerEscalationsCommand(deps.PendingEscalations.Read)
			var out bytes.Buffer
			cmd.SetOut(&out)
			if err := cmd.ExecuteContext(t.Context()); err != nil {
				t.Fatalf("CLI escalations failed: %v", err)
			}
			assertEscalationReport(t, out.String(), legacy)
		})
	}
}

func TestWorkerEscalationsCLIRegistered(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"worker", "escalations"})
	if err != nil || cmd.Name() != "escalations" {
		t.Fatalf("worker escalations is not registered: %v", err)
	}
	if appInitSkipped(cmd) {
		t.Fatal("worker escalations skipped App boot")
	}
}

func escalationToolReport(t *testing.T, tool mcp.Tool, action string) string {
	t.Helper()
	var req gomcp.CallToolRequest
	req.Params.Arguments = map[string]any{"action": action}
	res, err := tool.Handle(t.Context(), req)
	if err != nil || res == nil || res.IsError {
		t.Fatalf("%s action=%s failed: %+v, %v", tool.Definition().Name, action, res, err)
	}
	return res.Content[0].(gomcp.TextContent).Text
}

func assertEscalationReport(t *testing.T, got, want string) {
	t.Helper()
	var gotObject, wantObject any
	if err := json.Unmarshal([]byte(got), &gotObject); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &wantObject); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotObject, wantObject) {
		t.Fatalf("escalation report = %s, want %s", got, want)
	}
}
