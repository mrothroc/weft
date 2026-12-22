package app

import (
	"context"
	"errors"
	"testing"
	coreplugin "wefthq.dev/weft/core/plugin"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type guardedProviderProbe struct {
	runContractProbe
	calls int
}

func (p *guardedProviderProbe) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	p.calls++
	return mcp.NewProtocolLifecycleBackend(nil), nil
}
func (p *guardedProviderProbe) SubmitGuarded(_ context.Context, params hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	p.calls++
	return hostproto.EnqueueResult{AdmissionKey: params.AcceptanceEffectID}, nil
}

func TestGuardedProviderPreservesOwnerLatch(t *testing.T) {
	p := new(guardedProviderProbe)
	latch := errors.New("owner changed")
	wrapper := &guardedDaemonEnqueuer{enqueuer: p, check: func(string) error { return latch }}
	port, ok := any(wrapper).(dispatch.GuardedProvider)
	if !ok {
		t.Fatal("binding wrapper hides guarded provider")
	}
	if _, err := port.LifecycleBackend(t.Context()); !errors.Is(err, latch) || p.calls != 0 {
		t.Fatal("backend crossed owner latch")
	}
	if _, err := port.SubmitGuarded(t.Context(), hostproto.EnqueueParams{}); !errors.Is(err, latch) || p.calls != 0 {
		t.Fatal("submission crossed owner latch")
	}
	latch = nil
	if _, err := port.LifecycleBackend(t.Context()); err != nil || p.calls != 1 {
		t.Fatal("backend not forwarded")
	}
	got, err := port.SubmitGuarded(t.Context(), hostproto.EnqueueParams{AcceptanceEffectID: "sentinel"})
	if err != nil || got.AdmissionKey != "sentinel" || p.calls != 2 {
		t.Fatal("guarded envelope not forwarded")
	}
	backend, err := port.LifecycleBackend(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	latch = errors.New("owner changed after backend acquisition")
	if _, err = backend.Read(t.Context(), daemonproto.DispatchLifecycleReadParams{}); !errors.Is(err, latch) {
		t.Fatalf("retained backend masked owner latch: %v", err)
	}
	latch = nil
	wrapper.enqueuer = new(runContractProbe)
	for _, call := range []func() error{func() error { _, err := port.LifecycleBackend(t.Context()); return err }, func() error { _, err := port.SubmitGuarded(t.Context(), hostproto.EnqueueParams{}); return err }} {
		var refusal *dispatch.ProviderLifecycleUnavailableError
		if err := call(); !errors.As(err, &refusal) {
			t.Fatalf("missing complete port was not typed: %v", err)
		}
	}
}

func TestResolveDaemonBindingsPoolAdmissionCheck(t *testing.T) {
	for _, tc := range []struct {
		name       string
		advertised bool
		wantReason string
		wantCalls  int
	}{
		{name: "advertised", advertised: true, wantReason: daemonproto.AdmissionReasonTaskHoldConflict, wantCalls: 1},
		{name: "unadvertised"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := characterizationAppIsolation(t)
			pm, router, provider := bindingFixture(t, root, false)
			if tc.advertised {
				owner, _ := pm.GetPlugin(provider.tag)
				component := owner.Discovered.Manifest.Components.Get("daemon")
				component.Capabilities = append(component.Capabilities, plugin.CapabilityDecl{
					Name: daemonproto.CapabilityPoolAdmissionCheck, Category: "execution", Trust: "local",
				})
			}
			bindings := resolveBindingFixture(t, root, router)
			checker, ok := bindings.Deps.LocalEnqueuer.(dispatch.PoolAdmissionChecker)
			if !ok {
				t.Fatal("owner binding dropped the pool admission check")
			}
			params := daemonproto.PoolAdmissionCheckParams{
				Version: 1, Placement: "pool", TaskID: "task", AdmissionKey: "key", ExpectedProviderNamespace: provider.tag,
			}
			reason, err := checker.CheckPoolAdmission(t.Context(), params)
			if calls := provider.count(daemonproto.MethodPoolAdmissionCheck); err != nil || reason != tc.wantReason || calls != tc.wantCalls {
				t.Fatalf("pool admission check: reason=%q calls=%d err=%v", reason, calls, err)
			}
		})
	}
}

func TestPoolOptionsRestartLatch(t *testing.T) {
	root := characterizationAppIsolation(t)
	pm, router, provider := bindingFixture(t, root, true)
	owner, _ := pm.GetPlugin(provider.tag)
	component := owner.Discovered.Manifest.Components.Get("daemon")
	component.Capabilities = append(component.Capabilities, plugin.CapabilityDecl{Name: daemonproto.CapabilityResolvePoolOptions, Category: "execution", Trust: "cloud"})
	snapshot := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(snapshot); err != nil {
		t.Fatal(err)
	}
	b := resolveBindingFixture(t, root, router)
	port, ok := b.Deps.Enqueuer.(dispatch.PoolOptionsResolver)
	if !ok || !port.DeclaresPoolOptions() {
		t.Fatal("lost selected declaration")
	}
	next := &characterizationAppTransport{tag: "replacement"}
	characterizationInsertAppPlugin(pm, next.tag, plugin.SourceUser, next, "daemon")
	setCharacterizationDaemonFleet(pm, next.tag, true)
	if _, err := pm.Reconcile(snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := port.ResolvePoolOptions(t.Context(), nil); !plugin.IsDaemonRestartRequired(err) || provider.count("resolve_pool_options")+next.count("resolve_pool_options") != 0 {
		t.Fatalf("resolution crossed owner change: %v", err)
	}
}
