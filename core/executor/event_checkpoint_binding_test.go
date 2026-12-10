package executor

import (
	"errors"
	"testing"
)

// TestSinkCheckpointStoreExecutionIDBinding proves an omitted ExecutionID means
// the binding's, while a non-empty mismatch is still refused.
func TestSinkCheckpointStoreExecutionIDBinding(t *testing.T) {
	for _, tc := range []struct {
		name        string
		executionID string
		wantErr     bool
	}{
		{name: "empty accepted"},
		{name: "binding accepted", executionID: "exec-1"},
		{name: "mismatch refused", executionID: "other", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binding := eventTestBinding()
			binding.TaskID = "checkpoint-task"
			binding.ExecutionID = "exec-1"
			session, err := NewRunEventSession(binding, &eventTestSink{}, 1)
			if err != nil {
				t.Fatal(err)
			}
			store := NewSinkCheckpointStore(session, newMockCheckpointStore())
			if store == nil {
				t.Fatal("nil checkpoint store")
			}
			err = store.SaveCheckpoint(t.Context(), GateCheckpoint{TaskID: binding.TaskID, LeaseToken: binding.Lease.Token, ExecutionID: tc.executionID})
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidRunBinding) {
					t.Fatalf("want ErrInvalidRunBinding, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("save refused: %v", err)
			}
		})
	}
}
