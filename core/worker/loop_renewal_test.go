package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

func TestLoopMissingRenewalRefusesBeforeAdmission(t *testing.T) {
	calls := 0
	loop := NewWorkerLoop(nil, &resumeMockBackend{}, nil, func(string) (executor.RuntimeEngine, error) {
		calls++
		return nil, errors.New("factory should not run")
	}, nil, nil, WorkerIdentity{WorkerID: "worker"}, 1, time.Second, time.Second)
	err := loop.runTask(context.Background(), &executor.TaskLease{Run: fixtureRun("row", "1"), TaskID: "task", LeaseToken: "row", LeaseGeneration: "1", LeaseTimeout: time.Second, RequiredEngine: "engine"})
	var loss *executor.LeaseLostError
	if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossRenewalUnavailable || !strings.Contains(err.Error(), "worker_renew") || !strings.Contains(err.Error(), "provider") {
		t.Fatalf("missing renewal did not fail closed with provider and method: %v", err)
	}
	if calls != 0 {
		t.Fatal("missing renewal admitted engine factory")
	}
}
