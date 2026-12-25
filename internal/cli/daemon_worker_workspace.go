package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	public "wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/core/executor"
	coreplugin "wefthq.dev/weft/core/plugin"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/workerlabels"
)

// WorkerWorkspaceReason identifies a workspace admission refusal independently
// of its diagnostic wording.
type WorkerWorkspaceReason string

const (
	workspaceUnknownShape         WorkerWorkspaceReason = "unknown_worker_shape"
	workspaceWorktreeSource       WorkerWorkspaceReason = "worktree_requires_persistent_git_root"
	workspaceDedicatedRoot        WorkerWorkspaceReason = "dedicated_requires_persistent_root"
	workspaceDedicatedConcurrency WorkerWorkspaceReason = "dedicated_requires_single_concurrency"
	workspaceSourceNotGit         WorkerWorkspaceReason = "persistent_source_not_git"
	workspaceHeadUnavailable      WorkerWorkspaceReason = "managed_source_head_unavailable"
	workspaceRuntimeUnavailable   WorkerWorkspaceReason = "managed_runtime_unavailable"
	workspaceManagedRequired      WorkerWorkspaceReason = "lease_workspace_provisioner_required"
	workspaceProviderUnavailable  WorkerWorkspaceReason = "workspace_provisioner_unavailable"
)

// WorkerWorkspaceError refuses startup without substituting a different mode.
// Cause retains source/runtime diagnostics, including cancellation.
type WorkerWorkspaceError struct {
	Policy string
	Shape  string
	Reason WorkerWorkspaceReason
	Detail string
	Remedy string
	Cause  error
}

func (*WorkerWorkspaceError) Code() string { return "WORKER_WORKSPACE_REFUSED" }
func (e *WorkerWorkspaceError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}
func (e *WorkerWorkspaceError) Error() string {
	detail := e.Detail
	if e.Cause != nil {
		detail += ": " + e.Cause.Error()
	}
	return fmt.Sprintf("%s: workspace_policy=%q shape=%q reason=%s: %s; remedy: %s", e.Code(), e.Policy, e.Shape, e.Reason, detail, e.Remedy)
}

func workspaceRefusal(policy, shape string, reason WorkerWorkspaceReason, detail, remedy string, cause error) error {
	return &WorkerWorkspaceError{Policy: policy, Shape: shape, Reason: reason, Detail: detail, Remedy: remedy, Cause: cause}
}

type workerWorkspaceKind uint8

const (
	workspaceManaged workerWorkspaceKind = iota
	workspaceTmpdir
	workspaceProjectRoot
)

func (k workerWorkspaceKind) String() string {
	switch k {
	case workspaceManaged:
		return public.ExternalEffectWorkspaceManaged
	case workspaceTmpdir:
		return public.ExternalEffectWorkspaceTmpdir
	case workspaceProjectRoot:
		return public.ExternalEffectWorkspaceProject
	default:
		return "unknown"
	}
}

type workerWorkspacePlan struct {
	kind     workerWorkspaceKind
	policy   string
	labels   map[string]string
	fleetGit *fleetGitWorkspaceInput
}

// fleetGitWorkspaceInput is the worker's fleet Git configuration. Each lease
// supplies its own descriptor through TaskLease.FleetGit.
type fleetGitWorkspaceInput struct {
	config executor.FleetGitConfig
}

func (p workerWorkspacePlan) refuse(reason WorkerWorkspaceReason, detail, remedy string, cause error) error {
	return workspaceRefusal(p.policy, p.labels[workerlabels.LabelShape], reason, detail, remedy, cause)
}

// resolveWorkerWorkspacePolicy is the only policy/shape/concurrency matrix.
// Shared preserves today's behavior; on persistent roots it coincides with worktree.
func resolveWorkerWorkspacePolicy(policy, shape string, maxConcurrent int) (workerWorkspaceKind, error) {
	if err := daemon.ValidateWorkspacePolicy(policy); err != nil {
		return 0, err
	}
	if shape != workerlabels.ShapePersistentProject && shape != workerlabels.ShapeEphemeralSandbox {
		return 0, workspaceRefusal(policy, shape, workspaceUnknownShape, "worker shape is unknown", "repair label derivation to a supported shape before startup", nil)
	}
	switch policy {
	case daemon.WorkspacePolicyShared:
		if shape == workerlabels.ShapeEphemeralSandbox {
			return workspaceTmpdir, nil
		}
		return workspaceManaged, nil
	case daemon.WorkspacePolicyWorktree:
		if shape == workerlabels.ShapeEphemeralSandbox {
			return 0, workspaceRefusal(policy, shape, workspaceWorktreeSource, "worktree is unsupported on an ephemeral sandbox", "start from a committed Git root with worktree, or use shared for the existing sandbox behavior", nil)
		}
		return workspaceManaged, nil
	default: // Dedicated; membership was validated above.
		if shape == workerlabels.ShapeEphemeralSandbox {
			return 0, workspaceRefusal(policy, shape, workspaceDedicatedRoot, "dedicated requires max_concurrent == 1 and a persistent project root", "start from a Git project root with dedicated and cap 1, or use shared for sandbox behavior", nil)
		}
		if maxConcurrent != 1 {
			return 0, workspaceRefusal(policy, shape, workspaceDedicatedConcurrency, fmt.Sprintf("dedicated requires max_concurrent == 1, got %d", maxConcurrent), "set max_concurrent and executor caps to 1", nil)
		}
		return workspaceProjectRoot, nil
	}
}

// validateWorkerStartupConfig is shared by config preflight and execution setup.
// Policy admission precedes full validation so dedicated refusals retain their type.
func validateWorkerStartupConfig(cfg *daemon.Config, root string) (workerWorkspacePlan, error) {
	if cfg == nil {
		return workerWorkspacePlan{}, errors.New("invalid daemon config: configuration is nil")
	}
	labels := workerlabels.SelfHostedRegistrationLabels(root, observedLaunchMode())
	kind, err := resolveWorkerWorkspacePolicy(cfg.WorkspacePolicy, labels[workerlabels.LabelShape], cfg.MaxConcurrent)
	if err != nil {
		return workerWorkspacePlan{}, fmt.Errorf("select worker workspace: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return workerWorkspacePlan{}, fmt.Errorf("invalid daemon config: %w", err)
	}
	return workerWorkspacePlan{kind: kind, policy: cfg.WorkspacePolicy, labels: labels}, nil
}

// Only ephemeral profiles need this optional local execution capability.
func attachWorkerLeaseRootRegistry(ctx context.Context, shape string) (context.Context, func(), error) {
	if shape != workerlabels.ShapeEphemeralSandbox {
		return ctx, func() {}, nil
	}
	registry, err := plugin.NewLeaseRootRegistry()
	if err != nil {
		return nil, nil, err
	}
	return coreplugin.WithLeaseRootRegistrar(ctx, registry), registry.Close, nil
}

func resolveWorkerSource(projectRoot string) (string, error) {
	if projectRoot == "" {
		return "", errors.New("worker workspace requires a source checkout")
	}
	cmd := exec.Command("git", "-C", projectRoot, "rev-parse", "--show-toplevel")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("resolve worker source checkout: %w: %s", err, redaction.SanitizeDiagnostic(stderr.String()))
	}
	source, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil {
		return "", fmt.Errorf("canonicalize worker source checkout: %w", err)
	}
	return source, nil
}

func buildWorkerProvisioner(ctx context.Context, plan workerWorkspacePlan, supplied ...runtimepath.ProcessInputs) (executor.Provisioner, error) {
	if plan.fleetGit != nil {
		if err := context.Cause(ctx); err != nil {
			return nil, err
		}
		if plan.kind != workspaceManaged {
			return nil, plan.refuse(workspaceManagedRequired, "fleet Git requires a managed worktree", "select the fleet worktree profile", nil)
		}
		return buildManagedWorkerProvisioner(ctx, plan, "", supplied...)
	}
	if plan.kind == workspaceTmpdir {
		// The runtime layout has one composition reader; it dispatches here.
		return buildManagedWorkerProvisioner(ctx, plan, "", supplied...)
	}
	root := plan.labels[coreworker.ProjectRootLabel]
	source, err := resolveWorkerSource(root)
	if err != nil {
		return nil, plan.refuse(workspaceSourceNotGit, "persistent source is not a usable Git checkout", "repair its Git metadata or select the correct Git project root", err)
	}
	if plan.kind == workspaceProjectRoot {
		return coreworker.NewPersistentProjectProvisioner(root), nil
	}
	return buildManagedWorkerProvisioner(ctx, plan, source, supplied...)
}

// buildTmpdirWorkerProvisioner allocates each lease under the worker runtime
// root's private tmpdir root, which the worker registers so acquisition can
// record the exact allocation of a run that later dies without reporting.
func buildTmpdirWorkerProvisioner(plan workerWorkspacePlan, layout runtimepath.Layout) (executor.Provisioner, error) {
	err := runtimepath.EnsureRoot(layout)
	if err == nil {
		err = runtimepath.EnsurePrivateDirectory(layout.TmpdirAllocations())
	}
	if err != nil {
		return nil, plan.refuse(workspaceRuntimeUnavailable, "resolve tmpdir worker allocation root", "set WEFT_RUNTIME_DIR to a valid private location", err)
	}
	provider, err := executor.NewPrivateTmpdirProvisioner(layout.TmpdirAllocations())
	if err != nil {
		return nil, plan.refuse(workspaceProviderUnavailable, "selected provisioner construction failed", "repair the named construction prerequisite and restart", err)
	}
	return provider, nil
}

func buildFleetGitWorkerProvisioner(plan workerWorkspacePlan, layout runtimepath.Layout) (executor.Provisioner, error) {
	if err := runtimepath.ValidateDescendant(layout, layout.FleetGitCache()); err != nil {
		return nil, plan.refuse(workspaceRuntimeUnavailable, "resolve fleet Git cache", "use a real private directory under the worker runtime root", err)
	}
	config := plan.fleetGit.config
	config.CacheRoot = layout.FleetGitCache()
	provider, err := executor.NewFleetGitWorktreeProvisioner(layout.Workspaces(), config)
	if err != nil {
		return nil, plan.refuse(workspaceProviderUnavailable, "fleet Git workspace construction failed", "check the worker fleet Git configuration", err)
	}
	return runtimepath.OwnManagedProvisioner(layout, provider), nil
}

// buildManagedWorkerProvisioner is the one composition reader of the worker
// runtime layout; it builds every provisioner that allocates under it.
func buildManagedWorkerProvisioner(ctx context.Context, plan workerWorkspacePlan, source string, supplied ...runtimepath.ProcessInputs) (executor.Provisioner, error) {
	var layout runtimepath.Layout
	var err error
	if len(supplied) > 0 {
		layout, err = supplied[0].Paths.Layout()
	} else {
		layout, err = runtimepath.Current()
	}
	if err != nil {
		return nil, plan.refuse(workspaceRuntimeUnavailable, "resolve managed worker runtime base", "set WEFT_RUNTIME_DIR to a valid private location outside the source and Git common directory", err)
	}
	if plan.fleetGit != nil {
		return buildFleetGitWorkerProvisioner(plan, layout)
	}
	if plan.kind == workspaceTmpdir {
		return buildTmpdirWorkerProvisioner(plan, layout)
	}
	common, err := executor.WorktreeCommonDirectory(context.Background(), source)
	if err != nil {
		return nil, plan.refuse(workspaceSourceNotGit, "resolve managed worker Git common directory", "repair its Git metadata or select the correct Git project root", err)
	}
	for _, location := range []string{layout.Workspaces(), layout.PruneReports(), layout.Root} {
		if err := executor.ValidateManagedWorktreeLocation(source, common, location); err != nil {
			return nil, plan.refuse(workspaceRuntimeUnavailable, "refusing managed worker startup", "set WEFT_RUNTIME_DIR to a valid private location outside the source and Git common directory", err)
		}
	}
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: layout.Workspaces(), SourceRoot: source})
	if err != nil {
		return nil, plan.refuse(workspaceProviderUnavailable, "selected provisioner construction failed", "repair the named construction prerequisite and restart", err)
	}
	managed, err := validateManagedWorkerProvisioner(ctx, plan.labels[coreworker.ProjectRootLabel], provider)
	if err != nil {
		reason, remedy := workspaceHeadUnavailable, "supply a readable committed HEAD; create an initial commit only if the repository is unborn"
		if errors.Is(err, errLeaseWorkspaceRequired) {
			reason, remedy = workspaceManagedRequired, "restore a build providing the managed per-lease provisioner"
		}
		return nil, plan.refuse(reason, "managed workspace admission failed", remedy, err)
	}
	return runtimepath.OwnManagedProvisioner(layout, managed), nil
}

var errLeaseWorkspaceRequired = errors.New("requires a lease-managed workspace provisioner")

func validateManagedWorkerProvisioner(ctx context.Context, source string, provisioner executor.Provisioner) (executor.LeaseWorkspaceProvisioner, error) {
	managed, ok := provisioner.(executor.LeaseWorkspaceProvisioner)
	if !ok {
		return nil, fmt.Errorf("persistent worker source %q %w", source, errLeaseWorkspaceRequired)
	}
	if _, err := executor.ResolveManagedSourceHead(ctx, source); err != nil {
		hint := ""
		if unborn, probeErr := executor.ManagedSourceHeadUnborn(ctx, source); probeErr == nil && unborn {
			hint = "; the repository needs at least one commit"
		}
		return nil, fmt.Errorf("cannot resolve HEAD of %s: %w%s", source, err, hint)
	}
	return managed, nil
}

// Workspace kind describes the selected provisioner. The drain profile is
// included only when the provider uses the drain policy.
func declaredWorkerWorkspaceIdentity(identity coreworker.WorkerIdentity, kind workerWorkspaceKind, p executor.Provisioner, policy executor.ProcessDrainPolicy) (coreworker.WorkerIdentity, error) {
	profile := public.ProcessDrainWorkspaceLeaseIsolated
	switch kind {
	case workspaceProjectRoot:
		if _, ok := p.(*coreworker.PersistentProjectProvisioner); !ok {
			return identity, workspaceRefusal("", "", workspaceProviderUnavailable, "selected workspace profile does not match provisioner", public.ProcessWorkspaceReuseRemedy, nil)
		}
		profile = public.ProcessDrainWorkspacePersistentRoot
	case workspaceManaged:
		if _, ok := p.(executor.LeaseWorkspaceProvisioner); !ok {
			return identity, workspaceRefusal("", "", workspaceManagedRequired, "selected workspace profile does not match provisioner", public.ProcessWorkspaceReuseRemedy, nil)
		}
	case workspaceTmpdir:
		if reflect.TypeOf(p) != reflect.TypeOf(executor.NewTmpdirProvisioner()) {
			return identity, workspaceRefusal("", "", workspaceProviderUnavailable, "selected workspace profile does not match provisioner", public.ProcessWorkspaceReuseRemedy, nil)
		}
	default:
		return identity, workspaceRefusal("", "", workspaceUnknownShape, "selected workspace profile is unknown", public.ProcessWorkspaceReuseRemedy, nil)
	}
	labels := make(map[string]string, len(identity.Labels)+2)
	for key, value := range identity.Labels {
		labels[key] = value
	}
	labels[public.StageOverrideLabel] = "v1"
	delete(labels, public.RunContinuationLabel)
	if _, ok := p.(executor.ManagedStartProvisioner); ok && kind == workspaceManaged && !executor.RequiresFleetPublication(p) {
		// Local candidate only. Registration also requires the selected provider.
		labels[public.RunContinuationLabel] = "v1"
	}
	labels[public.ExternalEffectWorkspaceKindLabel] = kind.String()
	delete(labels, public.ExternalEffectRuntimeLocatorLabel)
	if managed, ok := p.(interface{ ManagedWorktreeBase() string }); kind == workspaceManaged && ok {
		if base := managed.ManagedWorktreeBase(); base != "" {
			labels[public.ExternalEffectRuntimeLocatorLabel] = base
		}
	}
	if allocating, ok := p.(interface{ TmpdirAllocationRoot() string }); kind == workspaceTmpdir && ok {
		if root := allocating.TmpdirAllocationRoot(); root != "" {
			labels[public.ExternalEffectRuntimeLocatorLabel] = root
		}
	}
	if policy.HoldsUnknown {
		labels[public.ProcessDrainWorkspaceLabel] = profile
	}
	identity.Labels = labels
	return identity, nil
}

func bindWorkerWorkspaceAdmission(p executor.Provisioner, identity coreworker.WorkerIdentity, policy executor.ProcessDrainPolicy, reporter executor.TaskSource) (executor.Provisioner, error) {
	if !policy.HoldsUnknown {
		return p, nil
	}
	captured, ok := reporter.(executor.ProcessDrainPolicyProvider)
	if !ok || captured.ProcessDrainPolicy() != policy {
		return nil, workspaceRefusal("", "", workspaceProviderUnavailable, "workspace admission binding changed", public.ProcessWorkspaceReuseRemedy, nil)
	}
	persistent, ok := p.(*coreworker.PersistentProjectProvisioner)
	if !ok {
		return p, nil
	}
	if identity.Labels[public.ProcessDrainWorkspaceLabel] != public.ProcessDrainWorkspacePersistentRoot {
		return nil, workspaceRefusal("", "", workspaceProviderUnavailable, "persistent workspace has no declared admission profile", public.ProcessWorkspaceReuseRemedy, nil)
	}
	return persistent.WithRequiredAdmission(func(ctx context.Context, opts executor.ProvisionOpts) error {
		binding, ok := executor.LeaseBindingFromContext(ctx)
		if !ok || binding.TaskID != opts.TaskID || binding.Run.RunID != opts.RunID || binding.Lease != opts.Lease || binding.ExecutionID == "" || binding.TaskID == "" || binding.Run.RunID == "" || binding.Lease.Generation == "" || binding.Lease.Token == "" {
			return workspaceRefusal("", "", WorkerWorkspaceReason(public.ErrorKindProcessWorkspaceReuseUnproven), "persistent workspace requires the original acquisition binding", public.ProcessWorkspaceReuseRemedy, nil)
		}
		return reporter.AckTask(ctx, binding.Lease.Token)
	})
}

type safeWorkspaceAdmissionCause struct{ err error }

func (*safeWorkspaceAdmissionCause) Error() string {
	return "provider refused retained workspace reuse"
}
func (e *safeWorkspaceAdmissionCause) Unwrap() error { return e.err }
