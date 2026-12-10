package main

// review_context_guard_test.go verifies that the review-context identifiers
// (WithReviewFocus, ReviewFocusFromContext, ReviewRoute, WithReviewRoute,
// ReviewRouteFromContext) are rejected when reintroduced as top-level
// declarations anywhere in core/internal/process paths.
//
// Context: the backcompat shims in core/plugin/transport.go were deleted in
// R2 Phase 2. The canonical definitions now live exclusively in
// internal/plugin/review_context.go (guarded by purity-allow:canonical-definition
// markers). Reintroducing any of these names without that exemption is a
// purity violation — this test is the exit-gate proof.

import (
	"strings"
	"testing"
)

// TestWalker_ForbiddenIdentifier_ReviewContextShims_Fails proves that the
// lint guard rejects a reintroduction of the deleted core/plugin shims.
func TestWalker_ForbiddenIdentifier_ReviewContextShims_Fails(t *testing.T) {
	t.Run("ReviewRoute_type", func(t *testing.T) {
		src := `package fixture

type ReviewRoute struct {
	Type string
	Root string
}
`
		dir := writeTempFile(t, "bad.go", src)
		got, err := lint(dir)
		if err != nil {
			t.Fatalf("lint: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("expected 1 violation for ReviewRoute, got %d: %+v", len(got), got)
		}
		if got[0].name != "ReviewRoute" {
			t.Errorf("violation name = %q, want %q", got[0].name, "ReviewRoute")
		}
		if got[0].kind != "forbidden-identifier" {
			t.Errorf("violation kind = %q, want forbidden-identifier", got[0].kind)
		}
		if !strings.Contains(got[0].message, "internal/plugin") {
			t.Errorf("violation message should mention internal/plugin: %q", got[0].message)
		}
	})

	for _, name := range []string{
		"WithReviewFocus",
		"ReviewFocusFromContext",
		"WithReviewRoute",
		"ReviewRouteFromContext",
	} {
		t.Run(name+"_func", func(t *testing.T) {
			src := `package fixture

func ` + name + `() {}
`
			dir := writeTempFile(t, "bad.go", src)
			got, err := lint(dir)
			if err != nil {
				t.Fatalf("lint: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("expected 1 violation for %s, got %d: %+v", name, len(got), got)
			}
			if got[0].name != name {
				t.Errorf("violation name = %q, want %q", got[0].name, name)
			}
			if got[0].kind != "forbidden-identifier" {
				t.Errorf("violation kind = %q, want forbidden-identifier", got[0].kind)
			}
		})
	}
}

// TestWalker_ForbiddenIdentifier_ReviewContextShims_AllowlistPasses verifies
// that a purity-allow marker still exempts the identifier (e.g. the canonical
// definition itself needs this pattern).
func TestWalker_ForbiddenIdentifier_ReviewContextShims_AllowlistPasses(t *testing.T) {
	src := `package fixture

// purity-allow:canonical-definition
func WithReviewFocus() {}

type ReviewRoute struct { // purity-allow:canonical-definition
	Type string
}
`
	dir := writeTempFile(t, "canonical.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 violations with purity-allow:canonical-definition marker, got %d: %+v", len(got), got)
	}
}
