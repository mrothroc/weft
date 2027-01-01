//go:build unix

package adhoctest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
)

// RangeTaskPolicy models task state and records calls made during range settlement.
type RangeTaskPolicy struct {
	dispatch.DispatchLifecycle
	Root, Current string
	fingerprint   string
	Calls         []string
	Driver        *adhocpolicy.Provider
	releaseErr    error
	stateErr      error
	RefuseState   string
}

func (p *RangeTaskPolicy) Get(context.Context, string) (*dispatch.DispatchTask, error) {
	return &dispatch.DispatchTask{ID: "item", Title: "Opaque fixture", Status: "opaque"}, nil
}

func (p *RangeTaskPolicy) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "opaque-baseline", nil
}

func (p *RangeTaskPolicy) ResolveWorkflowStartState(context.Context, dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	return dispatch.WorkflowStartStateAnswer{StartState: p.Current, ProcessName: "opaque-baseline", Source: "recorded_state"}, nil
}

func (p *RangeTaskPolicy) Call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method == daemonproto.MethodTaskRangePosition {
		return json.Marshal(daemonproto.TaskRangePosition{Version: 1, TaskID: "item", StoreID: "fixture-store", Status: "opaque", RecordedState: &p.Current, ReceiptID: "initial-receipt", UpdatedAt: time.Now().UTC(), ProcessName: "opaque-baseline", DefinitionFingerprint: p.fingerprint})
	}
	if p.Driver == nil {
		p.Driver = adhocpolicy.New(daemonproto.AdhocAttachmentScope{Audience: "fixture-owner", ProviderNamespace: "namespace", StoreID: "fixture-store", ProviderPartition: "partition", SourceRoot: p.Root}, func(ctx context.Context, params daemonproto.AdhocEffectParams) (string, error) {
			kind := params.Operation.Kind
			p.Calls = append(p.Calls, kind)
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
				if command.State == p.RefuseState && p.RefuseState != "" {
					return "", fmt.Errorf("fixture refused %s", command.State)
				}
				p.Current = command.State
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
	return p.Driver.Call(ctx, method, raw)
}

// Ranged wires the workflow, task state and gate runner for a range dispatch.
func Ranged(t *testing.T, yaml string, gates executor.GateRunnerIface) (dispatch.Deps, *Engine, *RangeTaskPolicy) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, engine, _, a, deps := New(t, true)
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	Git(t, root, "add", ".")
	Git(t, root, "commit", "-qm", "range fixture")
	def, err := process.ParseProcessYAML([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := daemonproto.WorkflowDefinitionFingerprint(def)
	if err != nil {
		t.Fatal(err)
	}
	policy := &RangeTaskPolicy{Root: root, Current: "alpha", fingerprint: fingerprint}
	deps.Hydration = &dispatch.DispatchDeps{Lifecycle: policy, Hydrator: iexecutor.NewMapHydrator()}
	deps.WorkflowStartStateResolver = policy
	deps.PrerequisitePolicy = func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
		return dispatch.PrerequisiteResult{MayBegin: true}, nil
	}
	a.TaskCall = policy.Call
	a.TaskOwner = "fixture-owner"
	a.ReferenceBootstrap = func(ctx context.Context, authority *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
		return authority.ReferenceBootstrap(ctx, "fixture-owner")
	}
	a.Capabilities = runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}
	return deps, engine, policy
}
