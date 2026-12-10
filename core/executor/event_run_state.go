package executor

import (
	"context"
	"encoding/json"
	"errors"
)

type runStateEvent struct {
	Import   *ImportRequest `json:",omitempty"`
	Revision uint64
	Mutation RunStateMutation
}

// NewSinkRunStateStore preserves read ports and routes writes and imports through
// the invocation's single required sink. The physical port is never optional.
func NewSinkRunStateStore(session *RunEventSession, physical RunStateStore) RunStateStore {
	return &sinkRunStateStore{RunStateStore: physical, session: session}
}

type sinkRunStateStore struct {
	RunStateStore
	session *RunEventSession
}

func (s *sinkRunStateStore) Apply(ctx context.Context, rev uint64, m RunStateMutation) (RunStateReceipt, error) {
	if s.session == nil {
		return RunStateReceipt{}, &RunStateRecoveryError{Err: errors.New("run-state sink unavailable")}
	}
	receipt, err := s.session.emit(ctx, "run_state_mutation", runStateEvent{Revision: rev, Mutation: m})
	if err != nil {
		return RunStateReceipt{}, &RunStateRecoveryError{Err: err}
	}
	return RunStateReceipt{RunID: s.session.binding.Run.RunID, Revision: rev + 1, Digest: RunStateMutationDigest(rev, m)}, ValidateEventReceipt(*receipt.Event, receipt)
}
func (s *LegacyEventSink) deliverRunState(ctx context.Context, e RunEvent) error {
	if s.ports.RunStates == nil {
		return errors.New("run-state capability unavailable")
	}
	var payload runStateEvent
	if err := json.Unmarshal(e.Payload, &payload); err != nil {
		return err
	}
	if payload.Import != nil {
		if payload.Import.TargetRunID != s.binding.Run.RunID {
			return ErrContinuityBindingMismatch
		}
		if payload.Revision != 0 || payload.Mutation.Kind != "" {
			return errors.New("ambiguous run-state import")
		}
		receipt, err := s.ports.RunStates.Import(ctx, *payload.Import)
		if err != nil {
			return err
		}
		if receipt.RunID != s.binding.Run.RunID || receipt.Revision != 1 || receipt.Digest != RunStateImportDigest(*payload.Import) {
			return errors.New("run-state import receipt mismatch")
		}
		return nil
	}
	receipt, err := s.ports.RunStates.Apply(ctx, payload.Revision, payload.Mutation)
	if err != nil {
		return err
	}
	if receipt.RunID != s.binding.Run.RunID || receipt.Revision != payload.Revision+1 || receipt.Digest != RunStateMutationDigest(payload.Revision, payload.Mutation) {
		return errors.New("run-state physical receipt mismatch")
	}
	return nil
}

func (s *sinkRunStateStore) Import(ctx context.Context, request ImportRequest) (RunStateReceipt, error) {
	if s.session == nil {
		return RunStateReceipt{}, &RunStateRecoveryError{Err: errors.New("run-state import sink unavailable")}
	}
	receipt, err := s.session.emit(ctx, "run_state_mutation", struct{ Import ImportRequest }{request})
	if err != nil {
		return RunStateReceipt{}, &RunStateRecoveryError{Err: err}
	}
	return RunStateReceipt{RunID: s.session.binding.Run.RunID, Revision: 1, Digest: RunStateImportDigest(request)}, ValidateEventReceipt(*receipt.Event, receipt)
}
