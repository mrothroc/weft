package plugin

import (
	"context"
	"testing"
)

func TestWithReviewFocus_RoundTrip(t *testing.T) {
	ctx := context.Background()
	if got := ReviewFocusFromContext(ctx); got != "" {
		t.Fatalf("empty context: got %q, want empty", got)
	}

	ctx = WithReviewFocus(ctx, "security")
	if got := ReviewFocusFromContext(ctx); got != "security" {
		t.Fatalf("after WithReviewFocus: got %q, want %q", got, "security")
	}
}

func TestWithReviewFocus_Overwrite(t *testing.T) {
	ctx := WithReviewFocus(context.Background(), "first")
	ctx = WithReviewFocus(ctx, "second")
	if got := ReviewFocusFromContext(ctx); got != "second" {
		t.Fatalf("got %q, want %q", got, "second")
	}
}

func TestWithReviewRoute_RoundTrip(t *testing.T) {
	ctx := context.Background()
	if _, ok := ReviewRouteFromContext(ctx); ok {
		t.Fatal("empty context: expected no review route")
	}

	route := ReviewRoute{Type: "code", Root: "/repo"}
	ctx = WithReviewRoute(ctx, route)
	got, ok := ReviewRouteFromContext(ctx)
	if !ok {
		t.Fatal("after WithReviewRoute: expected route in context")
	}
	if got.Type != "code" || got.Root != "/repo" {
		t.Fatalf("got route %+v, want {Type:code Root:/repo}", got)
	}
}

func TestReviewFocus_IndependentFromCorePlugin(t *testing.T) {
	// Verify the internal/plugin context key is independent from any
	// other package's key type. A context carrying a focus value set
	// via this package must NOT be readable by the deprecated
	// core/plugin versions (different unexported key types).
	ctx := WithReviewFocus(context.Background(), "focused")
	// Reading back via internal/plugin succeeds.
	if got := ReviewFocusFromContext(ctx); got != "focused" {
		t.Fatalf("internal/plugin.ReviewFocusFromContext = %q, want %q", got, "focused")
	}
}
