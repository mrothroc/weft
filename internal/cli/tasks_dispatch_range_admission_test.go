//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestTasksDispatchRangeGrammarBeforeBoot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, token := range []string{"alpha", "..beta", "alpha..", "alpha..alpha", "alpha..beta..omega", " alpha..beta"} {
		t.Run(token, func(t *testing.T) {
			rangeCommandFixture(t)
			var out bytes.Buffer
			tasksDispatchCmd.SetOut(&out)
			tasksDispatchCmd.SetArgs([]string{"task", "--placement", "adhoc", "--stage-range", token})
			err := tasksDispatchCmd.Execute()
			if err == nil || (!strings.Contains(err.Error(), "RANGE_SYNTAX_INVALID") && !strings.Contains(err.Error(), "RANGE_SAME_ENDPOINT")) {
				t.Fatalf("want typed range refusal before boot; got %v, %s", err, out.String())
			}
		})
	}
}

func TestTasksDispatchRangeHelp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	rangeCommandFixture(t)
	var out bytes.Buffer
	tasksDispatchCmd.SetOut(&out)
	tasksDispatchCmd.SetArgs([]string{"--help"})
	if err := tasksDispatchCmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"--stage-range", "ENTRY..END", "range_completed"} {
		if !strings.Contains(out.String(), text) {
			t.Errorf("help missing %q", text)
		}
	}
}

func rangeCommandFixture(t *testing.T) {
	t.Helper()
	singleShotCommandFixture(t)

}

func TestTasksDispatchRangePlacementAndRepeatedBeforeBoot(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		reason string
	}{
		{[]string{"task", "--stage-range", "alpha..beta"}, "RANGE_PLACEMENT_UNSUPPORTED"},
		{[]string{"task", "--placement", "adhoc", "--stage-range", "alpha..beta", "--stage-range", "beta..gamma"}, "RANGE_SYNTAX_INVALID"},
		{[]string{"task", "--placement", "adhoc", "--stage-range", ""}, "RANGE_SYNTAX_INVALID"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			rangeCommandFixture(t)
			tasksDispatchCmd.SetArgs(tc.args)
			err := tasksDispatchCmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("expected %s: %v", tc.reason, err)
			}
		})
	}
}

func TestTasksDispatchRangeReachesForegroundService(t *testing.T) {
	for _, tc := range []struct{ token, current, reason string }{
		{"alpha..omega", "alpha", "fixture reserve boundary"},
		{"alpha..omega", "beta", "RANGE_START_MISMATCH"},
		{"design..omega", "alpha", "RANGE_ENDPOINT_UNKNOWN"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			rangeCommandFixture(t)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"opaque": []byte(cliRangeWorkflow)}))
			if err != nil {
				t.Fatal(err)
			}
			def, err := process.ParseProcessYAML([]byte(cliRangeWorkflow))
			if err != nil {
				t.Fatal(err)
			}
			fingerprint, err := daemonproto.WorkflowDefinitionFingerprint(def)
			if err != nil {
				t.Fatal(err)
			}
			policy := cliRangePolicy{current: tc.current}
			gates := &cliRangeGates{}
			calls := 0
			provider := adhocpolicy.New(daemonproto.AdhocAttachmentScope{Audience: "fixture", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", SourceRoot: root}, func(_ context.Context, p daemonproto.AdhocEffectParams) (string, error) {
				cmd, err := daemonproto.DecodeAdhocOperationCommand(p.Operation)
				if err != nil || cmd.RangePrecondition == nil || cmd.ClaimPolicy == nil || cmd.ClaimPolicy.Handoff == nil || *cmd.ClaimPolicy.Handoff != (daemonproto.ClaimHandoff{Actor: "X", Reason: "Y"}) {
					t.Errorf("range reserve lost handoff or precondition: %+v %v", cmd, err)
				}
				return "", fmt.Errorf("fixture reserve boundary")
			})
			svc := dispatch.NewService(dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Hydration: &dispatch.DispatchDeps{Lifecycle: policy, Hydrator: iexecutor.NewMapHydrator()}, WorkflowStartStateResolver: policy, PrerequisitePolicy: func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
				return dispatch.PrerequisiteResult{MayBegin: true}, nil
			}, Adhoc: &dispatch.AdhocDeps{ClaimReporting: true, RuntimeInputs: runtimepath.Capture(), Capabilities: runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}, TaskOwner: "fixture", ReferenceBootstrap: func(ctx context.Context, authority *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
				return authority.ReferenceBootstrap(ctx, "fixture")
			}, EngineFactory: func(string) (executor.RuntimeEngine, error) {
				t.Fatal("range admission invoked engine")
				return nil, fmt.Errorf("unexpected execution")
			}, TaskCall: func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				switch method {
				case daemonproto.MethodTaskAdhocContract:
					return json.Marshal(daemonproto.NewAdhocContractResult(daemonproto.AdhocAttachmentScope{Audience: "fixture", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", SourceRoot: root}, strings.Repeat("A", 43)))
				case daemonproto.MethodTaskRangePosition:
					calls++
					return json.Marshal(daemonproto.TaskRangePosition{Version: 1, TaskID: "task", StoreID: "store", Status: "opaque-status", RecordedState: &tc.current, ReceiptID: "receipt", UpdatedAt: time.Now().UTC(), ProcessName: "opaque", DefinitionFingerprint: fingerprint})
				default:
					return provider.Call(ctx, method, raw)
				}
			}}})
			previous := tasksDispatchInvokerFactory
			tasksDispatchInvokerFactory = func() (dispatchInvoker, error) { return &cliRangeInvoker{service: svc}, nil }
			t.Cleanup(func() { tasksDispatchInvokerFactory = previous })
			tasksDispatchCmd.SetArgs([]string{"task", "--placement", "adhoc", "--executor", "fixture", "--workflow", "opaque", "--root", root, "--stage-range", tc.token, "--design-cleared-by", " X ", "--design-cleared-reason", " Y "})
			err = tasksDispatchCmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("range did not reach foreground Service: %v", err)
			}
			if gates.calls != 0 {
				t.Fatal("admission ran a gate")
			}
			if tc.reason != "RANGE_ENDPOINT_UNKNOWN" && calls != 1 {
				t.Fatalf("position requests=%d; want one", calls)
			}
		})
	}
}

const cliRangeWorkflow = `process: {name: opaque}
initial: alpha
states:
 - {name: alpha, executor_action: transform}
 - {name: beta, executor_action: transform}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [beta]}
 - {from: beta, to: [omega]}
`

type cliRangePolicy struct {
	dispatch.DispatchLifecycle
	current string
}

func (cliRangePolicy) Get(context.Context, string) (*dispatch.DispatchTask, error) {
	return &dispatch.DispatchTask{ID: "task", Status: "opaque-status"}, nil
}

func (p cliRangePolicy) ResolveWorkflowStartState(_ context.Context, r dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	if r.RecordedState == nil || *r.RecordedState != p.current {
		return dispatch.WorkflowStartStateAnswer{}, fmt.Errorf("position missing from mapping request")
	}
	return dispatch.WorkflowStartStateAnswer{StartState: p.current, ProcessName: "opaque", Source: "recorded_state"}, nil
}

type cliRangeGates struct{ calls int }

func (g *cliRangeGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	g.calls++
	return nil, fmt.Errorf("unexpected gate")
}

type cliRangeInvoker struct{ service *dispatch.Service }

func (*cliRangeInvoker) DispatchTask(context.Context, mcp.DispatchParams) (string, error) {
	return "", fmt.Errorf("foreground request reached pool")
}

func (i *cliRangeInvoker) ForegroundDispatchService(func(executor.EventSink) executor.EventSink) *dispatch.Service {
	return i.service
}

func TestTasksDispatchRangeFlagFixtureRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	rangeCommandFixture(t)
	for n := 0; n < 12; n++ {
		t.Run(fmt.Sprint(n), func(t *testing.T) { singleShotCommandFixture(t) })
		if size := len(tasksDispatchCmd.Flags().Lookup("stage-range").Value.String()); size > 4096 {
			t.Fatalf("flag snapshot grew recursively to %d bytes after %d fixture restorations", size, n+1)
		}
	}
}

type rangeResultRefusalWriter struct{}

func (rangeResultRefusalWriter) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("result=")) {
		return 0, errors.New("fixture range result output refused")
	}
	return os.Stdout.Write(p)
}

func TestTasksDispatchRangeOutputFailureChild(t *testing.T) {
	marker := -1
	for i, arg := range os.Args {
		if arg == "--range-output-failure-child" {
			marker = i
			break
		}
	}
	if marker < 0 {
		return
	}
	os.Args = append([]string{"weft"}, os.Args[marker+1:]...)
	rootCmd.SetOut(rangeResultRefusalWriter{})
	Execute()
	os.Exit(0)
}
