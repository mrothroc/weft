package executor

import (
	"errors"
	"testing"
)

// Attribution stops at the first matching closure. A change already attributed
// to this run is not made incomplete by a later endpoint whose graph cannot be
// read.
func TestExternalEffectAttributionStopsAtFirstMatch(t *testing.T) {
	const root, destination, format = "/workspace", "destination", "sha1"
	novel := "1111111111111111111111111111111111111111"
	before := "2222222222222222222222222222222222222222"
	after := "3333333333333333333333333333333333333333"
	readable := effectGraphResult{ids: []string{novel}}
	unreadable := effectGraphResult{err: errors.New("graph unreadable")}
	for name, closures := range map[string][2]effectGraphResult{
		"match_then_unreadable": {readable, unreadable},
		"unreadable_then_match": {unreadable, readable},
	} {
		t.Run(name, func(t *testing.T) {
			r := &effectGraphReader{graphs: map[string]effectGraphResult{
				effectDigest([]string{root, destination, before, format}): closures[0],
				effectDigest([]string{root, destination, after, format}):  closures[1],
			}}
			m := &effectManifest{Branch: "weft/lease/run", Format: format, Novel: []string{novel}}
			change := ExternalRefChange{Destination: destination, Ref: "refs/heads/other", Before: before, After: after}
			associated, ignored, unknown := r.attribute(t.Context(), root, m, []ExternalRefChange{change})
			if len(associated) != 1 || ignored != 0 || unknown != 0 {
				t.Fatalf("attribution = %v ignored=%d unknown=%d, want the change attributed", associated, ignored, unknown)
			}
			if r.incomplete {
				t.Fatal("an attributed change marked the observation incomplete")
			}
		})
	}
	// Control: with no matching closure, an unreadable graph is still incomplete.
	r := &effectGraphReader{graphs: map[string]effectGraphResult{
		effectDigest([]string{root, destination, before, format}): unreadable,
		effectDigest([]string{root, destination, after, format}):  {ids: []string{before}},
	}}
	m := &effectManifest{Branch: "weft/lease/run", Format: format, Novel: []string{novel}}
	_, _, unknown := r.attribute(t.Context(), root, m, []ExternalRefChange{{Destination: destination, Ref: "refs/heads/other", Before: before, After: after}})
	if unknown != 1 || !r.incomplete {
		t.Fatalf("unattributed change with an unreadable graph: unknown=%d incomplete=%v", unknown, r.incomplete)
	}
}
