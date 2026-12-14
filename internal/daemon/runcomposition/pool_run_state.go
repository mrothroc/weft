package runcomposition

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/runstate"
)

// PoolCall is the captured provider's private, context-preserving daemon route.
type PoolCall func(context.Context, string, json.RawMessage) (json.RawMessage, error)

type PoolRunStateStore struct {
	call    PoolCall
	binding executor.LeaseBinding
}

func NewPoolRunStateStore(call PoolCall, binding executor.LeaseBinding) *PoolRunStateStore {
	return &PoolRunStateStore{call: call, binding: binding}
}

func (s *PoolRunStateStore) request(operation string) daemonproto.WorkerRunStateParams {
	b := s.binding
	return daemonproto.WorkerRunStateParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{ExecutionID: b.ExecutionID, Run: &b.Run, Lease: &b.Lease}, Version: 1, Operation: operation}
}

func (s *PoolRunStateStore) send(ctx context.Context, p daemonproto.WorkerRunStateParams) (daemonproto.WorkerRunStateResult, error) {
	b, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || !b.Equal(s.binding) || s.call == nil {
		return daemonproto.WorkerRunStateResult{}, executor.ErrContinuityBindingMismatch
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return daemonproto.WorkerRunStateResult{}, err
	}
	// Compare the acknowledgment with the version actually sent on the wire.
	if p, err = daemonproto.DecodeWorkerRunStateParams(raw); err != nil {
		return daemonproto.WorkerRunStateResult{}, err
	}
	raw, err = s.call(ctx, daemonproto.MethodWorkerRunState, raw)
	if err != nil {
		var protocol *transport.ProtocolError
		if errors.As(err, &protocol) {
			switch protocol.Details[daemonproto.ErrorKindDetailKey] {
			case "run_state_not_found":
				return daemonproto.WorkerRunStateResult{}, executor.ErrRunStateNotFound
			case "run_state_conflict":
				return daemonproto.WorkerRunStateResult{}, runstate.ErrConflict
			case "run_state_binding":
				return daemonproto.WorkerRunStateResult{}, executor.ErrContinuityBindingMismatch
			}
		}
		err = daemonproto.DecodeLeaseLossError(ctx, err)
		if (p.Operation == "apply" || p.Operation == daemonproto.ImportParked) && !errors.Is(err, executor.ErrLeaseLost) {
			err = &executor.RunStateRecoveryError{Err: err}
		}
		return daemonproto.WorkerRunStateResult{}, err
	}
	result, err := daemonproto.DecodeWorkerRunStateResult(raw, p)
	if err != nil && (p.Operation == "apply" || p.Operation == daemonproto.ImportParked) {
		err = &executor.RunStateRecoveryError{Err: err}
	}
	return result, err
}

func (s *PoolRunStateStore) ExecutionContext(ctx context.Context) (executor.RunStateContext, error) {
	r, err := s.send(ctx, s.request("context"))
	if err != nil {
		return executor.RunStateContext{}, err
	}
	if r.Context.Subject.TaskRef != s.binding.TaskID {
		return executor.RunStateContext{}, executor.ErrContinuityBindingMismatch
	}
	return r.Context.ExecutionContext(), nil
}
func (s *PoolRunStateStore) Load(ctx context.Context, id string) (executor.RunState, error) {
	// A pool acquisition reads only its own run; there is no pool range import.
	if id != s.binding.Run.RunID {
		return executor.RunState{}, executor.ErrContinuityBindingMismatch
	}
	p := s.request("load")
	p.RunID = s.binding.Run.RunID
	r, err := s.send(ctx, p)
	if err != nil {
		return executor.RunState{}, err
	}
	return *r.State, nil
}
func (s *PoolRunStateStore) Lookup(ctx context.Context, scope executor.ScopeTask) ([]executor.RunState, error) {
	p := s.request("lookup")
	p.Scope = &scope
	r, err := s.send(ctx, p)
	if err != nil {
		return nil, err
	}
	return *r.States, nil
}
func (s *PoolRunStateStore) Apply(ctx context.Context, revision uint64, m executor.RunStateMutation) (executor.RunStateReceipt, error) {
	p := s.request("apply")
	p.ExpectedRevision = &revision
	p.Mutation = &m
	p.Digest = executor.RunStateMutationDigest(revision, m)
	r, err := s.send(ctx, p)
	if err != nil {
		return executor.RunStateReceipt{}, err
	}
	return *r.Receipt, nil
}
func (s *PoolRunStateStore) Import(ctx context.Context, request executor.ImportRequest) (executor.RunStateReceipt, error) {
	if request.SourceRunID != "" && request.SourceRunID == s.binding.Run.PredecessorRunID && request.TargetRunID == s.binding.Run.RunID && request.Scope.Subject.TaskRef == s.binding.TaskID {
		p := s.request(daemonproto.ImportParked)
		p.Digest = executor.RunStateImportDigest(request)
		r, err := s.send(ctx, p)
		if err != nil {
			return executor.RunStateReceipt{}, err
		}
		return *r.Receipt, nil
	}
	return executor.RunStateReceipt{}, fmt.Errorf("pool range import: %w", executor.ErrContinuityHandoffUnavailable)
}

var _ executor.RunStateStore = (*PoolRunStateStore)(nil)
