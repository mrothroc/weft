package mcp

import (
	"testing"

	"wefthq.dev/weft/internal/freshness"
)

// This file proves the remedy switch stays EXHAUSTIVE over the vocabulary.
//
// stalenessRemedyFor is a switch with NO default arm, so a reason it does not
// handle returns ok=false. That is the whole point: a switch with a default arm
// could not express "every other vocabulary reason has a case", so a newly
// minted reason would silently receive the generic advice. Here a missing case
// is an observable failure.
//
// The test does not read a second copy of the reason list. It iterates
// freshness.AllReasons(), so adding a reason to the vocabulary fails this test
// until the reason is either given a remedy or explicitly listed as generic.

// genericRemedyReasons are the vocabulary reasons that intentionally have no
// specific remedy: the check was opted out of, so there is nothing to remedy.
var genericRemedyReasons = map[freshness.Reason]bool{
	freshness.ReasonStalenessCheckDisabled: true,
}

// TestStalenessRemedyExhaustiveOverVocabulary is the exhaustiveness proof for
// the remedy switch. Removing a case makes it fail naming the reason.
func TestStalenessRemedyExhaustiveOverVocabulary(t *testing.T) {
	// path/sourceRoot are set so the reason-specific fmt.Sprintf branches
	// produce their real text rather than an empty interpolation.
	s := stalenessStatus{path: "/tmp/weft", sourceRoot: "/tmp/src", reason: string(freshness.ReasonBinaryRebuiltAfterStart)}

	for _, reason := range freshness.AllReasons() {
		t.Run(string(reason), func(t *testing.T) {
			got, ok := stalenessRemedyFor(s, reason)
			if genericRemedyReasons[reason] {
				if ok {
					t.Fatalf("reason %q is listed as intentionally generic but stalenessRemedyFor handled it with %q; remove it from genericRemedyReasons or delete its case", string(reason), got)
				}
				if got != "" {
					t.Fatalf("reason %q returned ok=false but non-empty text %q", string(reason), got)
				}
				if full := stalenessRemedy(stalenessStatus{reason: string(reason)}); full != genericStalenessRemedy {
					t.Fatalf("reason %q should fall back to the generic remedy, got %q", string(reason), full)
				}
				return
			}
			if !ok {
				t.Fatalf("reason %q has no case in stalenessRemedyFor: a missing case must fail, not fall through to generic advice. Add a case for it, or list it in genericRemedyReasons if generic advice is correct.", string(reason))
			}
			if got == "" {
				t.Fatalf("reason %q has a case whose remedy is empty", string(reason))
			}
			if got == genericStalenessRemedy {
				t.Fatalf("reason %q returns the generic remedy from its own case; that is indistinguishable from a missing case", string(reason))
			}
		})
	}
}

// TestStalenessRemedyCoversEveryReasonExactlyOnce guards the classification
// itself: every vocabulary reason must be either handled or deliberately
// generic, never both and never unclassified. This is the assertion that makes
// adding a 13th reason a test failure.
func TestStalenessRemedyCoversEveryReasonExactlyOnce(t *testing.T) {
	handled := 0
	for _, reason := range freshness.AllReasons() {
		if genericRemedyReasons[reason] {
			continue
		}
		if _, ok := stalenessRemedyFor(stalenessStatus{}, reason); !ok {
			t.Errorf("reason %q is neither handled by stalenessRemedyFor nor listed in genericRemedyReasons; classify it", string(reason))
			continue
		}
		handled++
	}
	wantHandled := len(freshness.AllReasons()) - len(genericRemedyReasons)
	if handled != wantHandled {
		t.Fatalf("handled %d reasons, want %d (vocabulary has %d, %d intentionally generic)", handled, wantHandled, len(freshness.AllReasons()), len(genericRemedyReasons))
	}
}

// TestStalenessRemedyUnknownReasonIsGeneric documents the fallback's reach: a
// token that is not in the vocabulary still gets advice rather than an empty
// string, so an unrecognised envelope cannot print nothing.
func TestStalenessRemedyUnknownReasonIsGeneric(t *testing.T) {
	got := stalenessRemedy(stalenessStatus{reason: "not_a_vocabulary_reason"})
	if got != genericStalenessRemedy {
		t.Fatalf("unknown reason remedy = %q, want generic remedy", got)
	}
}
