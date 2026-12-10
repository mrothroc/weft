package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// TestWorkerOwnershipExpiredTerminalCommitIsDeadline pins the classification
// contract for the detached terminal commit. When the terminal commit context
// expires inside the task transaction, database/sql reports sql.ErrTxDone and
// the store's leaseCommitError joins the deadline cause. workerOwnershipError
// must surface that as the typed deadline code, not the catch-all INTERNAL.
// The run still fails; only the label changes.
func TestWorkerOwnershipExpiredTerminalCommitIsDeadline(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("fixture context is not expired: %v", ctx.Err())
	}
	got := workerOwnershipError(ctx, sql.ErrTxDone, "task-1")
	var wire *transport.ProtocolError
	if !errors.As(got, &wire) {
		t.Fatalf("expired terminal commit returned %T (%v), want *transport.ProtocolError", got, got)
	}
	if wire.Code != transport.ProtocolCodeTimeout {
		t.Fatalf("expired terminal commit classified as %q, want %q (INTERNAL is the defect)", wire.Code, transport.ProtocolCodeTimeout)
	}
	if !errors.Is(got, context.DeadlineExceeded) {
		t.Fatal("typed deadline must retain context.DeadlineExceeded as its cause")
	}
}

// TestWorkerOwnershipLiveTxDoneStaysInternal is the positive control: an
// ErrTxDone with a live context is a real bug signal and must stay INTERNAL.
func TestWorkerOwnershipLiveTxDoneStaysInternal(t *testing.T) {
	got := workerOwnershipError(t.Context(), sql.ErrTxDone, "task-1")
	var wire *transport.ProtocolError
	if !errors.As(got, &wire) {
		t.Fatalf("live ErrTxDone returned %T (%v), want *transport.ProtocolError", got, got)
	}
	if wire.Code != daemonproto.CodeInternal {
		t.Fatalf("live ErrTxDone classified as %q, want INTERNAL", wire.Code)
	}
}

func TestWorkerCompletePersistsTmpdirAbsence(t *testing.T) {
	f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
	f.lock()
	f.enterCheckedWork()
	const absence = "no_workspace_result"
	wire := redispatchRaceJSON(t, daemonproto.WorkerCompleteParams{
		WorkerExecutionBinding: redispatchRaceBinding(f.lease),
		LeaseToken:             f.lease.LeaseToken,
		Result: executor.RunResult{
			Success:    true,
			Completion: &executor.CompletionSummary{ResultAbsenceReason: absence},
		},
	})
	decoded, err := daemonproto.DecodeWorkerCompleteParams(wire)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Result.Completion == nil || decoded.Result.Completion.ResultAbsenceReason != absence {
		t.Errorf("worker Complete codec dropped the explicit absence: %+v", decoded.Result.Completion)
	}
	if _, err := f.b.handleComplete(t.Context(), wire); err != nil {
		t.Fatal(err)
	}

	var history struct {
		History []struct {
			Status string `json:"new_status"`
			Reason string `json:"change_reason"`
		}
	}
	raw := f.read("list_status_history")
	if err := json.Unmarshal(raw, &history); err != nil {
		t.Fatal(err)
	}
	completed := 0
	for _, entry := range history.History {
		if entry.Status == "completed" {
			completed++
			if !strings.Contains(entry.Reason, absence) {
				t.Errorf("completed history reason %q is missing %q", entry.Reason, absence)
			}
		}
	}
	if completed != 1 {
		t.Fatalf("want one completed history transition, got %d: %s", completed, raw)
	}
}
