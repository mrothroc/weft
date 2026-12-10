package cli

import (
	"errors"
	"strings"
	"testing"

	daemonevent "wefthq.dev/weft/internal/daemon/event"
	daemonscheduler "wefthq.dev/weft/internal/daemon/scheduler"
	daemonsession "wefthq.dev/weft/internal/daemon/session"
	"wefthq.dev/weft/internal/plugin"
)

// TestPluginLifecycleBackend_SatisfiesNeutralInterfaces is the structural
// guarantee T2b relies on: the host driver implements the task-id-keyed neutral
// daemon interfaces with no plugins/weft-local types in its signatures, so it can
// be wired into the neutral protocol ports with zero domain leakage.
func TestPluginLifecycleBackend_SatisfiesNeutralInterfaces(t *testing.T) {
	b := newPluginLifecycleBackend(nil)
	var _ daemonscheduler.TaskClaimReleaser = b
	var _ daemonevent.TaskUpdater = b
	var _ daemonevent.EscalationCreator = b
	var _ daemonsession.TaskLister = b
}

// TestPluginLifecycleWorkSessionFuncs_NonNil asserts the work-session factory
// funcs return non-nil callables. Their return types are statically the neutral
// daemon.BeginWorkSessionFunc / EndWorkSessionFunc (proven by the func
// signatures themselves), which is the typed seam T2b wires into
// the public work-session protocol.
func TestPluginLifecycleWorkSessionFuncs_NonNil(t *testing.T) {
	if daemonLifecycleBeginWorkSession(nil) == nil {
		t.Fatal("daemonLifecycleBeginWorkSession returned nil")
	}
	if daemonLifecycleEndWorkSession(nil) == nil {
		t.Fatal("daemonLifecycleEndWorkSession returned nil")
	}
}

// TestPluginLifecycleBackend_AdvertisesReleaseOnlyClaimAxis pins the claimer
// seam by construction: the lifecycle backend implements the release-only
// TaskClaimReleaser but NOT the composed TaskClaimer (no Claim/MarkFailed).
// Claiming is owned by the queue lease; task-failure marking is owned by the
// TaskUpdater (FailTask). This is the contract-honest replacement for the
// former hard-erroring Claim/MarkFailed stubs: a consumer that needs to Claim
// can no longer be wired with this backend by mistake — it won't type-check.
func TestPluginLifecycleBackend_AdvertisesReleaseOnlyClaimAxis(t *testing.T) {
	var b any = newPluginLifecycleBackend(nil)
	if _, ok := b.(daemonscheduler.TaskClaimReleaser); !ok {
		t.Fatal("lifecycle backend must implement TaskClaimReleaser")
	}
	if _, ok := b.(daemonscheduler.TaskClaimer); ok {
		t.Fatal("lifecycle backend must NOT implement the composed TaskClaimer (Claim/MarkFailed are not its surface)")
	}
	// FailTask (the real failure surface) is wired via TaskUpdater.
	if _, ok := b.(daemonevent.TaskUpdater); !ok {
		t.Fatal("lifecycle backend must implement TaskUpdater (FailTask is the real failure surface)")
	}
}

// TestEndWorkSessionFunc_EmptySessionNoop asserts ending with an empty session id
// is a benign no-op (no route call attempted; nil router would panic otherwise).
func TestEndWorkSessionFunc_EmptySessionNoop(t *testing.T) {
	end := daemonLifecycleEndWorkSession(nil)
	// nil router: a route attempt would panic. An empty session id must short
	// circuit before routing.
	end(t.Context(), "", "ended")
}

// TestMapPluginLifecycleError asserts protocol-coded errors surface as
// descriptive errors carrying the code rather than being swallowed — a lifecycle
// surface fault (gate denial / store error) is a genuine error that must abort
// the operation.
func TestMapPluginLifecycleError(t *testing.T) {
	for _, code := range []string{"INVALID_PARAMS", "INTERNAL"} {
		got := mapPluginLifecycleError(&plugin.ProtocolError{Code: code, Message: "detail"})
		if got == nil {
			t.Fatalf("%s mapped to nil error", code)
		}
		if !strings.Contains(got.Error(), code) {
			t.Errorf("error for %s = %q, want it to mention the code", code, got.Error())
		}
	}
}

// TestMapPluginLifecycleError_Passthrough asserts non-protocol errors pass
// through unchanged.
func TestMapPluginLifecycleError_Passthrough(t *testing.T) {
	custom := errors.New("boom")
	if got := mapPluginLifecycleError(custom); !errors.Is(got, custom) {
		t.Fatalf("non-protocol error mutated: %v", got)
	}
}
