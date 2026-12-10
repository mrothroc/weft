package maintenance

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestM0SequentialHostLifetimesEnrollFresh(t *testing.T) {
	for _, state := range []string{"finished", "closing", "native-closing"} {
		t.Run(state, func(t *testing.T) {
			registry, interest, _ := cohortFixture(t)
			seen := map[string]bool{}
			registry.replaced = func() {
				for id := range costIndex(t, registry).Cohorts {
					seen[id] = true
				}
			}
			first, finishFirst, err := startHost(t.Context(), registry, interest.Root, "first")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = finishFirst() }()
			old := first.Value(hostCohortKey{}).(*Lease)
			switch state {
			case "finished":
				err = finishFirst()
			case "closing":
				err = CloseHostIntake(first)
			case "native-closing":
				err = old.CloseIntake(t.Context())
			}
			if err != nil {
				t.Fatal(err)
			}
			second, finishSecond, err := startHost(first, registry, interest.Root, "second")
			if err != nil {
				t.Fatalf("second top-level lifetime refused: %v", err)
			}
			defer func() { _ = finishSecond() }()
			current := second.Value(hostCohortKey{}).(*Lease)
			if current.record.ID == old.record.ID || current.record.Nonce == old.record.Nonce {
				t.Fatal("second lifetime joined the closed first record")
			}
			nested, finishNested, err := startHost(second, registry, interest.Root, "nested-second")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = finishNested() }()
			if nested.Value(hostCohortKey{}).(*Lease).record.ID != current.record.ID {
				t.Fatal("nested second lifetime did not join its new cohort")
			}
			if len(seen) != 2 {
				t.Fatalf("created %d durable records, want exactly 2", len(seen))
			}
			if err = finishFirst(); err != nil {
				t.Fatal(err)
			}
			if err = finishSecond(); err != nil {
				t.Fatal(err)
			}
			if _, ok := costIndex(t, registry).Cohorts[current.record.ID]; !ok {
				t.Fatal("second cohort finished before its nested lifetime")
			}
			if err = finishNested(); err != nil {
				t.Fatal(err)
			}
			if len(costIndex(t, registry).Cohorts) != 0 {
				t.Fatal("completed sequential lifetimes left records")
			}
			t.Logf("durable records created=%d; second and nested share a fresh identity", len(seen))
		})
	}
}

func TestM0RestartedHostLifetimeRechecksIntent(t *testing.T) {
	registry, interest, intent := cohortFixture(t)
	first, finish, err := startHost(t.Context(), registry, interest.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	if err = finish(); err != nil {
		t.Fatal(err)
	}
	publishCohortIntent(t, registry, intent)
	_, _, err = startHost(first, registry, interest.Root, "second")
	requireCohortRefusal(t, err)
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Session != intent.ID {
		t.Fatalf("fresh enrollment missed the live intent: %v", err)
	}
	if len(costIndex(t, registry).Cohorts) != 0 {
		t.Fatal("refused restart created a durable record")
	}
}

func TestM0SequentialHostSelectsCurrentRuntime(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	first, finishFirst, err := StartHost(t.Context(), root, "first")
	if err != nil {
		t.Fatal(err)
	}
	if err = finishFirst(); err != nil {
		t.Fatal(err)
	}
	runtimeenv.SetRuntimeRoot(t)
	second, finishSecond, err := StartHost(first, root, "second")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = finishSecond() }()
	old := first.Value(hostCohortKey{}).(*Lease)
	current := second.Value(hostCohortKey{}).(*Lease)
	if old.registry.directory == current.registry.directory || old.record.ID == current.record.ID {
		t.Fatal("new top-level lifetime retained its closed runtime")
	}
	nested, finishNested, err := StartHost(second, root, "nested")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = finishNested() }()
	if nested.Value(hostCohortKey{}).(*Lease).record.ID != current.record.ID {
		t.Fatal("nested scope did not use the current cohort")
	}
}

func TestM0ClosedScopeStillRefusesWorkAfterRestart(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	first, finishFirst, err := StartHost(context.Background(), root, "first")
	if err != nil {
		t.Fatal(err)
	}
	if err = finishFirst(); err != nil {
		t.Fatal(err)
	}
	second, finishSecond, err := StartHost(first, root, "second")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = finishSecond() }()
	_, err = EnterHost(first, root)
	requireCohortRefusal(t, err)
	done, err := EnterHost(second, root)
	if err != nil {
		t.Fatal(err)
	}
	if err = done(); err != nil {
		t.Fatal(err)
	}
}

func TestM0NativeClosingSelectsCurrentRuntime(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	first, finishFirst, err := StartHost(t.Context(), root, "first")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = finishFirst() }()
	old := first.Value(hostCohortKey{}).(*Lease)
	if err = old.CloseIntake(t.Context()); err != nil {
		t.Fatal(err)
	}
	runtimeenv.SetRuntimeRoot(t)
	second, finishSecond, err := StartHost(first, root, "second")
	if err != nil {
		t.Fatalf("native closing state prevented fresh runtime selection: %v", err)
	}
	defer func() { _ = finishSecond() }()
	current := second.Value(hostCohortKey{}).(*Lease)
	if current.record.ID == old.record.ID || current.registry.directory == old.registry.directory {
		t.Fatal("new lifetime reused native closing cohort")
	}
	_, err = EnterHost(first, root)
	requireCohortRefusal(t, err)
}
