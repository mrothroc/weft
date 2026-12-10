package maintenance

import (
	"context"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance/internal/projectcensus"
)

type censusMatcherCounter struct{ factories, lookups, direct int }

func (c *censusMatcherCounter) Matches(context.Context, string) (bool, error) {
	c.direct++
	return false, nil
}
func (c *censusMatcherCounter) CensusMatcher() func(context.Context, string) (bool, error) {
	c.factories++
	return func(context.Context, string) (bool, error) { c.lookups++; return false, nil }
}
func TestM0ProjectCensusUsesOneImageMatcher(t *testing.T) {
	r, table := projectCensusFixture()
	table.Processes = append(table.Processes, projectLiveRow())
	counter := &censusMatcherCounter{}
	r.Executables = counter
	if err := projectcensus.Classify(censusRequest(r), table); err != nil {
		t.Fatal(err)
	}
	if counter.factories != 1 || counter.lookups != 2 || counter.direct != 0 {
		t.Fatalf("factories=%d lookups=%d uncached=%d", counter.factories, counter.lookups, counter.direct)
	}
}
