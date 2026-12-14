package pluginserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayloadspec"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func (b *daemonWorkerBackend) handleRunState(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeWorkerRunStateParams(raw)
	if err != nil {
		return nil, err
	}
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	committed := false
	result, err := b.mutateExecution(ctx, raw, "run_state", func(scoped *daemonWorkerBackend, ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		return scoped.runState(ctx, p, &committed)
	})
	if err != nil && committed {
		return nil, daemonproto.ErrorWithKind(hostproto.CodeInternal, "pool run-state commit unconfirmed", "run_state_recovery")
	}
	return result, encodePoolRunStateError(err)
}

func encodePoolRunStateError(err error) error {
	if err == nil {
		return nil
	}
	var recovery *executor.RunStateRecoveryError
	if errors.As(err, &recovery) {
		return daemonproto.ErrorWithKind(hostproto.CodeInternal, "pool run-state persistence unconfirmed", "run_state_recovery")
	}
	if errors.Is(err, runstate.ErrNotFound) {
		return daemonproto.ErrorWithKind("NOT_FOUND", "run state not found", "run_state_not_found")
	}
	if errors.Is(err, runstate.ErrConflict) {
		return daemonproto.ErrorWithKind("CONFLICT", "run state revision conflict", "run_state_conflict")
	}
	if errors.Is(err, executor.ErrContinuityBindingMismatch) {
		return daemonproto.ErrorWithKind("INVALID_PARAMS", "run state binding mismatch", "run_state_binding")
	}
	return err
}

func (b *daemonWorkerBackend) runStateContext(ctx context.Context, p daemonproto.WorkerRunStateParams) (executor.RunStateContext, error) {
	fixed := b.requestBinding(ctx)
	if p.Run == nil {
		return executor.RunStateContext{}, executor.ErrContinuityBindingMismatch
	}
	bound, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || !bound.Run.Equal(*p.Run) {
		return executor.RunStateContext{}, executor.ErrContinuityBindingMismatch
	}
	raw, routed, err := fixed.leaser.ReadMutationPayload(ctx)
	if err != nil {
		return executor.RunStateContext{}, err
	}
	var payload queuepayloadspec.Spec
	if err = json.Unmarshal(raw, &payload); err != nil {
		return executor.RunStateContext{}, err
	}
	if payload.Workflow == nil || payload.Workflow.ProcessYAML == "" {
		return executor.RunStateContext{}, executor.ErrContinuityBindingMismatch
	}
	def, err := process.ParseProcessYAML([]byte(payload.Workflow.ProcessYAML))
	if err != nil {
		return executor.RunStateContext{}, err
	}
	root := fixed.root
	if fixed.acquisitionRoot == "" && routed != "" {
		root = routed
	}
	if !filepath.IsAbs(root) {
		return executor.RunStateContext{}, executor.ErrContinuityBindingMismatch
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return executor.RunStateContext{}, err
	}
	id, err := sqlite.AdhocStoreID(ctx, b.store)
	if err != nil {
		return executor.RunStateContext{}, err
	}
	directory, err := executor.RetainedSessionDirectory(root, bound.Run.RunID)
	if err != nil {
		return executor.RunStateContext{}, err
	}
	if err = executor.CheckRetainedSessionDirectory(root, bound.Run.RunID, directory); err != nil {
		return executor.RunStateContext{}, err
	}
	sum := sha256.Sum256([]byte(payload.Workflow.ProcessYAML))
	return executor.RunStateContext{ScopeID: root, Subject: executor.RunStateSubject{Owner: "weft-local", Store: id, TaskRef: bound.TaskID}, AuthorRef: fixed.workerID, Workflow: executor.RunStateWorkflow{Name: def.Name, Version: def.Version, SHA256: hex.EncodeToString(sum[:])}, ExecutionID: bound.ExecutionID, Run: bound.Run, SessionDirectory: directory}, nil
}

func (b *daemonWorkerBackend) runState(ctx context.Context, p daemonproto.WorkerRunStateParams, committed *bool) (json.RawMessage, error) {
	c, err := b.runStateContext(ctx, p)
	if err != nil {
		return nil, err
	}
	fixed := b.requestBinding(ctx)
	authority := executor.MutationAuthorityFunc(func(ctx context.Context, op executor.RunStateOperation, commit executor.RunStateCommit) error {
		if !op.Binding.Equal(c.Run) || !op.Context.Equal(c) || op.Digest != p.Digest {
			return executor.ErrContinuityBindingMismatch
		}
		return commit(ctx, func(ctx context.Context) error {
			if err := fixed.leaser.RecheckLeaseMutation(ctx); err != nil {
				return err
			}
			return b.requireParentFence(ctx, c)
		})
	})
	writer, err := b.caps.NewRunStateWriter(c, authority)
	if err != nil {
		return nil, err
	}
	result := daemonproto.WorkerRunStateResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1, Operation: p.Operation}
	switch p.Operation {
	case "context":
		result.Context = new(daemonproto.WorkerRunStateContext)
		*result.Context = daemonproto.PoolStateContext(c)
	case "load":
		state, e := writer.Load(ctx, p.RunID)
		err = e
		result.State = &state
	case "lookup":
		states, e := writer.Lookup(ctx, *p.Scope)
		err = e
		result.States = &states
	case daemonproto.ImportParked:
		if !fixed.continuation {
			return nil, executor.ErrContinuityHandoffUnavailable
		}
		grant, start, _, e := service.PoolContinuation(ctx, b.store, c.Run, c.Subject.TaskRef, c.ScopeID)
		if e != nil {
			return nil, e
		}
		physical, ok := writer.(*runstate.Writer)
		if !ok || start == nil {
			return nil, executor.ErrContinuityBindingMismatch
		}
		request, e := start.ImportRequest(c)
		if e != nil || executor.RunStateImportDigest(request) != p.Digest {
			return nil, executor.ErrContinuityBindingMismatch
		}
		receipt, e := (runstate.ParkedWriter{Writer: physical, Plan: grant.Plan, Start: *start}).Import(ctx, request)
		result.Receipt = &receipt
		err = e
		*committed = e == nil
	case "apply":
		receipt, e := writer.Apply(ctx, *p.ExpectedRevision, *p.Mutation)
		err = e
		result.Receipt = &receipt
		*committed = e == nil
	}
	if err != nil {
		return nil, err
	}
	raw, err := hostproto.MarshalResult(result, "worker run state")
	if err != nil {
		return nil, err
	}
	_, err = daemonproto.DecodeWorkerRunStateResult(raw, p)
	return raw, err
}

// requireParentFence checks, in the held provider transaction, that the
// executing worker still holds this acquisition's claim, lock and exact
// completion lock. Pool RunState writes and artifact effects both require it.
func (b *daemonWorkerBackend) requireParentFence(ctx context.Context, c executor.RunStateContext) error {
	fixed := b.requestBinding(ctx)
	task, err := b.store.GetTask(ctx, c.Subject.TaskRef)
	if err != nil {
		return err
	}
	if task.ClaimedBy != c.AuthorRef || task.LockedBy != c.AuthorRef {
		return executor.ErrContinuityBindingMismatch
	}
	held, err := sqlite.ReadCompletionLock(ctx, b.store, c.Subject.TaskRef)
	if err != nil {
		return err
	}
	want, err := sqlite.CompletionLockFor(c.Subject.TaskRef, c.AuthorRef, fixed.acquisitionRoot, c.Run.Lease)
	if err != nil || held == nil || *held != want {
		return executor.ErrContinuityBindingMismatch
	}
	return nil
}
