package sharedtasks_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/serviceapi"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

func b4SharedFixture(t *testing.T) (*shared.Handler, *sqlite.SQLiteStore, *model.Task) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	svc, s := newTestServiceForAdapter(t)
	task := seedClaimableTask(t, svc, s)
	return sharedtasks.New(sharedtasks.LocalDeps{TaskStore: s, LifecycleStore: s, StatusLogStore: s, WorkLogStore: s, AgentStore: s, ProjectStore: s}), s, task
}
func b4SharedGet(t *testing.T, s *sqlite.SQLiteStore, id string) *model.Task {
	t.Helper()
	row, err := s.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}
func b4SharedSame(t *testing.T, a, b *model.Task) {
	t.Helper()
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("row changed: before=%+v after=%+v", a, b)
	}
}
func b4SharedCounts(t *testing.T, s *sqlite.SQLiteStore) []int {
	t.Helper()
	var counts []int
	for _, table := range []string{"task_status_log", "work_logs", "task_progress"} {
		var n int
		if err := s.DB().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		counts = append(counts, n)
	}
	return counts
}

func TestB4Characterization_SharedLifecycleFields(t *testing.T) {
	ctx := context.Background()
	stamp := time.Date(2025, 1, 2, 3, 4, 5, 123456789, time.UTC)
	for _, shape := range []string{"omitted", "null", "value"} {
		t.Run("timestamps/"+shape, func(t *testing.T) {
			h, s, task := b4SharedFixture(t)
			_, err := h.Store.UpdateLifecycle(ctx, task.ID, shared.LifecyclePatch{ClaimedAt: shared.TimePatch{Set: true, Value: &stamp}, CompletedAt: shared.TimePatch{Set: true, Value: &stamp}, ExpectedUpdatedAt: &task.UpdatedAt})
			if err != nil {
				t.Fatal(err)
			}
			before := b4SharedGet(t, s, task.ID)
			patch := shared.LifecyclePatch{ExpectedUpdatedAt: &before.UpdatedAt}
			want := &stamp
			if shape == "null" {
				patch.ClaimedAt = shared.TimePatch{Set: true}
				patch.CompletedAt = shared.TimePatch{Set: true}
				want = nil
			}
			if shape == "value" {
				next := stamp.Add(time.Hour)
				patch.ClaimedAt = shared.TimePatch{Set: true, Value: &next}
				patch.CompletedAt = shared.TimePatch{Set: true, Value: &next}
				want = &next
			}
			result, err := h.Store.UpdateLifecycle(ctx, task.ID, patch)
			if err != nil {
				t.Fatal(err)
			}
			after := b4SharedGet(t, s, task.ID)
			expected := *before
			expected.ClaimedAt = want
			expected.CompletedAt = want
			expected.UpdatedAt = after.UpdatedAt
			b4SharedSame(t, &expected, after)
			if !reflect.DeepEqual(result.ClaimedAt, want) || !reflect.DeepEqual(result.CompletedAt, want) {
				t.Fatalf("return=%+v", result)
			}
		})
	}
	for _, field := range []string{"status", "claimed_by", "assigned_to"} {
		for _, shape := range []string{"omitted", "empty", "value"} {
			t.Run(field+"/"+shape, func(t *testing.T) {
				h, s, task := b4SharedFixture(t)
				previous := "previous"
				_, err := h.Store.UpdateLifecycle(ctx, task.ID, shared.LifecyclePatch{ClaimedBy: &previous, AssignedTo: &previous, ExpectedUpdatedAt: &task.UpdatedAt})
				if err != nil {
					t.Fatal(err)
				}
				before := b4SharedGet(t, s, task.ID)
				patch := shared.LifecyclePatch{ExpectedUpdatedAt: &before.UpdatedAt}
				value := "replacement"
				if shape == "empty" {
					value = ""
				}
				if field == "status" && shape == "value" {
					value = "blocked"
				}
				if shape != "omitted" {
					switch field {
					case "status":
						status := shared.Status(value)
						patch.Status = &status
					case "claimed_by":
						patch.ClaimedBy = &value
					case "assigned_to":
						patch.AssignedTo = &value
					}
				}
				_, err = h.Store.UpdateLifecycle(ctx, task.ID, patch)
				// An empty status is a validation refusal, not a no-op: it must
				// fail closed with a typed error and leave the row untouched.
				if field == "status" && shape == "empty" {
					if !errors.Is(err, shared.ErrInvalid) {
						t.Fatalf("empty status accepted: %v", err)
					}
					b4SharedSame(t, before, b4SharedGet(t, s, task.ID))
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				after := b4SharedGet(t, s, task.ID)
				expected := *before
				expected.UpdatedAt = after.UpdatedAt
				if shape != "omitted" {
					switch field {
					case "status":
						expected.Status = model.TaskStatus(value)
					case "claimed_by":
						expected.ClaimedBy = value
					case "assigned_to":
						expected.AssignedTo = value
					}
				}
				b4SharedSame(t, &expected, after)
			})
		}
	}
	for _, reasonShape := range []string{"nil", "empty", "value"} {
		t.Run("audited/"+reasonShape, func(t *testing.T) {
			h, s, task := b4SharedFixture(t)
			status := shared.StatusBlocked
			var reason *string
			if reasonShape != "nil" {
				v := ""
				if reasonShape == "value" {
					v = "exact reason"
				}
				reason = &v
			}
			recorded := false
			patch := shared.LifecyclePatch{Status: &status, ExpectedUpdatedAt: &task.UpdatedAt, WriteStatusHistory: true, ChangedBy: "auditor", ChangeReason: reason, StatusHistoryRecorded: &recorded}
			result, err := h.Store.(shared.AuditedTaskStore).UpdateLifecycleWithAudit(ctx, task.ID, patch)
			if reasonShape == "nil" {
				if !errors.Is(err, shared.ErrInvalid) || recorded {
					t.Fatalf("nil audited reason: err=%v recorded=%v", err, recorded)
				}
				b4SharedSame(t, task, b4SharedGet(t, s, task.ID))
				if got := b4SharedCounts(t, s); !reflect.DeepEqual(got, []int{0, 0, 0}) {
					t.Fatalf("nil-reason effects=%v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !recorded || result.Status != status {
				t.Fatalf("receipt=%v result=%+v", recorded, result)
			}
			rows, err := s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
			if err != nil {
				t.Fatal(err)
			}
			want := ""
			if reason != nil {
				want = *reason
			}
			if len(rows) != 1 || rows[0].ChangedBy != "auditor" || rows[0].Reason != want {
				t.Fatalf("history=%+v", rows)
			}
			before := b4SharedGet(t, s, task.ID)
			_, err = h.Store.UpdateLifecycle(ctx, task.ID, patch)
			if !errors.Is(err, shared.ErrConflict) {
				t.Fatalf("captured token not retained: %v", err)
			}
			b4SharedSame(t, before, b4SharedGet(t, s, task.ID))
		})
	}
}

func TestB4Characterization_SharedClaimAuthorship(t *testing.T) {
	for _, name := range []string{"match", "not_applicable", "observe", "enforce", "waived", "evidence_failure", "ordinary_audit_failure", "waived_audit_failure", "half_waiver"} {
		t.Run(name, func(t *testing.T) {
			_, s, task := b4SharedFixture(t)
			calls := 0
			outcome := "MATCH"
			if name == "not_applicable" {
				outcome = "NOT_APPLICABLE"
			}
			if name == "observe" || name == "enforce" {
				outcome = "MISMATCH"
			}
			if strings.HasPrefix(name, "waived") {
				outcome = "WAIVED"
			}
			policy := func(_ context.Context, row *model.Task, claimant string, waiver shared.ClaimWaiver) (serviceapi.ClaimAuthorshipResult, error) {
				calls++
				if row.ID != task.ID || claimant != "owner" {
					t.Errorf("callback row/actor: %+v %q", row, claimant)
				}
				if strings.HasPrefix(name, "waived") && (waiver.Actor != " operator " || waiver.Reason != " incident ") {
					t.Errorf("waiver transport=%+v", waiver)
				}
				if name == "evidence_failure" {
					return serviceapi.ClaimAuthorshipResult{}, errors.New("B4 evidence failure")
				}
				return serviceapi.ClaimAuthorshipResult{Allow: name != "enforce", Outcome: outcome, Reason: "B4 authorship classification"}, nil
			}
			h := sharedtasks.New(sharedtasks.LocalDeps{TaskStore: s, LifecycleStore: s, StatusLogStore: s, WorkLogStore: s, AgentStore: s, ProjectStore: s, ClaimAuthorshipCheck: policy})
			if strings.Contains(name, "audit_failure") {
				if _, err := s.DB().Exec(`CREATE TRIGGER b4_shared_history BEFORE INSERT ON task_status_log BEGIN SELECT RAISE(FAIL,'B4 shared audit failure'); END`); err != nil {
					t.Fatal(err)
				}
			}
			var opts []shared.ClaimOption
			if strings.HasPrefix(name, "waived") {
				opts = append(opts, shared.WithClaimWaiver(shared.ClaimWaiver{Actor: " operator ", Reason: " incident "}))
			}
			if name == "half_waiver" {
				opts = append(opts, shared.WithClaimWaiver(shared.ClaimWaiver{Actor: "operator"}))
			}
			result, err := h.Claim(context.Background(), task.ID, shared.Actor{AgentID: "owner"}, opts...)
			refused := name == "enforce" || name == "evidence_failure" || name == "half_waiver"
			auditFailure := strings.Contains(name, "audit_failure")
			if (err != nil) != (refused || auditFailure) {
				t.Fatalf("err=%v result=%+v", err, result)
			}
			after := b4SharedGet(t, s, task.ID)
			if refused || auditFailure {
				if auditFailure && (result != nil || !strings.Contains(err.Error(), "B4 shared audit failure")) {
					t.Fatalf("claim audit failure was not reported atomically: result=%+v err=%v", result, err)
				}
				b4SharedSame(t, task, after)
				if name == "half_waiver" && calls != 0 {
					t.Fatal("half waiver reached policy")
				}
				return
			}
			if after.ClaimedBy != "owner" || after.AssignedTo != "owner" || after.Status != model.TaskStatusClaimed || after.ClaimedAt == nil {
				t.Fatalf("claim=%+v", after)
			}
			if result.Authorship == nil || result.Authorship.Outcome != outcome || result.Authorship.Reason != "B4 authorship classification" {
				t.Fatalf("evaluated receipt=%+v, want %s with reason", result.Authorship, outcome)
			}
			if name == "waived" {
				rows, err := s.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: task.ID})
				if err != nil {
					t.Fatal(err)
				}
				if len(rows) != 1 || !strings.Contains(rows[0].Reason, "operator") || !strings.Contains(rows[0].Reason, "incident") || strings.Contains(rows[0].Reason, " operator ") {
					t.Fatalf("trimmed waiver audit=%+v", rows)
				}
			}
		})
	}
}

type b4SharedRaceStore struct {
	*sqlite.SQLiteStore
	armed  bool
	winner *model.Task
}

func (s *b4SharedRaceStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	row, err := s.SQLiteStore.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.armed {
		s.armed = false
		marker := "B4 shared winner"
		s.winner, err = s.UpdateTask(ctx, id, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: &row.UpdatedAt})
		if err != nil {
			return nil, err
		}
	}
	return row, nil
}
func TestB4Characterization_SharedStaleSnapshot(t *testing.T) {
	for _, operation := range []string{"claim", "complete"} {
		t.Run(operation, func(t *testing.T) {
			h, s, task := b4SharedFixture(t)
			ctx := context.Background()
			if operation == "complete" {
				if _, err := h.Claim(ctx, task.ID, shared.Actor{AgentID: "owner"}); err != nil {
					t.Fatal(err)
				}
			}
			beforeCounts := b4SharedCounts(t, s)
			var beforeAgent *model.Agent
			if operation == "complete" {
				var err error
				beforeAgent, err = s.GetAgent(ctx, "owner")
				if err != nil {
					t.Fatal(err)
				}
			}
			wrap := &b4SharedRaceStore{SQLiteStore: s, armed: true}
			h = sharedtasks.New(sharedtasks.LocalDeps{TaskStore: wrap, LifecycleStore: wrap, StatusLogStore: s, WorkLogStore: s, AgentStore: s, ProjectStore: s})
			var err error
			if operation == "claim" {
				_, err = h.Claim(ctx, task.ID, shared.Actor{AgentID: "owner"})
			} else {
				_, err = h.Complete(ctx, task.ID, "summary", shared.Actor{AgentID: "owner"})
			}
			if !errors.Is(err, shared.ErrConflict) || wrap.winner == nil {
				t.Fatalf("err=%v winner=%+v", err, wrap.winner)
			}
			b4SharedSame(t, wrap.winner, b4SharedGet(t, s, task.ID))
			if got := b4SharedCounts(t, s); !reflect.DeepEqual(beforeCounts, got) {
				t.Fatalf("effects before=%v after=%v", beforeCounts, got)
			}
			agent, e := s.GetAgent(ctx, "owner")
			if e != nil {
				t.Fatalf("claim registration precedes CAS: %v", e)
			}
			if operation == "complete" && !reflect.DeepEqual(beforeAgent, agent) {
				t.Fatalf("completion mutated counter: before=%+v after=%+v", beforeAgent, agent)
			}
		})
	}
}
