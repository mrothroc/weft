package executor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"wefthq.dev/weft/core/gate"
)

func TestRevisionBudget(t *testing.T) {
	for _, limit := range []int{-2, 0, 1, 3} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			b := NewRevisionBudget(limit)
			if b.Limit() != max(0, limit) || b.Used() != 0 {
				t.Fatalf("initial budget=%+v", b)
			}
			for i := 0; i < max(0, limit); i++ {
				if !b.CanRerun() || b.Used() != i {
					t.Fatal("availability changed usage")
				}
				if !b.TryAdmitRerun() || b.Used() != i+1 {
					t.Fatal("admission did not consume exactly one credit")
				}
			}
			for i := 0; i < 2; i++ {
				if b.CanRerun() || b.TryAdmitRerun() || b.Used() != max(0, limit) {
					t.Fatal("admission exceeded effective limit")
				}
			}
		})
	}
	t.Run("concurrent_admission", func(t *testing.T) {
		b := NewRevisionBudget(7)
		var admitted atomic.Int32
		var group sync.WaitGroup
		for i := 0; i < 32; i++ {
			group.Add(1)
			go func() {
				defer group.Done()
				if b.TryAdmitRerun() {
					admitted.Add(1)
				}
			}()
		}
		group.Wait()
		if admitted.Load() != 7 || b.Used() != 7 {
			t.Fatal("admission exceeded effective limit")
		}
	})
}

func TestRevisionAdmissionAfterReadiness(t *testing.T) {
	for _, path := range []string{"denied", "engine_failure"} {
		t.Run(path, func(t *testing.T) {
			f := newRunnerContractFixture(t)
			f.lease.Contract.RevisionBudget = 1
			f.gates.fn = func(context.Context, int) (*gate.RunResult, error) { return runnerContractReject(), nil }
			if path == "denied" {
				f.source.progressErr = errors.New("revision progress denied")
			} else {
				f.engine.fn = func(context.Context, TaskLease) (gate.StageOutput, error) {
					if f.engine.calls == 2 {
						return gate.StageOutput{}, errors.New("engine failed after admission")
					}
					return gate.StageOutput{Data: "output"}, nil
				}
			}
			runtime := f.runtime(false, nil)
			err := runtime.Run(context.Background())
			if err == nil {
				t.Fatal("denied/failed execution completed")
			}
			wantUsed, wantEngines := 0, 1
			if path == "engine_failure" {
				wantUsed, wantEngines = 1, 2
			}
			if runtime.revisionBudget.Used() != wantUsed || f.engine.calls != wantEngines {
				t.Fatal("unadmitted rerun consumed revision credit")
			}
			f.trace.wantReports(t, "fail")
		})
	}
}
