package maintenance

import (
	"slices"
	"testing"
)

func TestM0CoordinatorLockKeysCanonicalOrder(t *testing.T) {
	_, a, intent := cohortFixture(t)
	b := Interest{Root: t.TempDir(), Aliases: []string{t.TempDir()}, Sources: []string{"z-source", "a-source", "z-source"}}
	intent.Interests = []Interest{b, a}
	first := coordinatorKeys(intent)
	if !slices.IsSorted(first) {
		t.Fatalf("lock acquisition has no total order: %q", first)
	}
	slices.Reverse(b.Sources)
	intent.Interests = []Interest{a, b}
	if second := coordinatorKeys(intent); !slices.Equal(first, second) {
		t.Fatalf("equivalent plans acquire different lock orders: %q / %q", first, second)
	}
}
func TestM0IntentPlanCannotBeRebound(t *testing.T) {
	r, _, intent := cohortFixture(t)
	original := publishCohortIntent(t, r, intent)
	if err := original.Close(); err != nil {
		t.Fatal(err)
	}
	intent.Digest = "changed"
	next, err := r.Acquire(t.Context(), intent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = next.Close() }()
	requireCohortRefusal(t, next.Publish(t.Context()))
	requireCohortRefusal(t, next.CheckQuiescent(t.Context(), Census{Complete: true}))
}
