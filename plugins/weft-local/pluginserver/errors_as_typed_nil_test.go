package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// typedNilErrorChain exposes a typed-nil error through Unwrap without invoking
// its methods, so errors.As matches a nil target pointer.
type typedNilErrorChain struct{ err error }

func (e typedNilErrorChain) Error() string { return "typed-nil error chain" }
func (e typedNilErrorChain) Unwrap() error { return e.err }

func wrapTypedNil(err error) error { return typedNilErrorChain{err: err} }

// typedNilGetTaskStore overrides GetTask while delegating the live transaction
// used by completion-lock queries.
type typedNilGetTaskStore struct {
	storage.Store
	tx  storage.Store
	err error
}

func (s *typedNilGetTaskStore) GetTask(context.Context, string) (*model.Task, error) {
	return nil, s.err
}
func (s *typedNilGetTaskStore) CompletionLockTransaction() storage.Store { return s.tx }

func TestWeftLocalErrorsAsTypedNilIsNoMatch(t *testing.T) {
	cases := []struct {
		name string
		run  func(*testing.T)
	}{
		{
			name: "worker_binding_held_refusal",
			run: func(t *testing.T) {
				err := wrapTypedNil((*transport.ProtocolError)(nil))
				if refusal := workerBindingHeldRefusal(err); refusal != nil {
					t.Fatalf("typed-nil refusal matched: %#v", refusal)
				}
			},
		},
		{
			name: "completion_lock_error_headroom",
			run: func(t *testing.T) {
				store, _ := newEscalateCrashStore(t)
				injected := wrapTypedNil((*sqlite.CompletionLockHeadroomError)(nil))
				if err := store.WithTx(t.Context(), func(tx storage.Store) error {
					if got := completionLockError(t.Context(), tx, injected); got == nil {
						t.Fatal("typed-nil headroom error returned no error")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "completion_lock_error_legacy",
			run: func(t *testing.T) {
				store, _ := newEscalateCrashStore(t)
				injected := wrapTypedNil((*sqlite.LegacyCompletionLockError)(nil))
				if err := store.WithTx(t.Context(), func(tx storage.Store) error {
					if got := completionLockError(t.Context(), tx, injected); got == nil {
						t.Fatal("typed-nil legacy error returned no error")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "release_terminal_lock_legacy_warning",
			run: func(t *testing.T) {
				store, root := newEscalateCrashStore(t)
				injected := wrapTypedNil((*sqlite.LegacyCompletionLockError)(nil))
				sentinel := errors.New("rollback test transaction")
				err := store.WithTx(t.Context(), func(tx storage.Store) error {
					b := &daemonWorkerBackend{
						store: &typedNilGetTaskStore{Store: store, tx: tx, err: injected},
						executions: map[string]workerExecution{
							"exec-1": {
								workerID:   "worker",
								root:       root,
								storageRef: executor.LeaseRef{Token: "token", Generation: "1"},
								lockHeld:   true,
							},
						},
					}
					if got := b.releaseTerminalLock(t.Context(), "exec-1", "task-1"); got == nil {
						t.Fatal("typed-nil legacy refusal returned no error")
					}
					return sentinel
				})
				if !errors.Is(err, sentinel) {
					t.Fatalf("transaction rollback = %v, want sentinel", err)
				}
			},
		},
		{
			name: "mutate_execution_report_refusal",
			run: func(t *testing.T) {
				f := newPoolStateFixture(t)
				ctx, cancel := context.WithTimeout(t.Context(), 5e9)
				defer cancel()
				injected := wrapTypedNil((*transport.ProtocolError)(nil))
				_, err := f.b.mutateExecution(ctx, redispatchRaceJSON(t, f.params(1, "begin_visit")), "run_state", func(*daemonWorkerBackend, context.Context, json.RawMessage) (json.RawMessage, error) {
					return nil, injected
				})
				if err == nil {
					t.Fatal("typed-nil protocol refusal returned no error")
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.run)
	}
}
