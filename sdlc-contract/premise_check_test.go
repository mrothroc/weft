package sdlccontract

import (
	"strings"
	"testing"
)

// TestPremiseCheckPinnedInSharedDocs pins the pre-dispatch premise check in the
// two shared topics that carry it: agent-supervision (the spawning template,
// where the coordinator completes the check before dispatching) and
// agent-onboarding (where a dispatched agent validates the fence it received
// before its first mutation, and reports-and-asks when the brief has none).
//
// The check exists because a brief is a set of claims, and an unchecked claim is
// one the executor refutes after the dispatch; the validation half is what lets
// the executor tell a derived fence from a guessed one.
func TestPremiseCheckPinnedInSharedDocs(t *testing.T) {
	const premiseTerms = "pre-dispatch premise check|observed|inferred|unverified|recorded revision|consumer"

	cases := []struct {
		name     string
		terms    []string
		required []string
	}{
		{
			name:  "agent-supervision",
			terms: strings.Split(premiseTerms, "|"),
			required: []string{
				// Headings, not bare phrases: the spawning template and the
				// onboarding topic cross-reference both sections by name, so a
				// bare phrase match would survive deleting the section itself.
				"## pre-dispatch premise check",
				"### fence derivation",
				// The fence is derived from a consumer search and its consumers
				// are listed; a fence with no consumers is an assumption.
				"list the consumers",
				// The spawning template asks for the premise record.
				"a premise record",
			},
		},
		{
			name:  "agent-onboarding",
			terms: strings.Split(premiseTerms, "|"),
			required: []string{
				// The message must reach the coordinator and ask rather than
				// stall or guess.
				"no fence or premise record",
				"ask for one",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := ReadDoc(tc.name)
			if err != nil {
				t.Fatalf("ReadDoc(%q): %v", tc.name, err)
			}
			// The docs are hard-wrapped; collapse whitespace so a phrase
			// assertion does not depend on where the wrap lands.
			flat := strings.Join(strings.Fields(strings.ToLower(string(data))), " ")
			for _, phrase := range append(tc.terms, tc.required...) {
				if !strings.Contains(flat, phrase) {
					t.Errorf("%s.md does not contain the required phrase %q", tc.name, phrase)
				}
			}
		})
	}
}
