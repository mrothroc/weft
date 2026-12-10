package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/provenance"
)

// initServices creates the neutral process/gate orchestration and protocol
// collaborators that remain host-owned after the SDLC service layer moved fully
// behind plugin subprocesses.

func activeReviewGateTypes(mp *plugin.ManagedPlugin) []string {
	if mp == nil || !mp.ActiveComps["review"] || mp.Discovered.Manifest == nil {
		return nil
	}
	reviewComponent := mp.Discovered.Manifest.Components.Get("review")
	if reviewComponent == nil {
		return nil
	}
	if len(reviewComponent.HandlesGateTypes) > 0 {
		return reviewComponent.HandlesGateTypes
	}
	if raw, ok := reviewComponent.Config["types"]; ok {
		return reviewGateTypes(raw)
	}
	return nil
}

func reviewGateTypes(raw any) []string {
	switch vals := raw.(type) {
	case []any:
		out := make([]string, 0, len(vals))
		for _, v := range vals {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(vals))
		for _, v := range vals {
			if strings.TrimSpace(v) != "" {
				out = append(out, v)
			}
		}
		return out
	default:
		return nil
	}
}

func initServices(projectRoot string, cfg *config.Config, pluginMgr *plugin.PluginManager, componentRouter *plugin.ComponentRouter, processProvider process.ProcessProvider, providerErr error) (serviceBundle, error) {
	disabledPlugins := plugin.DisabledSetFromConfig(cfg.PluginsDisabled)
	gatesDisabled := !hasActivePluginComponents(pluginMgr, disabledPlugins, "gates", "patterns")

	// Load process definition for state machine and orchestration.
	if providerErr != nil {
		slog.Warn("failed to discover bundled process provider for services", "error", providerErr)
	}
	processCtx, processCancel := context.WithTimeout(context.Background(), 5*time.Second)
	processDef, processErr := process.LoadWithProvider(processCtx, projectRoot, RuntimeProcessName(cfg.Process), processProvider)
	processCancel()
	if processErr != nil {
		slog.Warn("failed to load process definition; orchestrator not constructed and host-side code-review gate routing unavailable",
			"error", processErr)
	}

	var orch *process.Orchestrator
	if processDef != nil {
		sm := process.NewStateMachine(processDef)

		preconditions := process.NewPreconditionRegistry()
		gates := process.NewGateRegistry()
		if !gatesDisabled {
			if err := pluginruntime.InitRuntimePreconditions(pluginMgr, disabledPlugins, []string{"gates", "patterns"}, preconditions, pluginruntime.PreconditionConfig{}); err != nil {
				return serviceBundle{}, fmt.Errorf("initialize plugin runtime preconditions: %w", err)
			}
		}
		if !gatesDisabled {
			if err := pluginruntime.InitRuntimeGates(pluginMgr, disabledPlugins, []string{"gates", "patterns"}, gates, processDef.Name); err != nil {
				return serviceBundle{}, fmt.Errorf("initialize plugin runtime gates: %w", err)
			}
		}
		hints := process.NewHintResolver(processDef.Hints)
		for _, mp := range pluginMgr.AllPlugins() {
			if gateTypes := activeReviewGateTypes(mp); len(gateTypes) > 0 {
				gates.RegisterCloudGates(gateTypes...)
			}
		}

		processGateRouter := plugin.NewProcessGateRouter(componentRouter)
		var preconditionRouter process.PreconditionRouter
		if !gatesDisabled {
			preconditionRouter = pluginruntime.NewProtocolPreconditionRouter(componentRouter)
		}

		localGateRunner, localGateErr := pluginruntime.InitLocalGateRunner(pluginMgr, disabledPlugins, []string{"gates", "patterns"}, pluginruntime.LocalGateConfig{
			ProjectRoot:              projectRoot,
			ProcessDefinition:        processDef,
			StochasticVerifierRouter: processGateRouter,
		})
		if localGateErr != nil {
			return serviceBundle{}, fmt.Errorf("initialize plugin local gates: %w", localGateErr)
		}
		if localGateRunner != nil {
			if shouldEnableStochasticACVerifier(processDef) && processGateRouter.HasReviewProvider() {
				slog.Info("stochastic AC verifier enabled",
					"process", processDef.Name,
					"reason", "gates.acceptance_check.stochastic configured")
			}
		}

		profileRegistry, err := loadExecutorRegistry(projectRoot)
		if err != nil {
			return serviceBundle{}, fmt.Errorf("initialize executor profiles: %w", err)
		}
		orch, processErr = process.NewOrchestratorFromDeps(process.OrchestratorDeps{
			Def:                processDef,
			SM:                 sm,
			Preconditions:      preconditions,
			Gates:              gates,
			Hints:              hints,
			GateRouter:         processGateRouter,
			LocalGateRunner:    localGateRunner,
			PreconditionRouter: preconditionRouter,
			ExecutorLister:     &registryLister{registry: profileRegistry},
		})
		if processErr != nil {
			return serviceBundle{}, fmt.Errorf("construct orchestrator: %w", processErr)
		}
	}

	// The dispatch hydrator routes over the plugin daemon protocol
	// (hydrate_task) to build a task's quest spec at enqueue time. It is a
	// DISPATCH essential, not a gate collaborator, so it is wired on plugin
	// daemon reachability (componentRouter presence) — NOT on gate availability.
	// In cloud mode the installed plugin serves gates remotely and owns patterns,
	// but no single plugin owns both gates and patterns (gatesDisabled=true);
	// gating the hydrator on !gatesDisabled left it nil and SIGSEGV'd task-id
	// dispatch. The constructor
	// returns nil for a nil router, so local/no-plugin runtimes still yield nil
	// (the enqueue handler then fails closed with a clear error).
	daemonRouter, bindingErr := ResolveDaemonRouting(componentRouter)
	if bindingErr != nil {
		return serviceBundle{}, bindingErr
	}
	hydrator := pluginruntime.NewProtocolHydrator(daemonRouter)

	// The dispatch prerequisite policy routes over the plugin daemon protocol
	// (prerequisite_check) to decide whether an existing task may begin at enqueue
	// time. Like the hydrator it is a DISPATCH essential, not a gate collaborator,
	// so it is wired on plugin daemon reachability (componentRouter presence) —
	// NOT on gate availability. In cloud mode the installed plugin serves gates
	// remotely and owns patterns, but no single plugin owns both gates and patterns
	// (gatesDisabled=true); gating the policy on !gatesDisabled left it nil, so the
	// enqueue path SKIPPED prerequisite enforcement (fail-open) — or, under the
	// enqueue fail-closed guard, rejected every existing-task dispatch. The active
	// daemon provider (weft-local or the installed cloud plugin) serves a real
	// enforcing prerequisite_check handler, so router presence correctly signals
	// enforcement capability; a router-present-but-method-absent misconfiguration
	// surfaces as a routing error at dispatch and fails closed, never open. The constructor
	// returns nil for a nil router, so local/no-plugin runtimes still yield nil.
	prereqPolicy := pluginruntime.NewProtocolPrerequisitePolicy(daemonRouter)

	// Provenance status is now served through the active plugin's daemon
	// protocol surface instead of the host constructing the SDLC reporter
	// in-process. Wired into AuthTool + DaemonTool from app.go after both
	// tools are constructed. Stays nil when gatesDisabled, preserving the
	// legacy status output shape.
	var provenanceReporter provenance.ProvenanceReporter
	if !gatesDisabled {
		provenanceReporter = pluginruntime.NewProtocolProvenanceReporter(daemonRouter)
	}

	resourceProvider := &plugin.ResourceRouterAdapter{Router: daemonRouter}
	knowledgeSearch := pluginruntime.KnowledgeSearchFromResourceProvider(resourceProvider)

	// The dispatch lifecycle routes over the plugin daemon protocol
	// (task_project_process_name, task_get) to resolve a task's project workflow
	// at enqueue time. Like the hydrator it is a DISPATCH essential, not a gate
	// collaborator: gating it on !gatesDisabled left it nil in cloud mode, so
	// workflow resolution bypassed the active daemon provider and fell through to
	// the global default. Wire it on plugin daemon reachability; the constructor
	// returns nil for a nil router.
	dispatchLifecycle := guardDispatchLifecycle(daemonRouter)
	dispatchDeps := mcp.DispatchDeps{
		Lifecycle:       dispatchLifecycle,
		Hydrator:        hydrator,
		KnowledgeSearch: knowledgeSearch,
	}

	// The work-session beginner opens the dispatch audit row at enqueue time. It
	// is a DISPATCH collaborator, not a gate collaborator: gating it on
	// !gatesDisabled dropped the audit trail in cloud mode. Wire it on plugin
	// daemon reachability like the other dispatch essentials; the active daemon
	// provider (weft-local or cloud) serves work_session_begin/end and, when no
	// session store is configured, returns a benign empty session id rather than
	// erroring, so wiring it never rejects dispatch. The constructor returns nil
	// for a nil router.
	sessionBeginner := pluginruntime.NewProtocolWorkSessionBeginner(daemonRouter)

	return serviceBundle{
		dispatchDeps:       dispatchDeps,
		sessionBeginner:    sessionBeginner,
		prereqPolicy:       prereqPolicy,
		hasCodeReviewGate:  orch != nil,
		provenanceReporter: provenanceReporter,
	}, nil
}

// shouldEnableStochasticACVerifier reports whether the resolved
// workflow definition opts in to the stochastic LLM-based AC verifier.
// The opt-in is expressed in the existing gates.acceptance_check
// stanza: any non-empty `stochastic:` provider list activates it.
// Returns false for nil definitions, missing stanzas, or empty lists —
// preserving the deterministic-only default behavior.
func shouldEnableStochasticACVerifier(def *process.ProcessDefinition) bool {
	if def == nil {
		return false
	}
	gc, ok := def.Gates["acceptance_check"]
	if !ok {
		return false
	}
	return len(gc.Stochastic) > 0
}

// hasActivePluginComponents reports whether SOME single non-disabled plugin
// owns ALL of the named components. It delegates to
// pluginruntime.EligibleOwner so the ownership-resolution semantics
// (OwnerForComponent-first, ActivePlugins fallback) cannot drift between
// the host services layer and the plugin runtime.
func hasActivePluginComponents(pluginMgr *plugin.PluginManager, disabled map[string]struct{}, components ...string) bool {
	return pluginruntime.EligibleOwner(pluginMgr, disabled, components) != ""
}
