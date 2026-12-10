package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

type unavailableGuardedQueue struct{}

func (unavailableGuardedQueue) Enqueue(context.Context, LocalQueueSpec) error {
	return errors.New("legacy enqueue reached")
}
func (unavailableGuardedQueue) SubmitDispatch(context.Context, json.RawMessage) (hostproto.EnqueueResult, error) {
	return hostproto.EnqueueResult{}, errors.New("submission reached")
}
func (unavailableGuardedQueue) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return nil, daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "private-provider-canary", daemonproto.ErrorKindLifecycleRequired)
}
func TestGuardedLocalUnavailableBackendIsTyped(t *testing.T) {
	q := NewLocalEnqueuer(nil, unavailableGuardedQueue{})
	_, err := q.LifecycleBackend(t.Context())
	var refusal *ProviderLifecycleUnavailableError
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), "weft dispatch-recovery") || strings.Contains(err.Error(), "private-provider-canary") {
		t.Fatalf("missing backend lacks safe typed refusal: %v", err)
	}
}

type lifecycleDecodeProbe struct {
	daemonproto.DispatchLifecycleBackend
	calls    int
	mismatch bool
	cause    error
}

func (b *lifecycleDecodeProbe) Release(_ context.Context, p daemonproto.WorkSessionReleaseParams) (daemonproto.WorkSessionReleaseResult, error) {
	b.calls++
	id := p.SessionID
	if b.mismatch {
		id = "foreign-session"
	}
	return daemonproto.WorkSessionReleaseResult{Version: 1, PreparationID: p.PreparationID, SessionID: id, ProviderNamespace: p.ExpectedProviderNamespace, State: "released"}, b.cause
}
func TestCheckedLifecycleBackendDecodesBothEnds(t *testing.T) {
	p := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: "preparation", SessionID: "session", OwnershipToken: "private-owner-canary", ExpectedProviderNamespace: "namespace"}
	probe := new(lifecycleDecodeProbe)
	backend := NewCheckedLifecycleBackend(probe)
	bad := p
	bad.OwnershipToken = ""
	if _, err := backend.Release(t.Context(), bad); err == nil || probe.calls != 0 {
		t.Fatal("invalid authority reached direct backend")
	}
	if _, err := backend.Release(t.Context(), p); err != nil || probe.calls != 1 {
		t.Fatalf("valid release: %v", err)
	}
	probe.mismatch = true
	if _, err := backend.Release(t.Context(), p); err == nil || probe.calls != 2 {
		t.Fatal("foreign direct response accepted")
	}
	probe.cause = errors.New("private-owner-canary")
	_, err := backend.Release(t.Context(), p)
	if err == nil || strings.Contains(err.Error(), "private-owner-canary") || !errors.Is(err, probe.cause) {
		t.Fatal("direct backend diagnostics unsafe or cause lost")
	}
}
