package weftsdlc

import (
	"strings"
	"testing"
)

// TestPremiseCheckPinnedInCoordinatorSkills pins the pre-dispatch premise check
// and the fence-derivation rule in the two coordinator-facing skills. The
// premise check exists because a brief is a set of claims, and an unchecked
// claim is one the executor has to refute after the dispatch; the fence rule
// exists because a fence copied from the task text is an assumption rather than
// a measurement. Each subtest names the file it guards, and each required phrase
// is specific enough that deleting its rule fails this test rather than leaving
// it green on a non-empty file.
func TestPremiseCheckPinnedInCoordinatorSkills(t *testing.T) {
	// The premise record's vocabulary: a claim is observed, inferred or
	// unverified, and it is a claim about a recorded revision.
	sharedTerms := []string{
		// The heading itself is the anchor: this file references the premise
		// check as a cross-reference too, so a bare phrase match would survive
		// deletion of the section it is meant to guard.
		"## pre-dispatch premise check",
		"observed",
		"inferred",
		"unverified",
		"recorded revision",
		"consumer",
	}

	cases := []struct {
		file     string
		terms    []string
		required []string
	}{
		{
			file:  "agent-dispatch-burndown.md",
			terms: sharedTerms,
			required: []string{
				// A heading anchor: the premise check cross-references "Fence
				// derivation below", so a bare phrase would survive deletion.
				"### fence derivation",
				// The consumer search is the fence's source; a fence that lists no
				// consumers has not been derived.
				"list the consumers",
				// The brief must carry the premise record, or the executor cannot
				// validate the fence before its first mutation.
				"premise record",
			},
		},
		{
			file:  "coordinator-task-discipline.md",
			terms: sharedTerms,
			required: []string{
				// A refuted premise must be replaced in the task record before the
				// next dispatch, through the typed update and its field payload.
				"fence derivation",
				"tasks update --task-id",
				"update_fields",
				"re-deliver the correction",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			body, err := SkillsFS.ReadFile("skills/" + tc.file)
			if err != nil {
				t.Fatalf("read embedded skill %s: %v", tc.file, err)
			}
			// The skills are hard-wrapped; collapse whitespace so a phrase
			// assertion does not depend on where the wrap lands.
			flat := strings.Join(strings.Fields(strings.ToLower(string(body))), " ")
			for _, phrase := range append(tc.terms, tc.required...) {
				if !strings.Contains(flat, phrase) {
					t.Errorf("%s does not contain the required phrase %q", tc.file, phrase)
				}
			}
		})
	}
}
