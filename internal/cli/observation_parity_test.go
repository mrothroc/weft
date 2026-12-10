package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

type livenessParityInbox struct {
	escalation.EscalationProvider
	calls int
}

func (c *livenessParityInbox) CountPendingEscalations(context.Context) (int, error) {
	c.calls++
	return 1, nil
}

func TestWorkerLivenessMCPCLIParity(t *testing.T) {
	t.Setenv(mcp.EnvDisableStalenessCheck, "1")
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, state := range []struct {
		name, want string
		client     *cliFakeLiveness
		exit       int
	}{
		{"live", "live", &cliFakeLiveness{found: true, lastSeen: now.Add(-time.Second), workerID: "worker"}, 0},
		{"boundary", "live", &cliFakeLiveness{found: true, lastSeen: now.Add(-time.Minute), workerID: "worker"}, 0},
		{"stale", "stale", &cliFakeLiveness{found: true, lastSeen: now.Add(-time.Minute - time.Nanosecond), workerID: "worker"}, 0},
		{"absent", "absent", &cliFakeLiveness{}, 0},
		{"unavailable", "unavailable", &cliFakeLiveness{err: errors.New("fixture unavailable")}, 5},
	} {
		t.Run(state.name, func(t *testing.T) {
			reader := withLivenessReader(t, state.client, consumerliveness.Policy{StaleAfter: time.Minute, Now: func() time.Time { return now }})
			terminal, err := runWorkerLivenessCmd(t)
			gotExit := 0
			if err != nil {
				gotExit = commandExitCode(err)
			}
			if gotExit != state.exit {
				t.Fatalf("CLI exit = %d, want %d (%v)", gotExit, state.exit, err)
			}
			var cliJSON map[string]any
			if err := json.Unmarshal([]byte(terminal), &cliJSON); err != nil {
				t.Fatal(err)
			}
			if cliJSON["state"] != state.want || cliJSON["stale_after_seconds"] != float64(60) || cliJSON["project_root"] != "/repo/cli-liveness" || cliJSON["dispatch_admitted"] != (state.want == "live") {
				t.Fatalf("wrong fixture report: %s", terminal)
			}

			s := server.NewMCPServer("fixture", "test")
			inbox := &livenessParityInbox{}
			daemon := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{EscalationProvider: inbox})
			mcp.Register(s, daemon, mcp.NewWorkerToolWithDeps(nil, mcp.DaemonToolDeps{}, reader))
			raw := json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"worker","arguments":{"action":"liveness","project_root":"/other"}}}`)
			response, ok := s.HandleMessage(t.Context(), raw).(gomcp.JSONRPCResponse)
			if !ok {
				t.Fatal("expected MCP response")
			}
			result, ok := response.Result.(gomcp.CallToolResult)
			if !ok || result.IsError || len(result.Content) != 2 {
				t.Fatalf("MCP liveness response = %+v", response.Result)
			}
			assertObservationJSON(t, result.Content[0].(gomcp.TextContent).Text, terminal)
			if inbox.calls != 0 {
				t.Fatalf("liveness consulted the inbox %d times", inbox.calls)
			}
			if state.client.askedRoot != "/repo/cli-liveness" {
				t.Fatalf("provider received root %q", state.client.askedRoot)
			}
		})
	}
}

func TestTaskWatchSnapshotParity(t *testing.T) {
	const status = `{"task_id":"task","status":"failed","output":"partial","reason":"fixture failure","completed_at":"2026-01-02T03:04:05Z","workflow_state":"review","project_root":"/fixture","progress_percentage":0,"progress_message":"checking","patch_stat":"one file"}`
	const gates = `{"gate_evaluations":[{"gate_name":"fixture","attempt":2,"passed":false,"violation_count":1,"gate_reason":"failed check"}]}`
	const want = `{"task_id":"task","status":"failed","reason":"fixture failure","completed_at":"2026-01-02T03:04:05Z","workflow_state":"review","project_root":"/fixture","progress_percentage":0,"progress_message":"checking","patch_available":true,"diff_stats":"one file","patch_stat":"one file","gate_evaluations":[{"gate_name":"fixture","attempt":2,"passed":false,"violation_count":1,"gate_reason":"failed check"}]}`
	var methods []string
	invoke := func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		methods = append(methods, method)
		if string(params) != `{"task_id":"task"}` {
			t.Fatalf("unexpected arguments %s", params)
		}
		switch method {
		case "status":
			return json.RawMessage(status), nil
		case "gate_evaluations":
			return json.RawMessage(gates), nil
		default:
			return nil, errors.New("unexpected lookup")
		}
	}

	prev := taskWatchDaemonInvokeSource
	taskWatchDaemonInvokeSource = func() (mcp.DaemonInvoke, error) { return invoke, nil }
	t.Cleanup(func() { taskWatchDaemonInvokeSource = prev })
	var out bytes.Buffer
	cmd := newTasksWatchCommand()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"task", "--snapshot", "--verbosity", "quiet"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertObservationJSON(t, out.String(), want)
	if !reflect.DeepEqual(methods, []string{"status", "gate_evaluations"}) {
		t.Fatalf("invoked methods = %v", methods)
	}
}

func TestTaskWatchSnapshotRefusesRestartDuringGateRead(t *testing.T) {
	failure := &plugin.DaemonBindingsChangedError{Surface: "gate evaluations", Reason: "owner changed"}
	prev := taskWatchDaemonInvokeSource
	taskWatchDaemonInvokeSource = func() (mcp.DaemonInvoke, error) {
		return func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
			switch method {
			case "status":
				return json.RawMessage(`{"task_id":"task","status":"completed"}`), nil
			case "gate_evaluations":
				return nil, failure
			default:
				t.Fatalf("unexpected lookup %q", method)
				return nil, nil
			}
		}, nil
	}
	t.Cleanup(func() { taskWatchDaemonInvokeSource = prev })

	var out bytes.Buffer
	cmd := newTasksWatchCommand()
	cmd.SetOut(&out)
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetArgs([]string{"task", "--snapshot"})
	if err := cmd.ExecuteContext(t.Context()); !errors.Is(err, failure) || out.Len() != 0 {
		t.Fatalf("snapshot published %q with error %v, want restart without a report", out.String(), err)
	}
}

func assertObservationJSON(t *testing.T, got, want string) {
	t.Helper()
	var actual, expected any
	if err := json.Unmarshal([]byte(got), &actual); err != nil {
		t.Fatalf("decode response %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}
