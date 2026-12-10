package dispatch

import (
	"context"
	"errors"
	"testing"
)

type oldQueue struct{ submits int }

func (q *oldQueue) SubmitTask(context.Context, EnqueueRequest) error { q.submits++; return nil }

type refusingContract struct{ oldQueue }

func (*refusingContract) ValidateRunContract(context.Context) error {
	return errors.New("run_contract unsupported")
}
func TestRunContractRefusalPrecedesAdmissionEffects(t *testing.T) {
	for _, q := range []TaskEnqueuer{new(oldQueue), new(refusingContract)} {
		sessions := new(admissionSessions)
		mint := 0
		svc := NewService(Deps{ProjectRoot: t.TempDir(), Enqueuer: q, WorkSessionBeginner: sessions, MintRunID: func() string { mint++; return "run" }})
		_, err := svc.PrepareEnqueue(t.Context(), EnqueueInput{TaskID: "task", Prompt: "payload", AdmissionKey: "key"}, ConfigSnapshot{})
		if err == nil || sessions.count.Load() != 0 || mint != 0 {
			t.Fatalf("old provider caused admission effects: error=%v sessions=%d mint=%d", err, sessions.count.Load(), mint)
		}
	}
}

type countCreator struct{ count int }

func (c *countCreator) CreateTask(context.Context, string, string, string, string) (string, error) {
	c.count++
	return "task", nil
}
func TestRunContractRefusalPrecedesTaskCreation(t *testing.T) {
	creator := new(countCreator)
	sessions := new(admissionSessions)
	svc := NewService(Deps{ProjectRoot: t.TempDir(), Enqueuer: new(oldQueue), TaskCreator: creator, WorkSessionBeginner: sessions})
	_, err := svc.PrepareEnqueue(t.Context(), EnqueueInput{Prompt: "ad hoc", ProjectID: "container"}, ConfigSnapshot{})
	if err == nil || creator.count != 0 || sessions.count.Load() != 0 {
		t.Fatalf("old provider created task/session: error=%v tasks=%d sessions=%d", err, creator.count, sessions.count.Load())
	}
}
