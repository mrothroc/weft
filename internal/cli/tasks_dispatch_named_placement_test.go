package cli

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type namedDispatchInvoker func(context.Context, mcp.DispatchParams) (string, error)

func (f namedDispatchInvoker) DispatchTask(ctx context.Context, p mcp.DispatchParams) (string, error) {
	return f(ctx, p)
}

func TestTasksDispatchRoutesNamedPlacement(t *testing.T) {
	prior := tasksDispatchInvokerFactory
	t.Cleanup(func() { tasksDispatchInvokerFactory = prior })
	calls := 0
	tasksDispatchInvokerFactory = func() (dispatchInvoker, error) {
		return namedDispatchInvoker(func(_ context.Context, params mcp.DispatchParams) (string, error) {
			calls++
			if params.TaskID != "task" || params.Placement != "edge" || (calls == 2 && params.ImageSelection != "images/testing") {
				t.Errorf("wrong named dispatch params: %+v", params)
			}
			return "accepted", nil
		}), nil
	}
	for _, extra := range [][]string{nil, {"--image-selection", "images/testing"}} {
		cmd := newTasksDispatchCommand()
		cmd.SetArgs(append([]string{"task", "--placement", "edge"}, extra...))
		var stdout bytes.Buffer
		cmd.SetOut(&stdout)
		if err := cmd.Execute(); err != nil || strings.TrimSpace(stdout.String()) != "accepted" {
			t.Errorf("named CLI dispatch flags %v: output=%q err=%v", extra, stdout.String(), err)
		}
	}
	if calls != 2 {
		t.Errorf("daemon dispatch calls=%d, want 2", calls)
	}
}

func TestRenderDispatchOutcomeNamedPlacementRefusals(t *testing.T) {
	for _, tc := range []struct {
		code string
		err  error
		want []string
	}{
		{daemonproto.CodePlacementUnregistered, &daemonproto.UnregisteredPlacementError{Placement: "edge"}, []string{"retryable=false"}},
		{daemonproto.CodePlacementProviderDisabled, &daemonproto.DisabledPlacementProviderError{Placement: "edge", Reason: daemonproto.PlacementProviderInactive}, []string{"retryable=false"}},
		{daemonproto.CodePlacementTaskOwnerMismatch, &daemonproto.PlacementOwnerMismatchError{Placement: "edge", TaskOwner: "task-provider"}, []string{"retryable=false", `task_owner="task-provider"`}},
		{daemonproto.CodePlacementProviderRefused, &daemonproto.PlacementProviderRefusalError{Placement: "edge", ProviderCode: "ENGINE_NOT_IN_IMAGE", Retryable: true, ProviderDetails: map[string]any{"diagnostic": "private-details-marker"}}, []string{"retryable=true", "provider_code=ENGINE_NOT_IN_IMAGE"}},
	} {
		t.Run(tc.code, func(t *testing.T) {
			var out bytes.Buffer
			err := renderDispatchOutcome(&out, dispatch.DispatchOutcome{Placement: "edge"}, fmt.Errorf("private-message-marker: %w", tc.err))
			if err == nil {
				t.Fatal("placement refusal returned success")
			}
			for _, want := range append([]string{tc.code, `placement="edge"`}, tc.want...) {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output %q missing %q", out.String(), want)
				}
			}
			all := out.String() + err.Error()
			if strings.Contains(all, "marker") || (tc.code != daemonproto.CodePlacementProviderRefused && strings.Contains(all, "provider_code")) {
				t.Fatalf("unexpected CLI refusal content %q", all)
			}
		})
	}
}

func TestRunTasksDispatchRendersNamedPlacementRefusal(t *testing.T) {
	var out bytes.Buffer
	invoker := namedDispatchInvoker(func(context.Context, mcp.DispatchParams) (string, error) {
		return "", fmt.Errorf("private-message-marker: %w", &daemonproto.PlacementProviderRefusalError{
			Placement: "edge", ProviderCode: "ENGINE_NOT_IN_IMAGE",
		})
	})
	err := runTasksDispatch(t.Context(), &out, invoker, mcp.DispatchParams{TaskID: "task", Placement: "edge"})
	if err == nil || !strings.Contains(out.String(), daemonproto.CodePlacementProviderRefused) || strings.Contains(out.String()+err.Error(), "marker") {
		t.Fatalf("want safe provider refusal, got output=%q err=%v", out.String(), err)
	}
}

func TestRunTasksDispatchRendersNamedWorkspaceExpiry(t *testing.T) {
	var out bytes.Buffer
	invoker := namedDispatchInvoker(func(context.Context, mcp.DispatchParams) (string, error) {
		return `{"code":"PLACEMENT_WORKSPACE_EXPIRED","details":{"run_id":"run-1","admission_key":"caller-key","workspace_state":"expired"}}`,
			fmt.Errorf("private-message-marker: %w", &daemonproto.WorkspaceAdmissionExpiredError{})
	})
	err := runTasksDispatch(t.Context(), &out, invoker, mcp.DispatchParams{TaskID: "task", Placement: "edge"})
	for _, want := range []string{daemonproto.CodePlacementWorkspaceExpired, "run-1", "caller-key", "expired"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("workspace expiry output missing %q: %q", want, out.String())
		}
	}
	if err == nil || strings.Contains(err.Error(), "private-message-marker") {
		t.Fatalf("want safe workspace expiry error, got %v", err)
	}
}

func TestRunTasksDispatchPreservesNamedWorkspaceRestartLatch(t *testing.T) {
	var out bytes.Buffer
	latch := &plugin.DaemonBindingsChangedError{Surface: "named placement"}
	invoker := namedDispatchInvoker(func(context.Context, mcp.DispatchParams) (string, error) {
		return `{"details":{"workspace_state":"pending"}}`, latch
	})
	err := runTasksDispatch(t.Context(), &out, invoker, mcp.DispatchParams{TaskID: "task", Placement: "edge"})
	if !plugin.IsDaemonRestartRequired(err) {
		t.Fatalf("workspace outcome masked the restart latch: %v", err)
	}
}

func TestRunTasksDispatchPrintsNamedCompletion(t *testing.T) {
	var out bytes.Buffer
	invoker := namedDispatchInvoker(func(context.Context, mcp.DispatchParams) (string, error) {
		return `{"placement":"edge","run_id":"run-1","admission_key":"caller-key","workspace_state":"staged","terminal":{"kind":"complete","provider_completion":{"provider_id":"edge-provider","source":"provider_reported","delivery_evidence":"none"}}}`, nil
	})
	err := runTasksDispatch(t.Context(), &out, invoker, mcp.DispatchParams{TaskID: "task", Placement: "edge"})
	const want = "Run run-1 completed (reported by edge-provider, delivery unverified)\n"
	if err != nil || out.String() != want {
		t.Fatalf("named completion output = %q, err = %v, want %q", out.String(), err, want)
	}
}
