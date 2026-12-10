package cli

import (
	"errors"
	"testing"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/plugin"
)

// TestMapPluginSchedulerError pins the wire-code -> neutral-sentinel mapping so
// host callers can errors.Is against the same daemon.Queue sentinels they use
// with the in-process SDLCQueueProvider.
func TestMapPluginSchedulerError(t *testing.T) {
	cases := []struct {
		code string
		want error
	}{
		{"NO_WORK", daemon.ErrNoWork},
		{"LEASE_CONFLICT", daemon.ErrLeaseConflict},
		{"LEASE_NOT_FOUND", daemon.ErrLeaseUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			got := mapPluginSchedulerError(&plugin.ProtocolError{Code: tc.code, Message: "x"})
			if !errors.Is(got, tc.want) {
				t.Fatalf("mapPluginSchedulerError(%s) = %v, want %v", tc.code, got, tc.want)
			}
		})
	}
}

// TestMapPluginSchedulerError_Passthrough asserts unknown protocol codes and
// non-protocol errors pass through unchanged.
func TestMapPluginSchedulerError_Passthrough(t *testing.T) {
	custom := errors.New("boom")
	if got := mapPluginSchedulerError(custom); !errors.Is(got, custom) {
		t.Fatalf("non-protocol error mutated: %v", got)
	}
	unknown := &plugin.ProtocolError{Code: "WEIRD", Message: "y"}
	if got := mapPluginSchedulerError(unknown); !errors.As(got, new(*plugin.ProtocolError)) {
		t.Fatalf("unknown protocol code should pass through, got %v", got)
	}
}

// TestPluginSchedulerBackend_SatisfiesNeutralInterfaces is the structural
// guarantee T2 relies on: the host driver implements BOTH neutral daemon
// interfaces with no plugins/weft-local types in its signatures.
func TestPluginSchedulerBackend_SatisfiesNeutralInterfaces(t *testing.T) {
	b := newPluginSchedulerBackend(nil)
	var _ daemon.Queue = b
	var _ daemon.ScopeProvider = b
}

// TestPluginSchedulerBackend_CurrentScopeCachesFrontier asserts CurrentScope
// returns a defensive copy of the last cached frontier (CurrentScope is the
// error-free read; Recompute/OnItemComplete refresh the cache).
func TestPluginSchedulerBackend_CurrentScopeCachesFrontier(t *testing.T) {
	b := newPluginSchedulerBackend(nil)
	if got := b.CurrentScope(); len(got) != 0 {
		t.Fatalf("fresh CurrentScope = %v, want empty (no Recompute yet)", got)
	}
	b.setFrontier([]string{"rel-1", "rel-2"})
	got := b.CurrentScope()
	if len(got) != 2 || got[0] != "rel-1" || got[1] != "rel-2" {
		t.Fatalf("CurrentScope = %v, want [rel-1 rel-2]", got)
	}
	// Mutating the returned slice must not corrupt the cache.
	got[0] = "mutated"
	if again := b.CurrentScope(); again[0] != "rel-1" {
		t.Fatal("CurrentScope returned a non-defensive copy")
	}
}
