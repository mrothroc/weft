package pluginserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/runevidence"
	"wefthq.dev/weft/plugins/weft-local/internal/verificationbudget"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

type planStructureGate struct {
	wrapped gates.PlanStructureGate
}

func (g *planStructureGate) Name() string        { return gatecatalog.PlanStructure }
func (g *planStructureGate) Type() gate.GateType { return gate.Deterministic }

func (g *planStructureGate) Check(ctx context.Context, output gate.StageOutput) (gate.GateResult, error) {
	result, err := g.wrapped.Check(ctx, output)
	result.GateName = g.Name()
	return result, err
}

type designCompletenessGate struct {
	wrapped gates.DesignCompletenessGate
}

func (g *designCompletenessGate) Name() string        { return gatecatalog.DesignCompleteness }
func (g *designCompletenessGate) Type() gate.GateType { return gate.Deterministic }

func (g *designCompletenessGate) Check(ctx context.Context, output gate.StageOutput) (gate.GateResult, error) {
	result, err := g.wrapped.Check(ctx, output)
	result.GateName = g.Name()
	return result, err
}

type stochasticEvidenceGate struct{}

func (g *stochasticEvidenceGate) Name() string        { return gatecatalog.StochasticEvidence }
func (g *stochasticEvidenceGate) Type() gate.GateType { return gate.Stochastic }

func (g *stochasticEvidenceGate) Check(_ context.Context, output gate.StageOutput) (gate.GateResult, error) {
	data, err := gates.ExtractDocument(output.Data)
	if err != nil {
		return gate.GateResult{}, fmt.Errorf("stochasticEvidenceGate: %w", err)
	}

	evidence, ok := data["evidence"].(string)
	if !ok || strings.TrimSpace(evidence) == "" {
		return gate.GateResult{
			Passed:   false,
			GateName: g.Name(),
			Violations: []gate.Violation{{
				Type:        "missing_evidence",
				Description: "missing non-empty evidence string; workflow context carries no evidence string",
				Severity:    "high",
				Remedy:      remedy.DefaultForGate(gatecatalog.StochasticEvidence),
			}},
		}, nil
	}

	return gate.GateResult{
		Passed:   true,
		GateName: g.Name(),
	}, nil
}

// localGateRegistry holds the root-less gates that need no project context.
// The root-bound runtime gates (verification, acceptance_check) are merged in
// per-plugin at RegisterGateHandlers time via buildGateRegistry, because they
// need the plugin's project root to locate the workspace under check.
var localGateRegistry = map[string]gate.Gate{
	gatecatalog.PlanStructure:      &planStructureGate{},
	gatecatalog.DesignCompleteness: &designCompletenessGate{},
	gatecatalog.StochasticEvidence: &stochasticEvidenceGate{},
	gatecatalog.ScriptRunner:       &scriptRunnerGate{},
}

// localGateRunner is the subset of the runtimegates runners
// (VerificationGateRunner, AcceptanceCheckGateRunner) the gates.evaluate
// adapter depends on. Both expose RunLocal, which evaluates the gate against a
// workspace and returns a core/gate result.
type localGateRunner interface {
	RunLocal(ctx context.Context, gateName string, output gate.StageOutput) (*gate.GateResult, error)
}

// runtimeGateAdapter adapts a runtimegates runner (which evaluates against a
// real workspace via RunLocal) to the gate.Gate interface used by the
// gates.evaluate registry.
//
// The gates.evaluate handler delivers evidence as a json.RawMessage, but the
// runtime gates read their workspace root + acceptance criteria out of a
// core/worker.WorkflowGateInput (runtimegates.extractGateInput does NOT
// recognize a bare json.RawMessage). This adapter bridges that impedance:
// Check decodes the evidence JSON into a WorkflowGateInput, defaulting an omitted root to the
// plugin project root and rejecting malformed evidence, and passes the
// typed struct as StageOutput.Data so Root/Acceptance/TaskID/Title
// reach the runner.
//
// Type() is Deterministic: gates.evaluate intentionally does NOT wire the
// stochastic LLM verifier (cloud-only, opt-in). The plugin's protocol gate
// path stays deterministic + offline, matching the host's default gate wiring
// when no stochastic verifier is configured.
type runtimeGateAdapter struct {
	name        string
	projectRoot string
	runner      localGateRunner
	roots       gateRootContext
	verifier    coreplugin.LeaseRootBootstrap
}

func (g *runtimeGateAdapter) Name() string        { return g.name }
func (g *runtimeGateAdapter) Type() gate.GateType { return gate.Deterministic }

func managedCacheContext(run context.Context) (context.Context, *gatecache.Scope) {
	run = executor.WithAttemptDrain(run)
	run = execproc.WithProcessEvidenceCollector(run, executor.AttemptDrainFromContext(run))
	if !execproc.HasProcessIdentityProbe(run) {
		run = execproc.WithProcessIdentityProbe(run, procidentity.ExecutionProbe{})
	}
	return gatecache.WithScope(run)
}

func (g *runtimeGateAdapter) Check(ctx context.Context, output gate.StageOutput) (gate.GateResult, error) {
	input, err := g.decodeInput(output.Data)
	if err != nil {
		return gate.GateResult{}, malformedGateEvidence(err)
	}
	managed := input.WorkspaceManaged && g.name == gatecatalog.Verification
	if managed {
		if err := checkGateAdmission(ctx, verificationbudget.Maximum); err != nil {
			return gate.GateResult{}, err
		}
		ctx = verificationbudget.WithStart(ctx)
	}
	var permit *coreplugin.LeaseRootPermit
	if g.roots != nil {
		ctx, input.Root, permit, err = admitGateRoot(ctx, g.roots, g.verifier, input.Root, input.TaskID)
		if err != nil {
			return gate.GateResult{}, malformedGateEvidence(err)
		}
		if permit != nil {
			defer permit.Close()
			if err := permit.Recheck(ctx); err != nil {
				return gate.GateResult{}, malformedGateEvidence(err)
			}
		}
	}
	run := ctx
	var scope *gatecache.Scope
	drained := false
	if managed {
		var cancel context.CancelFunc
		run, cancel = context.WithDeadline(ctx, verificationbudget.Start(ctx).Add(verificationbudget.Maximum))
		defer cancel()
		run, scope = managedCacheContext(run)
		defer func() { scope.Finish(run, drained) }()
	}
	result, err := g.runner.RunLocal(run, g.name, gate.StageOutput{Stage: g.name, Data: input})
	drained = managed && !executor.AttemptDrainFromContext(run).Unknown() && executor.ProcessObservationFailure(err) == nil
	if managed && !drained {
		return gate.GateResult{}, &transport.ProtocolError{Code: transport.ProtocolCodeForbidden, Message: "verification process drain unconfirmed", Details: map[string]any{"error_kind": transport.GateDrainUnconfirmed}}
	}
	if managed && ctx.Err() == nil && run.Err() == context.DeadlineExceeded {
		message := fmt.Sprintf("Verification evaluation timed out after %s", verificationbudget.Maximum)
		result = &gate.GateResult{Diagnostic: "verification timed out", Reason: message, Violations: []gate.Violation{{Type: "environment", Severity: "INFO", Description: message, Remedy: remedy.DefaultForGate(g.Name())}}, Annotations: []any{workflow.ViolationPolicy{ActionClass: workflow.ActionHumanDecision}}}
		err = nil
	}
	if err != nil {
		var invalid *runevidence.InvalidError
		if errors.As(err, &invalid) {
			return gate.GateResult{}, malformedGateEvidence(err)
		}
		return gate.GateResult{}, err
	}
	if result == nil {
		return gate.GateResult{}, fmt.Errorf("gate %s runner returned no result", g.name)
	}
	if permit != nil {
		if err := permit.Recheck(ctx); err != nil {
			return gate.GateResult{}, malformedGateEvidence(err)
		}
	}
	result.GateName = g.name
	return *result, nil
}

// decodeInput preserves typed workflow callers and validates protocol evidence.
// Only an omitted root defaults to the plugin root; invalid input never does.
func (g *runtimeGateAdapter) decodeInput(data any) (coreworker.WorkflowGateInput, error) {
	raw, err := workflowGateEvidenceBytes(data)
	if err != nil {
		return coreworker.WorkflowGateInput{}, err
	}
	input, err := decodeWorkflowGateEvidence(raw, nil)
	if err != nil {
		return input, err
	}
	if input.Root == "" && g.roots == nil {
		input.Root = g.projectRoot
	}
	return input, nil
}

func gateBusy(reason string) error {
	return &transport.ProtocolError{Code: "RESOURCE_EXHAUSTED", Message: reason, Details: map[string]any{"error_kind": transport.GateAdmissionBusy}}
}
func checkGateAdmission(ctx context.Context, limit time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok {
		remaining, required := time.Until(deadline), limit+transport.RequestGrace
		if remaining < required {
			return gateBusy(fmt.Sprintf("verification needs %s, request has %s remaining", required, remaining))
		}
	}
	return nil
}
