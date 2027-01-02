//go:build unix

package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type auditCase struct {
	effortStage  string
	v2           bool
	ungatedAlpha bool
	twoHop       bool
}

func auditFixture(t *testing.T, tc auditCase) (dispatch.Deps, *adhoctest.Engine, *adhoctest.RangeTaskPolicy) {
	t.Helper()
	execution := func(stage string) string {
		if tc.effortStage == stage {
			return "execution: {options: {effort: high}}"
		}
		return "execution: {}"
	}
	workflow := `process: {name: opaque-baseline}
initial: alpha
states:
 - {name: alpha, executor_action: transform, ` + execution("alpha") + `}
 - {name: beta, executor_action: transform, ` + execution("beta") + `}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [beta]}
 - {from: beta, to: [omega]}
gates: {baseline_alpha: {}, baseline_beta: {}}
gate_bindings:
 - {transition: {from: beta, to: omega}, gate: baseline_beta, auto: false}
`
	if !tc.ungatedAlpha {
		workflow += " - {transition: {from: alpha, to: beta}, gate: baseline_alpha, auto: true}\n"
	}
	if tc.twoHop {
		workflow = strings.Replace(workflow, "name: beta, executor_action: transform, execution: {}", "name: beta", 1)
	}
	deps, engine, policy := adhoctest.Ranged(t, workflow, &adhoctest.BaselineGates{})
	deps.Adhoc.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
	deps.BootConfig.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture", Model: "sample"}}
	if tc.v2 {
		deps.Adhoc.GateAudit = daemonproto.GateAuditFor([]plugin.CapabilityDecl{{Name: daemonproto.CapabilityGateEvaluationV2}})
	}
	return deps, engine, policy
}

func requireAuditRefusal(t *testing.T, err error, root, stage string) {
	t.Helper()
	const code = "dispatch_gate_audit_capability_required"
	var reason *dispatch.GateAuditCapabilityRequiredError
	if !errors.As(err, &reason) || reason.ReasonCode() != dispatch.ReasonGateAuditCapabilityRequired || reason.Stage != stage || !strings.Contains(err.Error(), stage) || !strings.Contains(err.Error(), daemonproto.CapabilityGateEvaluationV2) {
		t.Fatalf("want typed gate audit refusal for %s, got %v", stage, err)
	}
	if d := dispatch.DiagnoseAdmissionPolicy(err); d == nil || d.ReasonCode != code || d.Message == "" {
		t.Fatalf("diagnostic: %+v", d)
	}
	if _, e := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !os.IsNotExist(e) {
		t.Fatalf("refusal created admission/lease store: %v", e)
	}
}

func TestDispatchRefusesStageEffortWithoutGateEvaluationV2(t *testing.T) {
	deps, engine, policy := auditFixture(t, auditCase{effortStage: "beta"})
	provisioned := false
	deps.Adhoc.Provisioner = func(string, runtimepath.Layout) (executor.Provisioner, error) {
		provisioned = true
		return nil, errors.New("unexpected provision")
	}
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), taskInput())
	requireAuditRefusal(t, err, policy.Root, "beta")
	if provisioned || len(engine.Roots()) != 0 || len(policy.Calls) != 0 || out.RunID != "" || out.Observation != nil {
		t.Fatalf("effects before refusal: %+v %v", out, policy.Calls)
	}
}

func allowAudit(t *testing.T, tc auditCase) {
	t.Helper()
	deps, engine, policy := auditFixture(t, tc)
	var beta *executor.GateEvaluationRecord
	deps.Adhoc.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodTaskAdhocApply {
			req, err := daemonproto.DecodeAdhocEffectRequest(method, raw)
			if err != nil {
				return nil, err
			}
			if req.Operation.Kind == "gate" {
				cmd, err := daemonproto.DecodeTaskAdhocCommand(req.Operation.Command)
				if err != nil {
					return nil, err
				}
				if cmd.Gate != nil && cmd.Gate.FromState == "beta" {
					beta = cmd.Gate
				}
			}
		}
		return policy.Call(ctx, method, raw)
	}
	ctx := execproc.WithProcessIdentityProbe(t.Context(), adhoctest.SnapshotDrainProbe{})
	out, err := dispatch.NewService(deps).Dispatch(ctx, taskInput())
	if err != nil || out.Observation == nil || !out.Observation.Terminal.Confirmed || len(engine.Roots()) != 2 {
		t.Fatalf("dispatch: %v calls=%v outcome=%+v", err, policy.Calls, out)
	}
	version, effort := 1, ""
	if tc.v2 {
		version = executor.GateEvaluationSchemaVersion
		effort = "high"
	}
	if beta == nil || beta.SchemaVersion != version || beta.Effort != effort {
		t.Fatalf("beta gate command: %+v", beta)
	}
}

func TestDispatchAllowsStageEffortWithGateEvaluationV2(t *testing.T) {
	allowAudit(t, auditCase{effortStage: "beta", v2: true})
}

func TestDispatchAllowsNoEffortWithoutGateEvaluationV2(t *testing.T) {
	allowAudit(t, auditCase{})
}

func TestDispatchAllowsEffortOnUngatedStageWithoutGateEvaluationV2(t *testing.T) {
	allowAudit(t, auditCase{effortStage: "alpha", ungatedAlpha: true})
}

func poolAudit(t *testing.T, tc auditCase) {
	t.Helper()
	deps, _, policy := auditFixture(t, tc)
	c := &collaborators{}
	deps.Enqueuer = capablePoolEnqueuer{c}
	deps.WorkSessionBeginner = c
	deps.TaskCreator = poolExecutionTaskCreator{c}
	input := dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: "fixture", Workflow: "opaque-baseline"}
	p, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, deps.BootConfig)
	if p != nil {
		defer p.FinalizeSession(t.Context())
	}
	if tc.effortStage == "beta" && !tc.v2 {
		requireAuditRefusal(t, err, policy.Root, "beta")
		if p != nil || len(c.effects) != 0 || len(c.requests) != 0 {
			t.Fatalf("effects before refusal: %v", c.effects)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Submit(t.Context()); err != nil || len(c.requests) != 1 {
		t.Fatalf("submission: %v requests=%d", err, len(c.requests))
	}
	if stage := tc.effortStage; stage != "" {
		def, err := c.requests[0].Workflow.EffectiveDefinition()
		if err != nil {
			t.Fatal(err)
		}
		if settings := def.States[stage].Execution; settings == nil || settings.Options["effort"] != "high" {
			t.Fatalf("lost effort for %s", stage)
		}
	}
}

func TestPoolEnqueueRefusesStageEffortWithoutGateEvaluationV2(t *testing.T) {
	poolAudit(t, auditCase{effortStage: "beta"})
}

func TestPoolEnqueueAllowsStageEffortWithGateEvaluationV2(t *testing.T) {
	poolAudit(t, auditCase{effortStage: "beta", v2: true})
}

func TestPoolEnqueueAllowsNoEffortWithoutGateEvaluationV2(t *testing.T) {
	poolAudit(t, auditCase{})
}

func TestPoolEnqueueAllowsEffortOnUngatedStageWithoutGateEvaluationV2(t *testing.T) {
	poolAudit(t, auditCase{effortStage: "alpha", ungatedAlpha: true})
}

func TestGateAuditAdmissionBoundsAndOptions(t *testing.T) {
	t.Run("range stops before effort", func(t *testing.T) {
		deps, _, _ := auditFixture(t, auditCase{effortStage: "beta"})
		input := taskInput()
		input.StageRange = &worker.WorkflowRange{Entry: "alpha", End: "beta"}
		p, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), input, deps.BootConfig)
		if err != nil {
			t.Fatal(err)
		}
		p.FinalizeSession(t.Context())
	})
	t.Run("two hop gate uses work invocation", func(t *testing.T) {
		deps, _, policy := auditFixture(t, auditCase{effortStage: "alpha", ungatedAlpha: true, twoHop: true})
		p, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), taskInput(), deps.BootConfig)
		if p != nil {
			p.FinalizeSession(t.Context())
		}
		requireAuditRefusal(t, err, policy.Root, "alpha")
	})
	for _, source := range []string{"override", "run", "default"} {
		t.Run(source, func(t *testing.T) {
			deps, _, policy := auditFixture(t, auditCase{ungatedAlpha: true})
			input := taskInput()
			switch source {
			case "override":
				if err := os.WriteFile(filepath.Join(policy.Root, ".weft", "execution.local.yaml"), []byte("stages: {beta: {options: {effort: high}}}\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "run":
				input.ExecutorOptions = map[string]string{"effort": "high"}
			case "default":
				deps.BootConfig.ExecutorDefaults["fixture"] = executor.ExecutorDefaults{Adapter: "fixture", Options: map[string]string{"effort": "high"}}
			}
			p, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), input, deps.BootConfig)
			if p != nil {
				p.FinalizeSession(t.Context())
			}
			requireAuditRefusal(t, err, policy.Root, "beta")
		})
	}
}

func TestGateAuditRedispatchRefusesBeforeReopen(t *testing.T) {
	deps, probe := newRedispatchFixture(t)
	workflow := poolExecutionWorkflow("{options: {effort: high}}") + `gates: {check: {}}
gate_bindings:
 - {transition: {from: beta, to: omega}, gate: check}
`
	resolver, err := process.NewProcessResolver(t.Context(), deps.ProjectRoot, process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": []byte(workflow)}))
	if err != nil {
		t.Fatal(err)
	}
	deps.ProcessResolver = resolver
	deps.Enqueuer = capableRedispatchEnqueuer{probe}
	cfg := dispatch.ConfigSnapshot{ExecutorDefaults: executor.ExecutionSettingsSnapshot{"engine": {Adapter: "fixture"}}}
	p, err := dispatch.NewService(deps).PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: probe.taskID, Executor: "engine", Model: "sample"}, cfg)
	if p != nil {
		p.FinalizeSession(t.Context())
	}
	requireAuditRefusal(t, err, deps.ProjectRoot, "beta")
	requireEffects(t, probe.collaborators, "get", "pending", "workflow")
}
