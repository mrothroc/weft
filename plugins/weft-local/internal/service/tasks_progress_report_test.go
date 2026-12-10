package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestProgressFailureClassificationAndEvidence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
		want  string
	}{{"invalid", model.ErrInvalid, "refused"}, {"forbidden", model.ErrForbidden, "refused"}, {"conflict", model.ErrConflict, "refused"}, {"missing", model.ErrNotFound, "refused"}, {"store", errors.New("store unavailable"), "unavailable"}} {
		t.Run(tc.name, func(t *testing.T) {
			svc, store := newPluginTestTaskService(t)
			project := createProjectForPluginTasks(t, store)
			item, err := svc.Create(context.Background(), model.CreateTask{ProjectID: project, Title: "receipt"})
			if err != nil {
				t.Fatal(err)
			}
			err = svc.RecordProgressFailure(context.Background(), item.ID, 150, `{"workflow_state":"working"}`, fmt.Errorf("wrapped: %w", tc.cause))
			var progress *executor.ProgressReportError
			if !errors.As(err, &progress) || progress.Outcome != tc.want || !errors.Is(err, tc.cause) {
				t.Fatalf("class/cause lost: %v", err)
			}
			rows, e := store.ListTaskProgress(context.Background(), storage.TaskProgressFilter{TaskID: item.ID})
			if e != nil {
				t.Fatal(e)
			}
			if len(rows) != 1 || rows[0].Percentage != 100 {
				t.Fatalf("invalid receipt: %+v", rows)
			}
			var receipt struct {
				Kind       string `json:"kind"`
				Version    int    `json:"schema_version"`
				Outcome    string `json:"outcome"`
				Percentage int    `json:"attempted_percentage"`
				Message    string `json:"attempted_message"`
				Cause      string `json:"cause"`
			}
			if e = json.Unmarshal([]byte(rows[0].Notes), &receipt); e != nil {
				t.Fatal(e)
			}
			if receipt.Kind != "progress_report_failure" || receipt.Version != 1 || receipt.Outcome != tc.want || receipt.Percentage != 150 || !strings.Contains(receipt.Message, "working") || !strings.Contains(receipt.Cause, tc.cause.Error()) {
				t.Fatalf("receipt lost attempt: %+v", receipt)
			}
			after, e := svc.Get(context.Background(), item.ID)
			if e != nil {
				t.Fatal(e)
			}
			if after.Status != item.Status || after.ClaimedBy != item.ClaimedBy {
				t.Error("receipt changed lifecycle")
			}
		})
	}
}

type progressEvidenceDeadlineProbe struct {
	TransactionalTaskProgressStore
	write func(context.Context, model.CreateTaskProgress) (*model.TaskProgress, error)
}

func (p progressEvidenceDeadlineProbe) CreateTaskProgress(ctx context.Context, data model.CreateTaskProgress) (*model.TaskProgress, error) {
	return p.write(ctx, data)
}

func TestProgressEvidenceOperationDeadline(t *testing.T) {
	for _, mode := range []string{"expires", "timely", "no-deadline"} {
		t.Run(mode, func(t *testing.T) {
			svc, store := newPluginTestTaskService(t)
			project := createProjectForPluginTasks(t, store)
			item, err := svc.Create(t.Context(), model.CreateTask{ProjectID: project, Title: "evidence deadline"})
			if err != nil {
				t.Fatal(err)
			}
			permanent := errors.New("permanent progress store cause")
			ctx := t.Context()
			cancel := func() {}
			if mode != "no-deadline" {
				ctx, cancel = context.WithTimeout(ctx, 150*time.Millisecond)
			}
			defer cancel()
			want, inherited := ctx.Deadline()
			called, matched := false, false
			svc.deps.Audit.Progress = progressEvidenceDeadlineProbe{TransactionalTaskProgressStore: store, write: func(evidence context.Context, data model.CreateTaskProgress) (*model.TaskProgress, error) {
				called = true
				got, ok := evidence.Deadline()
				if inherited {
					matched = ok && got.Equal(want)
				} else {
					matched = ok && time.Until(got) > 9*time.Second && time.Until(got) <= 10*time.Second
				}
				if mode == "expires" {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return store.CreateTaskProgress(evidence, data)
			}}
			err = svc.RecordProgressFailure(ctx, item.ID, 42, "attempt", permanent)
			if !called || !matched {
				t.Errorf("evidence context must respect inherited operation deadline: called=%t matched=%t", called, matched)
			}
			if !errors.Is(err, permanent) {
				t.Errorf("evidence must retain original permanent cause: %v", err)
			}
			if mode == "expires" && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("expired evidence must retain deadline cause: %v", err)
			}
			var progress *executor.ProgressReportError
			if !errors.As(err, &progress) || progress.Outcome != executor.ProgressReportUnavailable {
				t.Errorf("evidence changed progress wire classification: %v", err)
			}
		})
	}
}

func TestProgressEvidenceEarlyExpiryRetainsCause(t *testing.T) {
	svc, _ := newPluginTestTaskService(t)
	cause := errors.New("permanent progress fault")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	called := false
	svc.deps.Audit.Progress = progressEvidenceDeadlineProbe{write: func(context.Context, model.CreateTaskProgress) (*model.TaskProgress, error) {
		called = true
		return nil, errors.New("unexpected evidence write")
	}}
	err := svc.RecordProgressFailure(ctx, "absent", 42, "attempt", cause)
	if called {
		t.Error("expired operation must not start evidence SQL")
	}
	if !errors.Is(err, cause) || !errors.Is(err, context.Canceled) {
		t.Errorf("early expiry must preserve permanent and cancellation causes: %v", err)
	}
}
func TestProgressFailureMissingEvidenceAndCancellation(t *testing.T) {
	for _, mode := range []string{"absent", "broken", "missing", "cancel", "refusal_race", "accepted"} {
		t.Run(mode, func(t *testing.T) {
			svc, store := newPluginTestTaskService(t)
			cause := error(model.ErrInvalid)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "absent" {
				svc.deps.Audit.Progress = nil
			}
			if mode == "broken" {
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "cancel" {
				cancel()
				cause = context.Canceled
			}
			if mode == "refusal_race" {
				cancel()
			}
			if mode == "accepted" {
				cause = nil
			}
			err := svc.RecordProgressFailure(ctx, "missing", -10, "attempt", cause)
			if mode == "accepted" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if mode == "cancel" {
				if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "evidence") {
					t.Fatal(err)
				}
				return
			}
			var progress *executor.ProgressReportError
			if !errors.As(err, &progress) || progress.Outcome != "refused" || !errors.Is(err, cause) || !strings.Contains(err.Error(), "evidence not recorded") {
				t.Fatalf("lost primary failure or false durability: %v", err)
			}
		})
	}
}
