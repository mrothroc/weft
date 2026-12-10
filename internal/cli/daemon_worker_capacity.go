package cli

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"wefthq.dev/weft/internal/redaction"

	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/worker/workerscope"
)

type workerExecution struct {
	registry           *iexecutor.ExecutorRegistry
	provisioner        executor.Provisioner
	workspaceKind      workerWorkspaceKind
	identity           coreworker.WorkerIdentity
	globalLimit        int
	configuredCapacity int
	executorLimits     []string
	limitingReason     string
}

// prepareWorkerExecution is the shared authority for admission and registration.
// Admission precedes leasing, so every available executor must fit the lease cap.
func prepareWorkerExecution(ctx context.Context, cfg *daemon.Config, root, presetWorkerID string, verbosity executor.Verbosity) (workerExecution, error) {
	if err := workerscope.RefuseProductionIdentity(presetWorkerID); err != nil {
		return workerExecution{}, err
	}
	plan, err := validateWorkerStartupConfig(cfg, root)
	if err != nil {
		return workerExecution{}, err
	}
	registry, err := buildWorkerRegistry(cfg, root, verbosity)
	if err != nil {
		return workerExecution{}, err
	}
	infos := registry.List()
	if len(infos) == 0 {
		return workerExecution{}, fmt.Errorf("worker has no available executors; check daemon.yaml executor definitions and required binaries on PATH")
	}
	slices.SortFunc(infos, func(a, b iexecutor.ExecutorInfo) int {
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return 0
	})
	configuredCapacity := cfg.MaxConcurrent
	var engines, limits []string
	reason := "global_limit"
	for _, info := range infos {
		engines = append(engines, info.Name)
		limits = append(limits, fmt.Sprintf("%s=%d", info.Name, info.MaxConcurrent))
		if info.MaxConcurrent < configuredCapacity {
			reason = "executor_limit:" + info.Name
		}
		configuredCapacity = min(configuredCapacity, info.MaxConcurrent)
	}
	labels := plan.labels
	provisioner, err := buildWorkerProvisioner(ctx, plan)
	if err != nil {
		return workerExecution{}, fmt.Errorf("select worker workspace: %w", err)
	}
	id := presetWorkerID
	if id == "" {
		id, err = workerID()
		if err != nil {
			return workerExecution{}, err
		}
	}
	_, err = redaction.Environment(os.Environ())
	if err != nil {
		return workerExecution{}, err
	}
	return workerExecution{
		registry: registry, provisioner: provisioner, workspaceKind: plan.kind,
		identity:    coreworker.WorkerIdentity{WorkerID: id, Engines: engines, MaxParallel: configuredCapacity, Version: "1.0", Labels: labels, CompletionEvidenceVersions: workerCompletionEvidenceVersions(infos)},
		globalLimit: cfg.MaxConcurrent, configuredCapacity: configuredCapacity, executorLimits: limits, limitingReason: reason,
	}, nil
}

func (setup workerExecution) logCapacity() {
	fields := []any{"global_max_concurrent", setup.globalLimit, "available_executor_limits", setup.executorLimits, "configured_capacity", setup.configuredCapacity, "max_parallel", setup.identity.MaxParallel, "limiting_reason", setup.limitingReason}
	slog.Info("worker concurrency configured", fields...)
}

// Advertise the configured profile name, including aliases of the pi adapter.
func workerCompletionEvidenceVersions(infos []iexecutor.ExecutorInfo) map[string][]int {
	var versions map[string][]int
	for _, info := range infos {
		if info.Adapter == "pi" {
			if versions == nil {
				versions = make(map[string][]int)
			}
			versions[info.Name] = []int{executor.ExecutionEvidenceVersion}
		}
	}
	return versions
}
