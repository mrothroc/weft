package maintenance

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestM0TeardownDeadlinePreservesUnprovenCohort(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	ctx, finish, err := StartHost(t.Context(), root, "request")
	if err != nil {
		t.Fatal(err)
	}
	release, err := EnterHost(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	}()
	result := make(chan error, 1)
	go func() { result <- finish() }()
	timer := time.NewTimer(6 * time.Second)
	defer timer.Stop()
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("unproven teardown returned %v", err)
		}
	case <-timer.C:
		if err := release(); err != nil {
			t.Fatal(err)
		}
		<-result
		t.Fatal("teardown exceeded the shutdown bound")
	}
	lease := ctx.Value(hostCohortKey{}).(*Lease)
	if err := lease.registry.update(t.Context(), func(index *cohortIndex) error {
		record, ok := index.Cohorts[lease.record.ID]
		if !ok || record.Finished || !record.Closing || record.InFlight != 0 {
			t.Fatalf("timeout falsely certified drain: found=%v record=%+v", ok, record)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if activityCount(t, lease) != 1 {
		t.Error("timeout lost local call")
	}
	lock := publishCohortIntent(t, lease.registry, Intent{ID: "timeout", Digest: "digest", Interests: []Interest{{Root: root, Sources: []string{"source"}}}})
	requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := finish(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("late release changed cached timeout: %v", err)
	}
	requireCohortRefusal(t, lock.CheckQuiescent(t.Context(), Census{Complete: true}))
}

func TestM0NormalTeardownFinishesCohort(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	ctx, finish, err := StartHost(t.Context(), t.TempDir(), "request")
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	lease := ctx.Value(hostCohortKey{}).(*Lease)
	if err := lease.registry.update(t.Context(), func(index *cohortIndex) error {
		if record, ok := index.Cohorts[lease.record.ID]; ok && !record.Finished {
			t.Fatal("normal teardown remained unfinished")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
