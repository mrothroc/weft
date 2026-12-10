package tasks

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func completionExpected(id string, status Status, claimable bool) string {
	if status == StatusCompleted {
		return fmt.Sprintf("task %s is already completed; read back with tasks get (and tasks list_status_history for the completion summary) before taking any further action: invalid argument", id)
	}
	if claimable {
		return fmt.Sprintf("cannot complete task in status %q: claim it first (tasks claim with your agent_id), then complete with a non-blank summary; complete requires \"claimed\" or \"in_progress\": invalid argument", status)
	}
	return fmt.Sprintf("cannot complete task in status %q: complete requires \"claimed\" or \"in_progress\"; read back with tasks get before retrying: invalid argument", status)
}

func TestCompleteEntryContract(t *testing.T) {
	statuses := append(model.TaskStatuses(), "unknown")
	for _, state := range statuses {
		name := state
		if state == "completed" {
			name = "already_completed"
		}
		t.Run(name, func(t *testing.T) {
			store := newFakeStore()
			current := seedTodo(store, "entry")
			audit := &recordingAudit{}
			h := buildHandler(store, StrictOwnerAuthorizer{}, audit)
			if state == "claimed" || state == "in_progress" {
				if _, err := h.Claim(t.Context(), current.ID, Actor{AgentID: "owner"}); err != nil {
					t.Fatal(err)
				}
				claimed, err := store.GetTask(t.Context(), current.ID)
				if err != nil {
					t.Fatal(err)
				}
				current = *claimed
			}
			current.Status = Status(state)
			store.seed(current)
			before, _ := store.GetTask(t.Context(), current.ID)
			historyCount, auditCount := len(store.history), len(audit.statusRecs)
			result, err := h.Complete(t.Context(), current.ID, "  finished work  ", Actor{AgentID: "owner"})
			if state == "claimed" || state == "in_progress" {
				if err != nil {
					t.Fatal(err)
				}
				if result.Task.Status != StatusCompleted || result.Task.ClaimedBy != "" || result.Task.CompletedAt == nil {
					t.Fatalf("completion = %+v", result.Task)
				}
				if len(store.history) != historyCount+1 || len(audit.statusRecs) != auditCount || store.history[historyCount].ChangeReason == nil || *store.history[historyCount].ChangeReason != "  finished work  " || store.history[historyCount].ChangedBy != "owner" {
					t.Fatal("completion must record original summary exactly once")
				}
				return
			}
			claimable := state == "todo" || state == "needs_design" || state == "ready_for_implementation"
			want := completionExpected(current.ID, Status(state), claimable)
			if result != nil || !errors.Is(err, ErrInvalid) || err.Error() != want {
				t.Errorf("got %v; want %s", err, want)
			}
			after, _ := store.GetTask(t.Context(), current.ID)
			if !reflect.DeepEqual(before, after) || len(store.history) != historyCount || len(audit.statusRecs) != auditCount || len(audit.workRecs) != 0 {
				t.Fatal("refusal mutated task or audit")
			}
		})
	}
	t.Run("missing_summary", func(t *testing.T) {
		for _, summary := range []string{"", " \t\n", "\u2003"} {
			t.Run(fmt.Sprintf("%q", summary), func(t *testing.T) {
				store := newFakeStore()
				seedTodo(store, "summary")
				h := buildHandler(store, StrictOwnerAuthorizer{}, &recordingAudit{})
				if _, err := h.Claim(t.Context(), "summary", Actor{AgentID: "owner"}); err != nil {
					t.Fatal(err)
				}
				before, _ := store.GetTask(t.Context(), "summary")
				count := len(store.history)
				result, err := h.Complete(t.Context(), "summary", summary, Actor{AgentID: "owner"})
				if result != nil || !errors.Is(err, ErrInvalid) || err.Error() != "summary is required: invalid argument" {
					t.Errorf("summary refusal = %v", err)
				}
				after, _ := store.GetTask(t.Context(), "summary")
				if !reflect.DeepEqual(before, after) || len(store.history) != count {
					t.Error("missing summary mutated task")
				}
			})
		}
	})
}

type completionProcessProbe struct {
	DefaultProcessResolver
	claimable bool
	err       error
	calls     int
}

func (p *completionProcessProbe) IsClaimable(context.Context, *Task) (bool, error) {
	p.calls++
	return p.claimable, p.err
}

func TestCompleteEntryProcessAdvice(t *testing.T) {
	foreign := errors.New("prerequisite refused")
	for _, tc := range []struct {
		name      string
		status    Status
		claimable bool
		err       error
		calls     int
	}{
		{"custom_claimable", Status("custom"), true, nil, 1},
		{"todo_denied", StatusTodo, false, nil, 1},
		{"todo_error", StatusTodo, false, foreign, 1},
		{"true_with_error", StatusTodo, true, foreign, 1},
		{"completed_skips", StatusCompleted, true, foreign, 0},
		{"claimed_skips", StatusClaimed, true, foreign, 0},
		{"in_progress_skips", StatusInProgress, true, foreign, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			task := seedTodo(store, "process")
			task.Status, task.ClaimedBy = tc.status, "owner"
			store.seed(task)
			h := buildHandler(store, StrictOwnerAuthorizer{}, &recordingAudit{})
			probe := &completionProcessProbe{claimable: tc.claimable, err: tc.err}
			h.Process = probe
			_, err := h.Complete(t.Context(), task.ID, "done", Actor{AgentID: "owner"})
			if tc.status == StatusClaimed || tc.status == StatusInProgress {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrInvalid) || errors.Is(err, foreign) || err.Error() != completionExpected(task.ID, tc.status, tc.claimable && tc.err == nil) {
				t.Errorf("refusal = %v", err)
			}
			if probe.calls != tc.calls {
				t.Errorf("claimability calls = %d, want %d", probe.calls, tc.calls)
			}
		})
	}
}

type emptyCompletionTarget struct{ DefaultProcessResolver }

func (emptyCompletionTarget) CompletionTarget(context.Context, *Task) (Status, error) { return "", nil }
func TestCompleteEmptyTargetRefuses(t *testing.T) {
	store := newFakeStore()
	current := seedTodo(store, "empty-target")
	current.Status, current.ClaimedBy = StatusClaimed, "owner"
	store.seed(current)
	h := buildHandler(store, StrictOwnerAuthorizer{}, &recordingAudit{})
	h.Process = emptyCompletionTarget{}
	if _, err := h.Complete(t.Context(), current.ID, "done", Actor{AgentID: "owner"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty completion target=%v want refusal", err)
	}
	after, _ := store.GetTask(t.Context(), current.ID)
	if !reflect.DeepEqual(&current, after) || len(store.history) != 0 {
		t.Fatal("empty target wrote completion")
	}
}
