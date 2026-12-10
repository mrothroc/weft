package daemonqueue_test

import (
	"testing"

	"wefthq.dev/weft/internal/testutil/fixture"
)

func TestCoreOrchestratesWidgetWithoutSDLC(t *testing.T) {
	// This package intentionally imports neither plugins/weft-local nor
	// internal/model. The only queue contract visible here is daemon.Queue.
	widget := fixture.NewWidget("w-core-only", "Core only", "purple")

	quest, provider := runWidgetThroughFixtureDaemon(t, widget)

	if quest.Task.ID != widget.ID {
		t.Fatalf("quest task ID = %q, want %q", quest.Task.ID, widget.ID)
	}
	if got := quest.Context.Extra["widget.color"]; got != widget.Color {
		t.Fatalf("widget.color = %v, want %s", got, widget.Color)
	}
	if _, ok := provider.Done(widget.ID); !ok {
		t.Fatalf("widget %q was not acked", widget.ID)
	}
}

func TestGenericLoopRunsWithSDLCDisabled(t *testing.T) {
	// Disabling SDLC means not registering or wiring the SDLC provider at all.
	// The core daemon receives only the provider-neutral daemon.Queue plus the
	// fixture hydrator, and the generic loop still dispatches and acks work.
	widget := fixture.NewWidget("w-fixture-only", "Fixture only", "orange")

	quest, provider := runWidgetThroughFixtureDaemon(t, widget)

	if quest.Task.ID != widget.ID {
		t.Fatalf("quest task ID = %q, want %q", quest.Task.ID, widget.ID)
	}
	if _, ok := provider.Done(widget.ID); !ok {
		t.Fatalf("widget %q was not acked", widget.ID)
	}
}
