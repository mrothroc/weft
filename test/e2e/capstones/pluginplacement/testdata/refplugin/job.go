//go:build unix

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/runstate"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
)

const fixtureLeaseTimeout = 5 * time.Minute

// job is one provider-side execution of an accepted admission.
type job struct {
	provider *provider
	key      string
	run      *Run
	request  daemonproto.PlacementEnqueueRequest
	upload   daemonproto.WorkspaceUploadRequest
	lease    executor.LeaseRef
}

// runJob is the detached job process: it reads the staged admission, runs it,
// and records the terminal receipt for placement_terminal_receipt to serve.
func runJob(key string) error {
	p, err := newProvider()
	if err != nil {
		return err
	}
	var snapshot Run
	if err := p.update(key, func(r *Run) { snapshot = *r }); err != nil {
		return err
	}
	if snapshot.Upload == nil || snapshot.UploadReturnedAt.IsZero() {
		return errors.New("job started before its upload was recorded")
	}
	_, request, err := daemonproto.DecodePlacementEnqueueParams(snapshot.Request, descriptor())
	if err != nil {
		return err
	}
	j := &job{provider: p, key: key, run: &snapshot, request: request, upload: snapshot.Upload.WorkspaceUploadRequest}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	terminal, runErr := j.execute(ctx)
	return errors.Join(runErr, p.update(key, func(r *Run) {
		r.States, r.Reports, r.Terminal = snapshot.States, snapshot.Reports, terminal
		if runErr != nil {
			r.RunError = runErr.Error()
		}
		if terminal != nil {
			r.TerminalAt = time.Now().UTC()
		}
	}))
}

func (j *job) execute(ctx context.Context) (*daemonproto.PlacementTerminalReceiptResult, error) {
	lease, err := j.acquire()
	if err != nil {
		return nil, err
	}
	profile := executor.NewPlacementExecutionProfile(executor.PlacementExecutionCapabilities{
		Name: placementName, ExecutionSettingsVersion: executor.ExecutionSettingsVersion, RunStateVersion: 1,
		DelegatedGatesVersion: 1, ManagedWorkspace: true, CompletionPolicy: executor.CompletionProviderReported,
		WorkerBindingVersion: daemonproto.WorkerRunContractVersion,
	})
	provisioner, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
		BaseDir: filepath.Join(j.provider.dir, "workspaces"), SourceRoot: j.upload.SourceRoot, StartCommit: j.upload.SourceRef,
	})
	if err != nil {
		return nil, err
	}
	// The same registration the local worker uses: adapter factories, then the
	// executor catalogue from the source project's daemon configuration.
	cfg, err := daemon.LoadConfig(j.upload.SourceRoot)
	if err != nil {
		return nil, err
	}
	registry := iexecutor.NewExecutorRegistry()
	builtins.Register(registry, builtins.Options{Surface: builtins.SurfaceWorker, ProjectRoot: j.upload.SourceRoot})
	if err := cfg.LoadExecutorCatalog(registry, daemon.WorkerInventory); err != nil {
		return nil, err
	}
	engines := runcomposition.EngineFactoryFromRegistry(registry)
	reporter := &fixtureReporter{job: j}
	gates := fixtureGates{}
	config := worker.RunOnceConfig{
		PlacementExecutionProfile: profile, ExecutionSettingsVersion: executor.ExecutionSettingsVersion,
		Reporter: reporter, Provisioner: provisioner, EngineFactory: engines, Gates: gates,
	}
	if lease.Workflow != nil {
		config.Workflow = worker.NewWorkflowRunner(reporter, engines, provisioner, gates)
		if config.RunStates, err = j.runStates(ctx, lease); err != nil {
			return nil, err
		}
	}
	j.run.Launches++
	launch := *j.run
	if err := j.provider.update(j.key, func(r *Run) {
		r.Launches, r.Acquisitions, r.LaunchedAt = launch.Launches, launch.Acquisitions, time.Now().UTC()
	}); err != nil {
		return nil, err
	}
	observation, runErr := worker.NewRunOnceExecutor(config).RunOnce(ctx, worker.RunInput{
		Lease: lease, Authority: fixtureAuthority{job: j}, RenewalCadence: 10 * time.Second, NextSequence: 1,
	})
	params := daemonproto.PlacementTerminalReceiptParams{RunAdmission: j.run.Accepted.RunAdmission, AdmissionKey: j.run.Accepted.AdmissionKey, DedupNamespaceID: j.run.Accepted.DedupNamespaceID}
	for _, receipt := range observation.Events {
		if receipt.Event == nil || receipt.Event.Kind != "terminal_outcome" {
			continue
		}
		copy := receipt
		result := &daemonproto.PlacementTerminalReceiptResult{PlacementTerminalReceiptParams: params, Receipt: &copy}
		if observation.Terminal.Kind == executor.TerminalReportComplete {
			result.ReportedResult = executor.ProviderResultExplicitEmpty
		}
		return result, runErr
	}
	return nil, errors.Join(errors.New("run produced no terminal receipt"), runErr)
}

// acquire mints the provider's own lease for the accepted run.
func (j *job) acquire() (executor.TaskLease, error) {
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return executor.TaskLease{}, err
	}
	j.lease = executor.LeaseRef{Token: hex.EncodeToString(token), Generation: "1"}
	admission := j.run.Accepted.RunAdmission
	binding := executor.RunBinding{
		RunID: admission.RunID, ProviderAdmissionKey: j.run.Accepted.AdmissionKey, Attempt: 1,
		DispatchedAt: admission.DispatchedAt, Placement: admission.Placement, Lease: j.lease,
	}
	if err := binding.Validate(); err != nil {
		return executor.TaskLease{}, err
	}
	j.run.Acquisitions = append(j.run.Acquisitions, binding)
	timeout := 10 * time.Minute
	if j.request.Contract.ExecutionTimeout != "" {
		parsed, err := time.ParseDuration(j.request.Contract.ExecutionTimeout)
		if err != nil {
			return executor.TaskLease{}, fmt.Errorf("execution timeout: %w", err)
		}
		timeout = parsed
	}
	c := j.request.Contract
	return executor.TaskLease{
		Run: binding, LeaseToken: j.lease.Token, LeaseGeneration: j.lease.Generation,
		ExecutionID: "ref-edge:" + admission.RunID, TaskID: j.request.TaskID, TaskSpec: json.RawMessage(j.request.TaskSpec),
		RequiredEngine: j.request.RequiredEngine, LeaseTimeout: fixtureLeaseTimeout, Workflow: j.request.Workflow,
		Contract: executor.TaskContract{
			ExecutionSettingsVersion: c.ExecutionSettingsVersion, ExecutorOptions: c.ExecutorOptions, ExecutorDefaults: c.ExecutorDefaults,
			ExecutionTimeout: timeout, RevisionBudget: c.RevisionBudget, GateNames: c.GateNames, WorkspaceMode: "worktree", Model: c.Model,
		},
	}, nil
}

// runStates opens the provider's own run-state store under the fixture authority.
func (j *job) runStates(ctx context.Context, lease executor.TaskLease) (executor.RunStateStore, error) {
	def, err := process.ParseProcessYAML([]byte(lease.Workflow.ProcessYAML))
	if err != nil {
		return nil, err
	}
	store := runstate.New(filepath.Join(j.provider.dir, "runstate.db"))
	if err := store.Initialize(ctx); err != nil {
		return nil, err
	}
	scope := executor.RunStateContext{
		ScopeID: j.upload.SourceRoot, Subject: executor.RunStateSubject{Owner: "ref-edge", Store: "ref-edge-runstate", TaskRef: lease.TaskID},
		AuthorRef: "ref-edge", ExecutionID: lease.ExecutionID, Run: lease.Run,
		Workflow: executor.RunStateWorkflow{Name: def.Name, Version: def.Version, SHA256: j.request.WorkflowSHA256},
	}
	authority := executor.MutationAuthorityFunc(func(ctx context.Context, op executor.RunStateOperation, commit executor.RunStateCommit) error {
		if !op.Binding.Equal(lease.Run) || op.Digest == "" {
			return executor.ErrContinuityBindingMismatch
		}
		return commit(ctx, func(context.Context) error { return j.active(op.Binding.Lease) })
	})
	return runstate.NewWriter(store, scope, authority, nil)
}

func (j *job) active(ref executor.LeaseRef) error {
	if ref != j.lease {
		return executor.ErrLeaseLost
	}
	return nil
}

// fixtureAuthority renews only the provider's own lease. It never hands out a
// second task: the provider's admission is the only acquisition.
type fixtureAuthority struct{ job *job }

func (fixtureAuthority) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}

func (a fixtureAuthority) RenewLease(_ context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	if err := a.job.active(ref); err != nil {
		return worker.LeaseRenewal{}, err
	}
	now := time.Now().UTC()
	return worker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(fixtureLeaseTimeout)}, nil
}

// fixtureReporter records the typed reports the finalizer delivers.
type fixtureReporter struct{ job *job }

func (r *fixtureReporter) check(token string) error {
	return r.job.active(executor.LeaseRef{Token: token, Generation: r.job.lease.Generation})
}
func (r *fixtureReporter) AckTask(_ context.Context, token string) error { return r.check(token) }
func (r *fixtureReporter) Progress(_ context.Context, token string, _ int, _ string) error {
	return r.check(token)
}
func (r *fixtureReporter) EnterWorkflowState(_ context.Context, token, _, state string) error {
	if err := r.check(token); err != nil {
		return err
	}
	r.job.run.States = append(r.job.run.States, state)
	return nil
}
func (r *fixtureReporter) Complete(_ context.Context, token string, result executor.RunResult) error {
	if err := r.check(token); err != nil {
		return err
	}
	r.job.run.Reports = append(r.job.run.Reports, fmt.Sprintf("complete:success=%t", result.Success))
	return nil
}
func (r *fixtureReporter) Fail(_ context.Context, token, reason string) error {
	if err := r.check(token); err != nil {
		return err
	}
	r.job.run.Reports = append(r.job.run.Reports, "fail:"+reason)
	return nil
}
func (r *fixtureReporter) Escalate(_ context.Context, token string, event executor.EscalationEvent) error {
	if err := r.check(token); err != nil {
		return err
	}
	r.job.run.Reports = append(r.job.run.Reports, "escalate:"+event.Reason)
	return nil
}

// fixtureGates serves a gate-less workflow and refuses any gate it is asked for.
type fixtureGates struct{}

func (fixtureGates) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	if len(names) != 0 {
		return nil, fmt.Errorf("reference provider serves no gates, asked for %v", names)
	}
	return &gate.RunResult{Accepted: true}, nil
}
