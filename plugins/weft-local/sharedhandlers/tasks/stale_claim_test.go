package tasks

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestIsStaleEmptyClaim_NilTask(t *testing.T) {
	if IsStaleEmptyClaim(nil) {
		t.Fatal("nil task must not have a stale claim")
	}
}

func staleClaimWant(id string, status Status, owner, actor string, claim bool) string {
	if strings.TrimSpace(owner) == "" && (status == StatusClaimed || status == StatusInProgress) {
		suffix := "forbidden"
		if claim {
			suffix = "conflict"
		}
		return fmt.Sprintf("task %s has a stale (empty) claim in status %q; any agent may release it: run tasks release, then tasks claim: %s", id, status, suffix)
	}
	if claim {
		return fmt.Sprintf("task %s is already claimed by %q: conflict", id, owner)
	}
	return fmt.Sprintf("task %s is claimed by %q, not %q: forbidden", id, owner, actor)
}

// The expected text is independent of the production diagnostic constructor.
func TestClaim_StaleEmptyClaimDiagnostic(t *testing.T) {
	for _, status := range []Status{StatusClaimed, StatusInProgress} {
		for name, owner := range map[string]string{"empty": "", "ascii": " \t\n", "unicode": "\u2003\u00a0", "foreign": "foreign-owner", "padded_foreign": " foreign-owner "} {
			t.Run(string(status)+"/"+name, func(t *testing.T) {
				store := newFakeStore()
				before := Task{ID: "task", Status: status, ClaimedBy: owner}
				store.seed(before)
				h := buildHandler(store, StrictOwnerAuthorizer{}, nil)
				got, err := h.Claim(context.Background(), before.ID, Actor{AgentID: "requesting-agent"})
				want := staleClaimWant(before.ID, status, owner, "requesting-agent", true)
				if !errors.Is(err, ErrConflict) || err.Error() != want {
					t.Errorf("Claim error = %v, want %s", err, want)
				}
				if got == nil || !got.AlreadyClaimed || got.PreviousStatus != status || !reflect.DeepEqual(got.Task, &before) {
					t.Fatalf("claim result changed: %+v", got)
				}
				after, _ := store.GetTask(context.Background(), before.ID)
				if !reflect.DeepEqual(after, &before) || len(store.history) != 0 {
					t.Fatal("refusal mutated task or audit")
				}
			})
		}
	}
}

func TestStrictOwnerAuthorizer_StaleEmptyClaimDiagnostic(t *testing.T) {
	for _, status := range []Status{StatusClaimed, StatusInProgress, StatusTodo, StatusCompleted} {
		for name, owner := range map[string]string{"empty": "", "ascii": " \t\n", "unicode": "\u2003", "foreign": "foreign-owner", "padded_foreign": " foreign-owner "} {
			t.Run(string(status)+"/"+name, func(t *testing.T) {
				task := &Task{ID: "task", Status: status, ClaimedBy: owner}
				err := (StrictOwnerAuthorizer{}).AuthorizeTask(context.Background(), OpComplete, Actor{AgentID: "requesting-agent"}, task)
				want := staleClaimWant(task.ID, status, owner, "requesting-agent", false)
				if !errors.Is(err, ErrForbidden) || err.Error() != want {
					t.Errorf("AuthorizeTask = %v, want %s", err, want)
				}
			})
		}
	}
	for _, owner := range []string{"", " \t", "owner"} {
		task := &Task{ID: "task", Status: StatusInProgress, ClaimedBy: owner}
		for _, op := range []Operation{OpClaim, OpComplete} {
			if err := (StrictOwnerAuthorizer{}).AuthorizeTask(context.Background(), op, Actor{AgentID: owner}, task); err != nil {
				t.Errorf("raw equality/op %s changed: %v", op, err)
			}
		}
	}
}

// Tenant refusal is decided before ownership and must not gain release advice.
func TestStaleClaim_TenantRefusalUnchanged(t *testing.T) {
	for _, op := range []Operation{OpClaim, OpComplete} {
		t.Run(string(op), func(t *testing.T) {
			store := newFakeStore()
			store.seed(Task{ID: "task", Status: StatusInProgress})
			h := buildHandler(store, tenantAuthorizer{expect: "allowed"}, nil)
			var err error
			if op == OpClaim {
				_, err = h.Claim(context.Background(), "task", Actor{AgentID: "requesting-agent", TenantID: "other"})
			} else {
				_, err = h.Complete(context.Background(), "task", "done", Actor{AgentID: "requesting-agent", TenantID: "other"})
			}
			if err != ErrForbidden || err.Error() != "forbidden" {
				t.Fatalf("tenant refusal changed: %v", err)
			}
		})
	}
}
