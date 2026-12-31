// Package runcomposition supplies the same execution capabilities to pool and
// ad hoc composition. It does not select a lease or interpret task policy.
package runcomposition

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/google/uuid"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli/workergates"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/plugin"
)

type DaemonRouter interface {
	RouteDaemon(context.Context, *plugin.Request) (*plugin.Response, error)
}

// Capabilities retains the actual objects supplied to both runner paths.
type Capabilities struct {
	ProcessObserverFactory func(context.Context, executor.LeaseBinding) (execproc.ProcessObserver, error)
	omega                  worker.OmegaQuerier
	poolCall               PoolCall
	GateContexts           worker.GateContextValidator
	ArtifactContract       func(context.Context) error
	Gates                  executor.GateRunnerIface
	Prompts                worker.PromptContextExtractor
	retryPolicy            worker.RetryPolicyProvider
	completionQuestion     func(context.Context) (string, error)
}

func (c Capabilities) GateRunner() executor.GateRunnerIface           { return c.Gates }
func (c Capabilities) PromptExtractor() worker.PromptContextExtractor { return c.Prompts }
func NewCapabilities(router *plugin.ComponentRouter) Capabilities {
	gates := newGateAdapter(router)
	call := PoolCallFromRouter(router)
	return Capabilities{
		ProcessObserverFactory: durableProcessObserverFactory(call),
		omega:                  omegaProvider(router),
		poolCall:               call,
		Gates:                  gates,
		GateContexts:           gates,
		Prompts:                PromptExtractor(router),
		retryPolicy:            RetryPolicy(router),
		ArtifactContract:       artifactDeclaration(router),
		completionQuestion:     completionEvidenceQuestion(router),
	}
}
func (c Capabilities) Workflow(reporter executor.TaskSource, factory worker.EngineFactory, provisioner executor.Provisioner) *worker.WorkflowRunner {
	w := worker.NewWorkflowRunner(reporter, factory, provisioner, c.Gates)
	w.SetOmegaQuerier(c.omega)
	w.SetPromptContextExtractor(c.Prompts)
	w.SetGateContextValidator(c.GateContexts)
	w.SetCompletionEvidenceQuestion(c.completionQuestion)
	w.SetRetryPolicyProvider(c.retryPolicy)
	return w
}
func (c Capabilities) ConfigurePool(loop *worker.WorkerLoop) {
	if loop == nil {
		return
	}
	loop.SetOmegaQuerier(c.omega)
	loop.SetPromptContextExtractor(c.Prompts)
	loop.SetGateContextValidator(c.GateContexts)
	loop.SetCompletionEvidenceQuestion(c.completionQuestion)
	loop.SetRetryPolicyProvider(c.retryPolicy)
	if c.poolCall != nil {
		loop.SetRunCapabilityFactory(c.PoolCapabilityFactory(c.poolCall))
	}
}

func completionEvidenceQuestion(router DaemonRouter) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, executor.TerminalDrainBudget)
		defer cancel()
		var out daemon.TaskDispatchConfigResult
		if err := routeWithContext(ctx, router, daemon.MethodTaskDispatchConfig, daemon.TaskDispatchConfigParams{}, &out); err != nil {
			if plugin.IsDaemonRestartRequired(err) {
				return "", err
			}
			return "", nil
		}
		return out.CompletionEvidenceQuestion, nil
	}
}
func PromptExtractor(router *plugin.ComponentRouter) worker.PromptContextExtractor {
	if router != nil && router.HasDaemonProvider() {
		return NewPluginPromptContextBackend(router)
	}
	return worker.DefaultPromptContextExtractor()
}
func GateRunner(router *plugin.ComponentRouter) executor.GateRunnerIface {
	return newGateAdapter(router)
}

func newGateAdapter(router *plugin.ComponentRouter) *workergates.PluginGateRunnerAdapter {
	if router == nil {
		router = plugin.NewComponentRouter(plugin.NewPluginManager())
	}
	adapter := workergates.NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(router))
	// review_clean is defined by the bundled weft-local plugin; record that owner
	// so an evaluated local gate names its serving plugin. An operator's project
	// plugin cannot claim it because the host registers it, never the plugin.
	adapter.RegisterLocalGateWithProvider("review_clean", "weft-local", plugin.NewReviewCleanGateRunner())
	return adapter
}
func route(router DaemonRouter, method string, params any, out any) error {
	return routeWithContext(context.Background(), router, method, params, out)
}

func routeWithContext(ctx context.Context, router DaemonRouter, method string, params any, out any) error {
	if absentDaemonRouter(router) {
		return plugin.MissingCapability("daemon", "daemon capability unavailable for "+method)
	}

	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	resp, err := router.RouteDaemon(ctx, &plugin.Request{Type: plugin.TypeRequest, Component: "daemon", Method: method, Params: raw, RequestID: uuid.NewString()})
	if err != nil {
		return err
	}
	if resp == nil {
		return fmt.Errorf("daemon plugin %s returned nil response", method)
	}
	if resp.Error != nil {
		return resp.Error
	}
	if out == nil || len(resp.Result) == 0 || string(resp.Result) == "null" {
		return nil
	}
	return json.Unmarshal(resp.Result, out)
}

func absentDaemonRouter(router DaemonRouter) bool {
	return router == nil || (reflect.ValueOf(router).Kind() == reflect.Pointer && reflect.ValueOf(router).IsNil())
}
