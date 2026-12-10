//go:build unix

package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
)

type rangeTaskPolicy struct {
	dispatch.DispatchLifecycle
	root, current string
	fingerprint   string
	calls         []string
	driver        *adhocpolicy.Provider
	releaseErr    error
	stateErr      error
}

func (p *rangeTaskPolicy) Get(context.Context, string) (*dispatch.DispatchTask, error) {
	return &dispatch.DispatchTask{ID: "item", Title: "Opaque fixture", Status: "opaque"}, nil
}
func (p *rangeTaskPolicy) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "opaque-baseline", nil
}
func (p *rangeTaskPolicy) ResolveWorkflowStartState(context.Context, dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	return dispatch.WorkflowStartStateAnswer{StartState: p.current, ProcessName: "opaque-baseline", Source: "recorded_state"}, nil
}
func (p *rangeTaskPolicy) call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method == daemonproto.MethodTaskRangePosition {
		return json.Marshal(daemonproto.TaskRangePosition{Version: 1, TaskID: "item", StoreID: "fixture-store", Status: "opaque", RecordedState: &p.current, ReceiptID: "initial-receipt", UpdatedAt: time.Now().UTC(), ProcessName: "opaque-baseline", DefinitionFingerprint: p.fingerprint})
	}
	if p.driver == nil {
		p.driver = adhocpolicy.New(daemonproto.AdhocAttachmentScope{Audience: "fixture-owner", ProviderNamespace: "namespace", StoreID: "fixture-store", ProviderPartition: "partition", SourceRoot: p.root}, func(ctx context.Context, params daemonproto.AdhocEffectParams) (string, error) {
			kind := params.Operation.Kind
			p.calls = append(p.calls, kind)
			if kind == "release" && p.releaseErr != nil {
				return "", p.releaseErr
			}
			if kind == "state" {
				if p.stateErr != nil {
					return "", p.stateErr
				}
				var command struct {
					State string `json:"state"`
				}
				if err := json.Unmarshal(params.Operation.Command, &command); err != nil {
					return "", err
				}
				p.current = command.State
			}
			switch kind {
			case "reserve":
				return "reserved", nil
			case "release":
				return "closed", nil
			case "complete", "fail", "escalate":
				return "closing", nil
			default:
				return "active", nil
			}
		})
	}
	return p.driver.Call(ctx, method, raw)
}
func rangedFixture(t *testing.T, yaml string, gates executor.GateRunnerIface) (dispatch.Deps, *adhocEngine, *rangeTaskPolicy) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, engine, _, a, deps := adhocFixture(t, true)
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "add", ".")
	fixtureGit(t, root, "commit", "-qm", "range fixture")
	def, err := process.ParseProcessYAML([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := daemonproto.WorkflowDefinitionFingerprint(def)
	if err != nil {
		t.Fatal(err)
	}
	policy := &rangeTaskPolicy{root: root, current: "alpha", fingerprint: fingerprint}
	deps.Hydration = &dispatch.DispatchDeps{Lifecycle: policy, Hydrator: iexecutor.NewMapHydrator()}
	deps.WorkflowStartStateResolver = policy
	deps.PrerequisitePolicy = func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
		return dispatch.PrerequisiteResult{MayBegin: true}, nil
	}
	a.TaskCall = policy.call
	a.TaskOwner = "fixture-owner"
	a.ReferenceBootstrap = func(ctx context.Context, authority *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
		return authority.ReferenceBootstrap(ctx, "fixture-owner")
	}
	a.Capabilities = runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}
	return deps, engine, policy
}

type refusingRangeGate struct{ calls []string }

func (g *refusingRangeGate) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.calls = append(g.calls, names...)
	return nil, &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("fixture evaluator unavailable")}
}
