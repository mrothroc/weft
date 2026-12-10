// daemon_engine.go holds the neutral worker-engine / executor-registry plumbing
// used by the INTERNAL daemon runtime (daemon_runtime.go for the scheduler path,
// daemon_worker.go for the worker path). These helpers used to live in daemon.go
// beside the retired user-facing daemon command; retiring that command noun
// relocated them here. The word "daemon" is the internal component name, which
// survives the user-facing-noun retirement.
package cli

import (
	"context"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/worker"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
)

// DaemonRunner is a function that runs the daemon with the given config and context.
// It blocks until the context is cancelled or the daemon exits.
// This is set by the daemon wiring package; the default returns an error.
var DaemonRunner func(ctx context.Context, cfg *daemon.Config, projectRoot string, inputs runtimepath.Inputs) error

// DaemonCapabilityRegistry provides the capability registry used to check for
// worker backends. Defaults to an empty registry. The daemon wiring package or
// plugins set this during initialization.
var DaemonCapabilityRegistry *capability.Registry

// engineLookPath gates codex/opencode registration on binary availability
// for the worker surface. It is a test seam (replacing the former
// codexLookPath/openCodeLookPath pair): production uses exec.LookPath via
// the nil default inside the adapter factories. Codex and opencode are
// runtime executors (user-installed CLI binaries), not build/test
// dependencies. Registration checks availability on the current host; tests
// can stub this lookup without installing either executor.
var engineLookPath iexecutor.LookPathFunc

// buildWorkerRegistry creates an executor registry for worker mode,
// registering the built-in adapters via the shared builtins.Register (the
// same registration path internal/app uses for the in-process surface) and
// loading the shared catalogue. Declared profiles fail closed; unavailable
// optional built-ins are skipped.
func buildWorkerRegistry(cfg *daemon.Config, projectRoot string, verbosity executor.Verbosity) (*iexecutor.ExecutorRegistry, error) {
	registry := iexecutor.NewExecutorRegistry()
	builtins.Register(registry, builtins.Options{
		Surface:         builtins.SurfaceWorker,
		ProjectRoot:     projectRoot,
		Verbosity:       verbosity,
		SkipPermissions: cfg.Worker.SkipPermissionsEnabled(),
		LookPath:        engineLookPath,
	})

	if err := cfg.LoadExecutorCatalog(registry, daemon.WorkerInventory); err != nil {
		return nil, err
	}
	return registry, nil
}

func executorConfigsFromDaemonConfig(cfg *daemon.Config) []iexecutor.ExecutorConfig {
	if cfg == nil {
		return nil
	}
	return cfg.ExecutorConfigs()
}

// buildEngineFactoryFromRegistry creates an EngineFactory that uses the
// executor registry to create engines. This replaces the hardcoded switch
// and ensures only registered adapters can be used.
func buildEngineFactoryFromRegistry(registry *iexecutor.ExecutorRegistry) worker.EngineFactory {
	return runcomposition.EngineFactoryFromRegistry(registry)
}
func combineInternalEvidence(e []iexecutor.Evidence) string {
	return runcomposition.CombineInternalEvidence(e)
}
func combineAdapterEvidence(e []executor.AdapterEvidence) string {
	return runcomposition.CombineAdapterEvidence(e)
}
