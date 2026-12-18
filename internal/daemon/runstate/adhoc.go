package runstate

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

// NewAdhocWriter binds the source store and a captured grant. Task identity comes
// from the active authority attachment, never from process YAML or RPC labels.
func NewAdhocWriter(ctx context.Context, s *Store, a *adhoclease.Store, g adhoclease.Grant, b *adhoclease.TaskBinding, workflow executor.RunStateWorkflow, v executor.HandoffVerifier) (*Writer, error) {
	if s == nil || a == nil {
		return nil, executor.ErrContinuityBindingMismatch
	}
	// Run state and retained sessions live under the run's store root, which is
	// the source itself for a weft project and a runtime-keyed directory for a
	// non-project source. The grant's SourceRoot stays the real git/engine root.
	stateRoot := filepath.Dir(filepath.Dir(s.path))
	if filepath.Base(s.path) != "daemon.db" || filepath.Base(filepath.Dir(s.path)) != ".weft" {
		return nil, executor.ErrContinuityBindingMismatch
	}
	if err := a.RecheckActiveGrant(ctx, g, b); err != nil {
		return nil, err
	}
	sessions, err := executor.RetainedSessionDirectory(stateRoot, g.Run.RunID)
	if err != nil {
		return nil, err
	}
	if err = executor.CheckRetainedSessionDirectory(stateRoot, g.Run.RunID, sessions); err != nil {
		return nil, err
	}
	if err = s.Initialize(ctx); err != nil {
		return nil, err
	}
	db, err := s.open(ctx, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	var id string
	if err = retryTransient(ctx, func() error {
		return db.QueryRowContext(ctx, `SELECT value FROM _run_state_meta WHERE key='store_id'`).Scan(&id)
	}); err != nil {
		return nil, err
	}
	c := executor.RunStateContext{ScopeID: stateRoot, Subject: executor.RunStateSubject{Owner: "local", Store: id}, AuthorRef: "local:" + id, Workflow: workflow, ExecutionID: g.OwnerID, Run: g.Run}
	c.SessionDirectory = sessions
	var attachment *adhoclease.TaskBinding
	if b != nil {
		copy := *b
		attachment = &copy
		c.Subject = executor.RunStateSubject{Owner: b.PluginOwner, Store: b.StoreID, TaskRef: g.TaskRef}
		c.AuthorRef = b.ActorID
	}
	authority := executor.MutationAuthorityFunc(func(ctx context.Context, request executor.RunStateOperation, commit executor.RunStateCommit) error {
		if !request.Binding.Equal(g.Run) || !sameExecutionContext(request.Context, c) || request.Digest == "" {
			return executor.ErrContinuityBindingMismatch
		}
		op, err := adhoclease.NewOperation("run_state", struct {
			Context executor.RunStateContext
			Digest  string
		}{c, request.Digest})
		if err != nil {
			return err
		}
		if err = a.RecordIntent(ctx, g, op, adhoclease.Active); err != nil {
			return err
		}
		entered := false
		err = a.WithGrantEffect(ctx, g, op, adhoclease.Active, func() error {
			entered = true
			return commit(ctx, func(ctx context.Context) error { return a.RecheckActiveGrant(ctx, g, attachment) })
		})
		if err != nil {
			if entered && !errors.Is(err, executor.ErrLeaseLost) && !errors.Is(err, executor.ErrContinuityBindingMismatch) && !errors.Is(err, ErrConflict) && !errors.Is(err, sql.ErrNoRows) {
				return &executor.RunStateRecoveryError{Err: err}
			}
			return err
		}
		if err = a.Confirm(ctx, g, op, a.Receipt(g, op)); err != nil {
			return &executor.RunStateRecoveryError{Err: err}
		}
		return nil
	})
	return NewWriter(s, c, authority, v)
}

func sameExecutionContext(a, b executor.RunStateContext) bool {
	return sameSubject(a, b) && a.ExecutionID == b.ExecutionID && a.SessionDirectory == b.SessionDirectory && a.Run.Equal(b.Run)
}
