package cli

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestDispatchOutputRejectsNilCancel(t *testing.T) {
	display, err := newDispatchOutput(t.Context(), io.Discard, nil)
	if display != nil {
		display.finish()
		_ = display.Close()
	}
	if err == nil || display != nil || !strings.Contains(err.Error(), "cancel") {
		t.Fatalf("nil invocation cancel: output=%v error=%v; want construction refusal", display, err)
	}
}

func TestDispatchOutputClose(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cancelled bool
	}{{"active-invocation", false}, {"cancelled-invocation", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			display, err := newDispatchOutput(ctx, io.Discard, cancel)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = display.Close() }()
			if tc.cancelled {
				cancel()
			}
			display.finish()
			var closer io.Closer = display
			for range 2 {
				if err := closer.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := display.shutdown.Err(); err != context.Canceled {
				t.Errorf("Close did not cancel the shutdown timer: %v", err)
			}
			if !tc.cancelled && ctx.Err() != nil {
				t.Error("output Close cancelled the active invocation")
			}
		})
	}
}
