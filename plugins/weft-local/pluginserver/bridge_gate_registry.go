package pluginserver

import (
	"context"
	"errors"
	"fmt"
	"os"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/plugins/weft-local/internal/docregions"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/runevidence"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
)

type gateRootContext interface {
	ProjectRoot() string
	ResolveGateRoot(string) (string, error)
}

// buildGateRegistry returns a private registry with plugin-owned root handling.
// Runtime gates keep their project fallback; docs_current also admits supplied
// workspace roots through the plugin's allowlist.
func buildGateRegistry(roots gateRootContext, cache gatecache.Provider, inputs ...runtimepath.Inputs) map[string]gate.Gate {
	if cache == nil {
		cache = func(context.Context, string, string) (gatecache.Paths, error) {
			return gatecache.Paths{}, errors.New("missing managed Go cache provider")
		}
	}
	projectRoot := roots.ProjectRoot()
	merged := make(map[string]gate.Gate, len(localGateRegistry)+3)
	for name, g := range localGateRegistry {
		merged[name] = g
	}
	verifier := coreplugin.LeaseRootBootstrapFromEnvironment(os.Getenv)
	merged[gatecatalog.ScriptRunner] = &scriptRunnerGate{roots: roots, verifier: verifier}
	merged[gatecatalog.DocsCurrent] = &docsCurrentGate{cache: cache, roots: roots, verifier: verifier}
	merged[gatecatalog.Verification] = &runtimeGateAdapter{
		name:        gatecatalog.Verification,
		projectRoot: projectRoot,
		runner:      runtimegates.NewVerificationGateRunner(projectRoot).WithManagedCache(cache),
		roots:       roots,
		verifier:    verifier,
	}
	merged[gatecatalog.AcceptanceCheck] = &runtimeGateAdapter{
		name:          gatecatalog.AcceptanceCheck,
		projectRoot:   projectRoot,
		runner:        runtimegates.NewAcceptanceCheckGateRunner(projectRoot),
		runtimeInputs: inputs,
		roots:         roots, verifier: verifier, cache: cache,
	}
	return merged
}

// admitGateRoot uses the lease permit when supplied and otherwise applies the root allowlist.
func admitGateRoot(ctx context.Context, roots gateRootContext, verifier coreplugin.LeaseRootBootstrap, root, taskID string) (context.Context, string, *coreplugin.LeaseRootPermit, error) {
	if attestation := coreplugin.IncomingLeaseRootContext(ctx); attestation != nil {
		if root == "" || taskID != attestation.TaskID {
			return ctx, "", nil, errors.New("lease_root_mismatch")
		}
		permit, err := verifier.Verify(ctx, *attestation, root)
		if err != nil {
			return ctx, "", nil, err
		}
		return permit.Context(), permit.Root(), permit, nil
	}
	if root == "" {
		root = roots.ProjectRoot()
	}
	admitted, err := roots.ResolveGateRoot(root)
	return ctx, admitted, nil, err
}

type docsCurrentGate struct {
	cache    gatecache.Provider
	roots    gateRootContext
	verifier coreplugin.LeaseRootBootstrap
}

func (g *docsCurrentGate) Name() string        { return gatecatalog.DocsCurrent }
func (g *docsCurrentGate) Type() gate.GateType { return gate.Deterministic }

func (g *docsCurrentGate) Check(ctx context.Context, output gate.StageOutput) (gate.GateResult, error) {
	raw, err := workflowGateEvidenceBytes(output.Data)
	if err != nil {
		return gate.GateResult{}, malformedGateEvidence(err)
	}
	input, err := decodeWorkflowGateEvidence(raw, nil)
	if err != nil {
		return gate.GateResult{}, malformedGateEvidence(err)
	}
	ctx, root, permit, err := admitGateRoot(ctx, g.roots, g.verifier, input.Root, input.TaskID)
	if err != nil {
		return gate.GateResult{}, malformedGateEvidence(err)
	}
	if permit != nil {
		defer permit.Close()
	}
	decision, err := runevidence.Evaluate(ctx, input)
	if err != nil {
		return gate.GateResult{}, malformedGateEvidence(err)
	}
	if decision.Missing || decision.Contradicted {
		return gate.GateResult{GateName: g.Name(), Passed: false, Violations: []gate.Violation{runevidence.MissingViolation(decision)}}, nil
	}
	if permit != nil {
		if err := permit.Recheck(ctx); err != nil {
			return gate.GateResult{}, malformedGateEvidence(err)
		}
	}
	opts := docregions.Options{}
	drained := false
	if decision.Managed {
		var scope *gatecache.Scope
		ctx, scope = managedCacheContext(ctx)
		defer func() { scope.Finish(ctx, drained) }()
		opts.PrepareCache = func() (gatecache.Paths, error) {
			return g.cache(ctx, root, input.WorkspaceSnapshot.ResultRef.RepositoryCommonDir)
		}
	}
	report := docregions.Verify(ctx, root, opts)
	if decision.Managed {
		drained = !executor.AttemptDrainFromContext(ctx).Unknown()
		if !drained {
			return gate.GateResult{}, &transport.ProtocolError{Code: transport.ProtocolCodeForbidden, Message: "documentation process drain unconfirmed", Details: map[string]any{"error_kind": transport.GateDrainUnconfirmed}}
		}
	}
	if permit != nil {
		if err := permit.Recheck(ctx); err != nil {
			return gate.GateResult{}, malformedGateEvidence(err)
		}
	}
	violations := make([]gate.Violation, 0, len(report.Findings))
	for _, finding := range report.Findings {
		description := finding.Description
		if finding.File != "" || finding.ID != "" {
			description = fmt.Sprintf("[file=%s id=%s] %s", finding.File, finding.ID, description)
		}
		if finding.Recommendation != "" {
			description += " Next: " + finding.Recommendation
		}
		violations = append(violations, gate.Violation{
			Type: finding.Code, Description: description, Severity: finding.Severity,
			Remedy: remedy.Agent(fmt.Sprintf(
				"weft gate run docs_current --evidence %s",
				remedy.Quote(fmt.Sprintf(`{"root":%q}`, root)),
			)),
		})
	}
	result := gate.GateResult{Passed: report.ExitCode == docregions.ExitCurrent, GateName: g.Name(), Violations: violations}
	runevidence.LabelStandalone(&result, decision)
	return result, nil
}
