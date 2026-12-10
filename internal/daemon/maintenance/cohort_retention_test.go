package maintenance

import (
	"context"
	"os"
	"testing"
)

func TestM0FinishedCohortsDoNotAccumulate(t *testing.T) {
	registry, interest, _ := cohortFixture(t)
	for range 5 {
		if err := registry.WithStart(t.Context(), interest, "request", func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(registry.directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	index, err := readCohortIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(index.Cohorts) != 0 {
		t.Fatalf("finished leases accumulate on ordinary requests: %d", len(index.Cohorts))
	}
}
