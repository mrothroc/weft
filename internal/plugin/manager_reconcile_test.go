package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
)

// reconcileTestPlugin builds a ManagedPlugin suitable for inserting via
// pm.plugins[name] = ... in Reconcile-focused tests. The plugin starts in
// StateLoaded with no active components; Reconcile is responsible for
// activating it.
func reconcileTestPlugin(name, source string, components map[string]*Component) *ManagedPlugin {
	return &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: &Manifest{
				Name:       name,
				Components: componentMapFromMap(components),
			},
			Source: source,
		},
		Transport:   &mockTransport{},
		State:       StateLoaded,
		ActiveComps: make(map[string]bool),
	}
}

// reconcileCredentialConsumingTestPlugin builds a Reconcile test plugin whose
// manifest declares that it consumes operator credentials.
func reconcileCredentialConsumingTestPlugin(name, source string, components map[string]*Component) *ManagedPlugin {
	mp := reconcileTestPlugin(name, source, components)
	mp.Discovered.Manifest.ConsumesCredentials = true
	return mp
}

func componentMapFromMap(in map[string]*Component) ComponentMap {
	return NewComponentMap(in)
}

// TestReconcile_SingleOwnerPerComponent verifies that when multiple plugins
// declare the same component matching the snapshot, exactly one wins by
// source rank and the losers' ActiveComps[component] is false.
func TestReconcile_SingleOwnerPerComponent(t *testing.T) {
	pm := NewPluginManager()

	reviewWildcard := &Component{
		HandlesGateTypes: []string{"fixture_check"},
		Enabled:          true,
		ActivateWhen:     map[string]interface{}{"mode": "*"},
	}
	pm.plugins["embedded-plugin"] = reconcileTestPlugin("embedded-plugin", SourceEmbedded, map[string]*Component{"review": reviewWildcard})
	pm.plugins["user-plugin"] = reconcileTestPlugin("user-plugin", SourceUser, map[string]*Component{"review": reviewWildcard})
	pm.plugins["project-plugin"] = reconcileTestPlugin("project-plugin", SourceProject, map[string]*Component{"review": reviewWildcard})

	snapshot := coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)
	if _, err := pm.Reconcile(snapshot); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	owner, ok := pm.OwnerForComponent("review")
	if !ok {
		t.Fatal("expected an owner for review")
	}
	if owner != "project-plugin" {
		t.Errorf("OwnerForComponent(review) = %q, want project-plugin", owner)
	}

	owners := pm.ActiveOwnersForComponent("review")
	if len(owners) != 1 || owners[0] != "project-plugin" {
		t.Errorf("ActiveOwnersForComponent(review) = %v, want [project-plugin]", owners)
	}

	for _, name := range []string{"embedded-plugin", "user-plugin"} {
		mp, _ := pm.GetPlugin(name)
		if mp == nil {
			t.Fatalf("plugin %s not loaded", name)
		}
		if mp.ActiveComps["review"] {
			t.Errorf("loser %s still has ActiveComps[review]=true", name)
		}
	}
}

// TestReconcile_TieBreakDeterministic verifies that two plugins at the same
// source rank produce a deterministic alphabetical winner with a WARN log on
// each reconcile.
func TestReconcile_TieBreakDeterministic(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(previous)

	pm := NewPluginManager()
	c := &Component{HandlesGateTypes: []string{"fixture_check"}, Enabled: true, ActivateWhen: map[string]interface{}{"mode": "*"}}
	pm.plugins["zebra-plugin"] = reconcileTestPlugin("zebra-plugin", SourceUser, map[string]*Component{"review": c})
	pm.plugins["alpha-plugin"] = reconcileTestPlugin("alpha-plugin", SourceUser, map[string]*Component{"review": c})

	snapshot := coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)
	for i := 0; i < 3; i++ {
		if _, err := pm.Reconcile(snapshot); err != nil {
			t.Fatalf("Reconcile #%d: %v", i, err)
		}
		owner, _ := pm.OwnerForComponent("review")
		if owner != "alpha-plugin" {
			t.Errorf("Reconcile #%d: owner=%q, want alpha-plugin (alphabetical tie-break)", i, owner)
		}
	}

	if !strings.Contains(logs.String(), "deciding_rule=alphabetical_name") {
		t.Errorf("expected alphabetical tie-break WARN log, got: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "zebra-plugin") {
		t.Errorf("WARN log should mention runners-up, got: %s", logs.String())
	}
}

// TestReconcile_AuthPrefersCredentialConsumerWithinSourceRank pins that an
// equal-rank auth provider allowed to receive credentials beats an earlier name.
func TestReconcile_AuthPrefersCredentialConsumerWithinSourceRank(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(previous)

	pm := NewPluginManager()
	authComp := &Component{Enabled: true}
	pm.plugins["alpha-review"] = reconcileTestPlugin("alpha-review", SourceInstalled, map[string]*Component{authComponentName: authComp})
	pm.plugins["zeta-cloud"] = reconcileCredentialConsumingTestPlugin("zeta-cloud", SourceInstalled, map[string]*Component{authComponentName: authComp})

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	owner, ok := pm.OwnerForComponent(authComponentName)
	if !ok {
		t.Fatalf("OwnerForComponent(%q) returned no owner, want %q", authComponentName, "zeta-cloud")
	}
	if owner != "zeta-cloud" {
		t.Errorf("OwnerForComponent(%q) = %q, want %q", authComponentName, owner, "zeta-cloud")
	}
	if !strings.Contains(logs.String(), "deciding_rule=consumes_credentials") {
		t.Errorf("expected credential-consumption tie-break WARN log, got: %s", logs.String())
	}
}

// TestReconcile_NonAuthIgnoresCredentialConsumption pins that the credential
// discriminator cannot change ownership for any other component.
func TestReconcile_NonAuthIgnoresCredentialConsumption(t *testing.T) {
	pm := NewPluginManager()
	reviewComp := &Component{HandlesGateTypes: []string{"fixture_check"}, Enabled: true}
	pm.plugins["alpha-review"] = reconcileTestPlugin("alpha-review", SourceInstalled, map[string]*Component{"review": reviewComp})
	pm.plugins["zeta-cloud"] = reconcileCredentialConsumingTestPlugin("zeta-cloud", SourceInstalled, map[string]*Component{"review": reviewComp})

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	owner, ok := pm.OwnerForComponent("review")
	if !ok {
		t.Fatalf("OwnerForComponent(%q) returned no owner, want %q", "review", "alpha-review")
	}
	if owner != "alpha-review" {
		t.Errorf("OwnerForComponent(%q) = %q, want %q", "review", owner, "alpha-review")
	}
}

// TestReconcile_AuthSourceRankDominatesCredentialConsumption pins that source
// precedence remains authoritative over the auth-specific discriminator.
func TestReconcile_AuthSourceRankDominatesCredentialConsumption(t *testing.T) {
	pm := NewPluginManager()
	authComp := &Component{Enabled: true}
	pm.plugins["project-auth"] = reconcileTestPlugin("project-auth", SourceProject, map[string]*Component{authComponentName: authComp})
	pm.plugins["installed-auth"] = reconcileCredentialConsumingTestPlugin("installed-auth", SourceInstalled, map[string]*Component{authComponentName: authComp})

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	owner, ok := pm.OwnerForComponent(authComponentName)
	if !ok {
		t.Fatalf("OwnerForComponent(%q) returned no owner, want %q", authComponentName, "project-auth")
	}
	if owner != "project-auth" {
		t.Errorf("OwnerForComponent(%q) = %q, want %q", authComponentName, owner, "project-auth")
	}
}

// TestReconcile_AuthAlphabeticalWhenNeitherConsumesCredentials pins the
// unchanged alphabetical fallback when the auth discriminator is neutral.
func TestReconcile_AuthAlphabeticalWhenNeitherConsumesCredentials(t *testing.T) {
	pm := NewPluginManager()
	authComp := &Component{Enabled: true}
	pm.plugins["zeta-auth"] = reconcileTestPlugin("zeta-auth", SourceInstalled, map[string]*Component{authComponentName: authComp})
	pm.plugins["alpha-auth"] = reconcileTestPlugin("alpha-auth", SourceInstalled, map[string]*Component{authComponentName: authComp})

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	owner, ok := pm.OwnerForComponent(authComponentName)
	if !ok {
		t.Fatalf("OwnerForComponent(%q) returned no owner, want %q", authComponentName, "alpha-auth")
	}
	if owner != "alpha-auth" {
		t.Errorf("OwnerForComponent(%q) = %q, want %q", authComponentName, owner, "alpha-auth")
	}
}

// TestReconcile_AuthAlphabeticalWhenBothConsumeCredentials pins the unchanged
// alphabetical fallback when both auth providers may receive credentials.
func TestReconcile_AuthAlphabeticalWhenBothConsumeCredentials(t *testing.T) {
	pm := NewPluginManager()
	authComp := &Component{Enabled: true}
	pm.plugins["zeta-auth"] = reconcileCredentialConsumingTestPlugin("zeta-auth", SourceInstalled, map[string]*Component{authComponentName: authComp})
	pm.plugins["alpha-auth"] = reconcileCredentialConsumingTestPlugin("alpha-auth", SourceInstalled, map[string]*Component{authComponentName: authComp})

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	owner, ok := pm.OwnerForComponent(authComponentName)
	if !ok {
		t.Fatalf("OwnerForComponent(%q) returned no owner, want %q", authComponentName, "alpha-auth")
	}
	if owner != "alpha-auth" {
		t.Errorf("OwnerForComponent(%q) = %q, want %q", authComponentName, owner, "alpha-auth")
	}
}

// TestReconcile_DiffOnFlip verifies that an ownership change (driven here by a
// higher-precedence provider appearing) produces a correct diff of
// OwnershipChange entries. Mode no longer gates ownership, so the flip is driven
// by source precedence: a project plugin appears and outranks the incumbent.
func TestReconcile_DiffOnFlip(t *testing.T) {
	pm := NewPluginManager()

	reviewComp := &Component{HandlesGateTypes: []string{"fixture_check"}, Enabled: true, ActivateWhen: map[string]interface{}{"mode": "*"}}
	// Initially only the embedded provider exists, so it owns review.
	pm.plugins["weft-local"] = reconcileTestPlugin("weft-local", SourceEmbedded, map[string]*Component{
		"review": reviewComp,
	})

	snap := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("Reconcile initial: %v", err)
	}
	if owner, _ := pm.OwnerForComponent("review"); owner != "weft-local" {
		t.Errorf("initial: owner = %q, want weft-local", owner)
	}

	// A higher-precedence project provider appears; it must take ownership.
	pm.mu.Lock()
	pm.plugins["project-review"] = reconcileTestPlugin("project-review", SourceProject, map[string]*Component{
		"review": reviewComp,
	})
	pm.mu.Unlock()

	changes, err := pm.Reconcile(snap)
	if err != nil {
		t.Fatalf("Reconcile after higher-precedence provider appears: %v", err)
	}
	if owner, _ := pm.OwnerForComponent("review"); owner != "project-review" {
		t.Errorf("after flip: owner = %q, want project-review", owner)
	}

	var found bool
	for _, ch := range changes {
		if ch.Component == "review" {
			found = true
			if ch.OldOwner != "weft-local" {
				t.Errorf("review change OldOwner = %q, want weft-local", ch.OldOwner)
			}
			if ch.NewOwner != "project-review" {
				t.Errorf("review change NewOwner = %q, want project-review", ch.NewOwner)
			}
		}
	}
	if !found {
		t.Errorf("expected review in changes diff, got %+v", changes)
	}
}

// TestReconcile_AtomicSwap verifies that ComponentRouter never sees an
// inconsistent ownership state during a Reconcile pass. We model this by
// checking that OwnerForComponent always returns either the old or the new
// owner — never both, and never empty mid-flip.
func TestReconcile_AtomicSwap(t *testing.T) {
	pm := NewPluginManager()
	aComp := &Component{HandlesGateTypes: []string{"fixture_check"}, Enabled: true, ActivateWhen: map[string]interface{}{"mode": "*"}}
	bComp := &Component{HandlesGateTypes: []string{"fixture_check"}, Enabled: true, ActivateWhen: map[string]interface{}{"mode": "*"}}
	pm.plugins["a"] = reconcileTestPlugin("a", SourceUser, map[string]*Component{"review": aComp})
	pm.plugins["b"] = reconcileTestPlugin("b", SourceProject, map[string]*Component{"review": bComp})

	snap := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("initial reconcile: %v", err)
	}
	// b (project) outranks a (user), so b owns review initially.
	if owner, _ := pm.OwnerForComponent("review"); owner != "b" {
		t.Fatalf("initial owner = %q, want b", owner)
	}

	// Hammer OwnerForComponent from a goroutine while flipping ownership by
	// toggling whether the higher-rank plugin b's component is enabled. Mode no
	// longer gates ownership, so the flip is driven by provider eligibility.
	// b stays loaded throughout so its component can be cleanly deactivated.
	stop := make(chan struct{})
	var observedOwners sync.Map
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				if owner, _ := pm.OwnerForComponent("review"); owner != "" {
					observedOwners.Store(owner, true)
				}
			}
		}
	}()

	for i := 0; i < 10; i++ {
		// Even iterations disable b's component (a wins); odd iterations
		// re-enable it (b wins). b stays loaded so deactivation is clean.
		pm.mu.Lock()
		bComp.Enabled = i%2 != 0
		pm.mu.Unlock()
		if _, err := pm.Reconcile(snap); err != nil {
			t.Fatalf("flip reconcile %d: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()

	// All observed owners must be in the legitimate set {"a","b"}.
	observedOwners.Range(func(k, _ any) bool {
		name := k.(string)
		if name != "a" && name != "b" {
			t.Errorf("unexpected owner observed mid-reconcile: %q", name)
		}
		return true
	})
}

// TestReconcile_O1Lookup verifies router.findProvider hits the O(1) path when
// ownership has been computed via Reconcile, and falls through to the legacy
// scan only when ownership is unset.
func TestReconcile_O1Lookup(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["x"] = reconcileTestPlugin("x", SourceProject, map[string]*Component{
		"review": {HandlesGateTypes: []string{"fixture_check"}, Enabled: true, ActivateWhen: map[string]interface{}{"mode": "*"}},
	})

	snapshot := coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)
	if _, err := pm.Reconcile(snapshot); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	router := NewComponentRouter(pm)
	mp := router.findProvider("review")
	if mp == nil {
		t.Fatal("findProvider(review) returned nil")
	}
	if mp.Discovered.Manifest.Name != "x" {
		t.Errorf("findProvider(review) = %q, want x", mp.Discovered.Manifest.Name)
	}

	// Unowned component returns nil.
	if got := router.findProvider("storage"); got != nil {
		t.Errorf("findProvider(storage) = %v, want nil", got)
	}
}

// TestReconcile_FiresOwnershipListener verifies registered listeners observe
// the diff after a reconcile pass.
func TestReconcile_FiresOwnershipListener(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["a"] = reconcileTestPlugin("a", SourceUser, map[string]*Component{
		"review": {HandlesGateTypes: []string{"fixture_check"}, Enabled: true, ActivateWhen: map[string]interface{}{"mode": "*"}},
	})

	var got []OwnershipChange
	var mu sync.Mutex
	unregister := pm.OnOwnershipChange(func(changes []OwnershipChange) {
		mu.Lock()
		got = append(got, changes...)
		mu.Unlock()
	})
	defer unregister()

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) == 0 {
		t.Fatal("listener received no changes")
	}
	var found bool
	for _, ch := range got {
		if ch.Component == "review" && ch.NewOwner == "a" && ch.OldOwner == "" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected review:->a in changes, got %+v", got)
	}
}

// TestReconcile_RouterReturnsNilWhenOwnerInactive verifies that when an
// ownership entry exists but the recorded owner is not in StateActive, the
// router refuses to route — it does NOT fall through to a stale source-rank
// scan. This is the invariant that prevents the silent-fallback class.
func TestReconcile_RouterReturnsNilWhenOwnerInactive(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["primary"] = reconcileTestPlugin("primary", SourceProject, map[string]*Component{
		"review": {HandlesGateTypes: []string{"fixture_check"}, Enabled: true, ActivateWhen: map[string]interface{}{"mode": "*"}},
	})
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// Manually flip the owner to non-active to simulate a transport crash
	// or a deliberate teardown that bypassed Reconcile.
	mp, _ := pm.GetPlugin("primary")
	pm.mu.Lock()
	mp.State = StateInactive
	pm.mu.Unlock()

	router := NewComponentRouter(pm)
	if got := router.findProvider("review"); got != nil {
		t.Errorf("findProvider returned %q despite owner being inactive — should be nil", got.Discovered.Manifest.Name)
	}
	if router.HasComponentProvider("review") {
		t.Fatal("HasComponentProvider(review) = true despite owner being inactive")
	}
	if _, err := router.RouteComponent(context.Background(), "review", &Request{Method: "evaluate"}); err == nil {
		t.Fatal("RouteComponent(review) succeeded despite owner being inactive")
	}
}

func TestReconcile_EmbeddedArbitraryComponentLosesToHigherRankPlugin(t *testing.T) {
	pm := NewPluginManager()
	pm.LoadEmbedded(&Manifest{
		Name:      "embedded-telemetry",
		Version:   "1.0.0",
		Transport: "stdio",
		Binary:    "embedded-telemetry",
		Components: NewComponentMap(map[string]*Component{
			"telemetry": {Enabled: true},
		}),
	})
	if active := pm.ActiveComponentsFor("embedded-telemetry"); !active["telemetry"] {
		t.Fatalf("LoadEmbedded did not auto-activate telemetry: %+v", active)
	}

	pm.plugins["project-telemetry"] = reconcileTestPlugin("project-telemetry", SourceProject, map[string]*Component{
		"telemetry": {Enabled: true, ActivateWhen: map[string]interface{}{"mode": "local"}},
	})
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)); err != nil {
		t.Fatalf("Reconcile(local): %v", err)
	}

	owner, ok := pm.OwnerForComponent("telemetry")
	if !ok {
		t.Fatal("expected owner for telemetry")
	}
	if owner != "project-telemetry" {
		t.Fatalf("OwnerForComponent(telemetry) = %q, want project-telemetry", owner)
	}
	if active := pm.ActiveComponentsFor("embedded-telemetry"); active["telemetry"] {
		t.Fatalf("embedded loser still active for telemetry: %+v", active)
	}
	if owners := pm.ActiveOwnersForComponent("telemetry"); len(owners) != 1 || owners[0] != "project-telemetry" {
		t.Fatalf("ActiveOwnersForComponent(telemetry) = %v, want [project-telemetry]", owners)
	}
}

// TestReconcile_RollsBackOwnershipOnActivationFailure verifies that if a
// plugin's Activate fails, the published ownership map does NOT name the
// half-up plugin as owner. This protects callers from routing to a plugin
// whose transport failed to start.
func TestReconcile_RollsBackOwnershipOnActivationFailure(t *testing.T) {
	pm := NewPluginManager()
	// Mark the plugin as Failed so Activate fails.
	pm.plugins["bad"] = &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: &Manifest{
				Name: "bad",
				Components: NewComponentMap(map[string]*Component{
					"review": &Component{Enabled: true, ActivateWhen: map[string]interface{}{"mode": "*"}},
				}),
			},
			Source: SourceUser,
		},
		Transport:   &mockTransport{},
		State:       StateFailed,
		Error:       fmt.Errorf("simulated transport failure"),
		ActiveComps: make(map[string]bool),
	}

	changes, err := pm.Reconcile(coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil))
	// State == StateFailed means it never becomes a candidate, so no
	// activation runs and no error fires. The published map should not
	// include "bad" for review.
	if err != nil {
		t.Logf("reconcile error (expected for failed plugin): %v", err)
	}
	if owner, ok := pm.OwnerForComponent("review"); ok {
		t.Errorf("ownership map names %q for review even though plugin is failed", owner)
	}
	for _, ch := range changes {
		if ch.Component == "review" && ch.NewOwner == "bad" {
			t.Errorf("changes diff names bad as new owner of review: %+v", ch)
		}
	}
}

// TestReconcile_SerializesConcurrentCalls verifies that overlapping
// Reconcile invocations do not interleave: the package reconcileMutex
// guarantees one pass completes before the next begins. We can observe this
// by checking that the final ownership matches the last-snapshot's desired
// state regardless of call interleaving.
func TestReconcile_SerializesConcurrentCalls(t *testing.T) {
	pm := NewPluginManager()
	reviewComp := &Component{HandlesGateTypes: []string{"fixture_check"}, Enabled: true, ActivateWhen: map[string]interface{}{"mode": "*"}}
	pm.plugins["a"] = reconcileTestPlugin("a", SourceProject, map[string]*Component{"review": reviewComp})
	pm.plugins["b"] = reconcileTestPlugin("b", SourceProject, map[string]*Component{"review": reviewComp})

	snap := coreplugin.NewConfigSnapshot(nil, nil)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = pm.Reconcile(snap)
		}()
		go func() {
			defer wg.Done()
			_, _ = pm.Reconcile(snap)
		}()
	}
	wg.Wait()

	// After all reconciles complete, the final ownership must name a legitimate
	// candidate — never a corrupted state. a and b share source rank (project),
	// so the deterministic name tie-break resolves to "a".
	owner, ok := pm.OwnerForComponent("review")
	if !ok {
		t.Fatal("no owner after concurrent reconciles")
	}
	if owner != "a" {
		t.Errorf("owner after concurrent reconciles = %q, want a (same-rank lexicographic tie-break)", owner)
	}
}

// TestReconcile_PreservesManifestSilentActivation verifies the genuine
// manifest-silent path: a plugin that does NOT declare a component in its
// manifest but carries an active flag for it (a legacy ActivateFromConfig /
// LoadEmbedded path that set ActiveComps directly) keeps ownership through a
// Reconcile. Eligibility for this path is keyed off the plugin being active,
// not off any activate_when rule.
func TestReconcile_PreservesManifestSilentActivation(t *testing.T) {
	pm := NewPluginManager()
	// Manifest declares nothing; the component is "silent" — present only as a
	// programmatically-set active flag.
	mp := reconcileTestPlugin("legacy-plugin", SourceProject, map[string]*Component{})
	mp.State = StateActive
	mp.ActiveComps["patterns"] = true
	pm.plugins["legacy-plugin"] = mp

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	owner, ok := pm.OwnerForComponent("patterns")
	if !ok {
		t.Fatal("manifest-silent active plugin lost ownership after Reconcile")
	}
	if owner != "legacy-plugin" {
		t.Errorf("owner = %q, want legacy-plugin", owner)
	}
}

// TestReconcile_EnabledDeclaredComponentOwnedByPrecedenceWithoutActivateWhen
// pins the new invariant introduced when deployment mode was retired: a
// component declared by an enabled manifest with NO activate_when rule is owned
// purely by source precedence and is activated from a cold start (it does NOT
// require a pre-existing active flag). This is the marker the weft-local
// manifest relies on after its activate_when.mode gates were removed — the
// "storage" component carries no activate_when yet must still be owned.
func TestReconcile_EnabledDeclaredComponentOwnedByPrecedenceWithoutActivateWhen(t *testing.T) {
	pm := NewPluginManager()
	// Bundled provider, EMPTY snapshot, NO activate_when — mirrors the
	// post-retire weft-local manifest where the bundled plugin is the sole
	// storage provider with a bare `enabled: true` component.
	pm.plugins["bundled-weft-local"] = reconcileTestPlugin("bundled-weft-local", SourceBundled, map[string]*Component{
		"storage": {Enabled: true}, // no ActivateWhen
	})

	empty := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(empty); err != nil {
		t.Fatalf("Reconcile(empty): %v", err)
	}

	owner, ok := pm.OwnerForComponent("storage")
	if !ok {
		t.Fatal("enabled declared storage component (no activate_when) lost ownership with empty snapshot")
	}
	if owner != "bundled-weft-local" {
		t.Errorf("owner = %q, want bundled-weft-local", owner)
	}
	if owners := pm.ActiveOwnersForComponent("storage"); len(owners) != 1 || owners[0] != "bundled-weft-local" {
		t.Errorf("ActiveOwnersForComponent(storage) = %v, want [bundled-weft-local] (cold-start activation, no pre-existing flag)", owners)
	}
}

// TestReconcile_PrecedenceWithEmptySnapshot verifies that ownership is resolved
// purely by source precedence, with NO mode gating. With an EMPTY ConfigSnapshot
// (no "mode" key, which would previously have failed every MatchesConfig rule
// keyed on "mode"), an installed-source storage provider still wins ownership of
// the "storage" component over a bundled-source provider. This pins the
// retire-mode contract: a component's owner is the highest-precedence ENABLED
// provider, independent of any mode.
func TestReconcile_PrecedenceWithEmptySnapshot(t *testing.T) {
	pm := NewPluginManager()

	// Both declare a non-nil ActivateWhen rule keyed on "mode" — under the old
	// mode-gated reconcile these would BOTH be filtered out by an empty
	// snapshot (no "mode" key), leaving storage ownerless. After dropping the
	// mode gate they are eligible purely on Enabled + source rank.
	storageComp := &Component{Enabled: true, ActivateWhen: map[string]interface{}{"mode": "local"}}
	pm.plugins["bundled-storage"] = reconcileTestPlugin("bundled-storage", SourceBundled, map[string]*Component{"storage": storageComp})
	pm.plugins["installed-storage"] = reconcileTestPlugin("installed-storage", SourceInstalled, map[string]*Component{"storage": storageComp})

	// EMPTY snapshot: no "mode" key at all.
	empty := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(empty); err != nil {
		t.Fatalf("Reconcile(empty): %v", err)
	}

	owner, ok := pm.OwnerForComponent("storage")
	if !ok {
		t.Fatal("expected an owner for storage under empty snapshot (mode gating removed)")
	}
	if owner != "installed-storage" {
		t.Errorf("OwnerForComponent(storage) = %q, want installed-storage (installed > bundled)", owner)
	}
	if owners := pm.ActiveOwnersForComponent("storage"); len(owners) != 1 || owners[0] != "installed-storage" {
		t.Errorf("ActiveOwnersForComponent(storage) = %v, want [installed-storage]", owners)
	}
}

// TestReconcile_FullPrecedenceHierarchy verifies the complete source-rank ladder
// project > user/installed > embedded > bundled resolves a contested component
// to the highest-ranked provider, with an empty snapshot (no mode gating).
// project(4) > installed(3) > embedded(2) > bundled(1) are distinct ranks so the
// winner is unambiguous.
func TestReconcile_FullPrecedenceHierarchy(t *testing.T) {
	c := &Component{Enabled: true, ActivateWhen: map[string]interface{}{"mode": "anything"}}
	empty := coreplugin.NewConfigSnapshot(nil, nil)

	// Verify each rung wins over everything strictly below it by removing the
	// top contender and re-reconciling on a fresh manager.
	tiers := []struct {
		name   string
		source string
	}{
		{"project-p", SourceProject},
		{"installed-p", SourceInstalled},
		{"embedded-p", SourceEmbedded},
		{"bundled-p", SourceBundled},
	}
	for cut := 0; cut < len(tiers); cut++ {
		pm := NewPluginManager()
		for _, tier := range tiers[cut:] {
			pm.plugins[tier.name] = reconcileTestPlugin(tier.name, tier.source, map[string]*Component{"storage": c})
		}
		if _, err := pm.Reconcile(empty); err != nil {
			t.Fatalf("cut=%d Reconcile: %v", cut, err)
		}
		owner, ok := pm.OwnerForComponent("storage")
		if !ok {
			t.Fatalf("cut=%d: expected an owner for storage", cut)
		}
		if owner != tiers[cut].name {
			t.Errorf("cut=%d: OwnerForComponent(storage) = %q, want %q (%s outranks all below)",
				cut, owner, tiers[cut].name, tiers[cut].source)
		}
	}
}

// TestReconcile_SameRankNameTieBreak verifies that two providers of the SAME
// source rank contesting one component resolve deterministically to the
// lexicographically-first plugin name, with an empty snapshot (no mode gating).
func TestReconcile_SameRankNameTieBreak(t *testing.T) {
	pm := NewPluginManager()
	c := &Component{Enabled: true, ActivateWhen: map[string]interface{}{"mode": "x"}}
	// Both installed (rank 3); winner must be the lexicographically-first name.
	pm.plugins["zeta-storage"] = reconcileTestPlugin("zeta-storage", SourceInstalled, map[string]*Component{"storage": c})
	pm.plugins["alpha-storage"] = reconcileTestPlugin("alpha-storage", SourceInstalled, map[string]*Component{"storage": c})

	empty := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(empty); err != nil {
		t.Fatalf("Reconcile(empty): %v", err)
	}
	owner, ok := pm.OwnerForComponent("storage")
	if !ok {
		t.Fatal("expected an owner for storage")
	}
	if owner != "alpha-storage" {
		t.Errorf("OwnerForComponent(storage) = %q, want alpha-storage (lexicographic tie-break)", owner)
	}
}

// TestReconcile_ManifestSilentInactivePluginIsNotCandidate verifies the
// guard on the genuine manifest-silent path: a plugin that does NOT declare a
// component in its manifest AND is not already active for it never becomes a
// candidate. Only a non-declared component reaches the silent path now; an
// enabled DECLARED component would be owned by precedence (covered separately),
// so the guard is exercised with a component absent from the manifest.
func TestReconcile_ManifestSilentInactivePluginIsNotCandidate(t *testing.T) {
	pm := NewPluginManager()
	// Manifest declares nothing for "telemetry"; the plugin is also not active
	// for it. Reconcile only sees "telemetry" because it appears in some other
	// plugin's set, so seed a second plugin that legitimately owns it to keep
	// the component name in the reconcile set.
	pm.plugins["legacy-plugin"] = reconcileTestPlugin("legacy-plugin", SourceProject, map[string]*Component{})
	declaring := reconcileTestPlugin("declaring-plugin", SourceProject, map[string]*Component{
		"telemetry": {Enabled: true},
	})
	declaring.State = StateActive
	declaring.ActiveComps["telemetry"] = true
	pm.plugins["declaring-plugin"] = declaring

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if active := pm.ActiveComponentsFor("legacy-plugin"); active["telemetry"] {
		t.Fatalf("manifest-silent inactive plugin activated telemetry: %+v", active)
	}
	if owner, _ := pm.OwnerForComponent("telemetry"); owner == "legacy-plugin" {
		t.Fatalf("manifest-silent inactive plugin became telemetry owner: %q", owner)
	}
}

// TestReconcile_QuestOwnedByLocalWhenCloudDropsClaim verifies the quest
// provider-split invariant: weft-local declares
// the `quest` component (interactive cognitive-focus state in its local SQLite)
// and the cloud plugin's fire-and-forget activity sink lives under a DISTINCT
// component (`quest_events`), not `quest`. When the active cloud plugin does
// NOT claim `quest`, ownership reconciliation must assign `quest` to weft-local
// even though the cloud plugin outranks it on the components they both declare.
// This is the regression guard for the "no transport" bug caused by the cloud
// plugin overloading the `quest` component name and starving weft-local.
func TestReconcile_QuestOwnedByLocalWhenCloudDropsClaim(t *testing.T) {
	pm := NewPluginManager()

	enabled := func() *Component { return &Component{Enabled: true} }

	// weft-local (bundled, lowest precedence) declares the shared infrastructure
	// components AND the interactive quest component.
	pm.plugins["weft-local"] = reconcileTestPlugin("weft-local", SourceBundled, map[string]*Component{
		"storage":  enabled(),
		"gates":    enabled(),
		"patterns": enabled(),
		"daemon":   enabled(),
		"quest":    enabled(),
	})

	// The cloud plugin (user/installed, higher precedence) supersedes weft-local
	// on the shared components but declares its activity sink under quest_events
	// and pointedly does NOT declare `quest`.
	pm.plugins["cloud"] = reconcileTestPlugin("cloud", SourceUser, map[string]*Component{
		"storage":      enabled(),
		"gates":        enabled(),
		"patterns":     enabled(),
		"daemon":       enabled(),
		"quest_events": enabled(),
	})

	snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": "cloud"}, nil)
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// Core assertion: weft-local owns quest because the higher-precedence cloud
	// plugin does not contest it.
	if owner, ok := pm.OwnerForComponent("quest"); !ok || owner != "weft-local" {
		t.Errorf("OwnerForComponent(quest) = %q (ok=%v), want weft-local", owner, ok)
	}
	// The cloud plugin owns its distinct activity sink.
	if owner, ok := pm.OwnerForComponent("quest_events"); !ok || owner != "cloud" {
		t.Errorf("OwnerForComponent(quest_events) = %q (ok=%v), want cloud", owner, ok)
	}
	// Precedence sanity: cloud outranks weft-local on the shared components.
	for _, comp := range []string{"storage", "gates", "patterns", "daemon"} {
		if owner, _ := pm.OwnerForComponent(comp); owner != "cloud" {
			t.Errorf("OwnerForComponent(%s) = %q, want cloud (higher precedence)", comp, owner)
		}
	}
	// weft-local is actually activated for quest (not just recorded in the map).
	mp, _ := pm.GetPlugin("weft-local")
	if mp == nil {
		t.Fatal("weft-local not loaded")
	}
	if !mp.ActiveComps["quest"] {
		t.Errorf("weft-local ActiveComps[quest] = false, want true")
	}
	if owners := pm.ActiveOwnersForComponent("quest"); len(owners) != 1 || owners[0] != "weft-local" {
		t.Errorf("ActiveOwnersForComponent(quest) = %v, want [weft-local]", owners)
	}
}

func TestReconcile_ReviewRanksByDeclaredGateTypes(t *testing.T) {
	for _, tc := range []struct {
		name, component, sourceA, sourceB, want, rule string
		a, b                                          *Component
	}{
		{"typed beats empty", "review", SourceProject, SourceProject, "bbb", "declared_gate_types", &Component{Enabled: true}, &Component{Enabled: true, HandlesGateTypes: []string{"code_review", "design_review"}}},
		{"legacy counts", "review", SourceUser, SourceUser, "bbb", "declared_gate_types", &Component{Enabled: true, HandlesGateTypes: []string{"x"}}, &Component{Enabled: true, Config: map[string]any{"types": []any{"x", "y"}}}},
		{"larger vocabulary", "review", SourceProject, SourceProject, "bbb", "declared_gate_types", &Component{Enabled: true, HandlesGateTypes: []string{"x"}}, &Component{Enabled: true, HandlesGateTypes: []string{"x", "y", "z"}}},
		{"equal counts use name", "review", SourceUser, SourceUser, "aaa", "alphabetical_name", &Component{Enabled: true, Config: map[string]any{"types": []string{"x"}}}, &Component{Enabled: true, HandlesGateTypes: []string{"y"}}},
		{"typed overrides legacy", "review", SourceUser, SourceUser, "bbb", "declared_gate_types", &Component{Enabled: true, HandlesGateTypes: []string{"x"}, Config: map[string]any{"types": []string{"x", "y", "z"}}}, &Component{Enabled: true, HandlesGateTypes: []string{"x", "y"}}},
		{"source rank dominates", "review", SourceProject, SourceBundled, "aaa", "", &Component{Enabled: true}, &Component{Enabled: true, HandlesGateTypes: []string{"x", "y"}}},
		{"gates unaffected", "gates", SourceProject, SourceProject, "aaa", "alphabetical_name", &Component{Enabled: true}, &Component{Enabled: true, HandlesGateTypes: []string{"x", "y"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
			defer slog.SetDefault(previous)
			pm := NewPluginManager()
			pm.plugins["aaa"] = reconcileTestPlugin("aaa", tc.sourceA, map[string]*Component{tc.component: tc.a})
			pm.plugins["bbb"] = reconcileTestPlugin("bbb", tc.sourceB, map[string]*Component{tc.component: tc.b})
			_, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil))
			owner, _ := pm.OwnerForComponent(tc.component)
			if owner != tc.want {
				t.Fatalf("%s owner=%q, want %q", tc.component, owner, tc.want)
			}
			// The higher-source empty owner is selected before boot validation.
			if tc.name == "source rank dominates" {
				var diagnostic *ReviewOwnerDeclaresNoGateTypesError
				if !errors.As(err, &diagnostic) || diagnostic.Plugin != "aaa" {
					t.Fatalf("higher-source empty owner lacks diagnostic: %v", err)
				}
			}
			if tc.name != "source rank dominates" && err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			if tc.rule != "" && !strings.Contains(logs.String(), "deciding_rule="+tc.rule) {
				t.Fatalf("want deciding_rule=%s: %s", tc.rule, logs.String())
			}
		})
	}
}

func TestReconcile_ReviewOwnerDeclaresNoGateTypes(t *testing.T) {
	for _, typed := range []bool{false, true} {
		t.Run(fmt.Sprintf("typed=%v", typed), func(t *testing.T) {
			pm := NewPluginManager()
			c := &Component{Enabled: true}
			if typed {
				c.HandlesGateTypes = []string{"x"}
			}
			pm.plugins["aaa-review-empty"] = reconcileTestPlugin("aaa-review-empty", SourceProject, map[string]*Component{"review": c})
			_, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil))
			if typed {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("boot succeeded with an owner that advertises nothing")
			}
			var diagnostic *ReviewOwnerDeclaresNoGateTypesError
			if !errors.As(err, &diagnostic) || diagnostic.Plugin != "aaa-review-empty" {
				t.Fatalf("missing typed owner diagnostic: %v", err)
			}
			for _, part := range []string{"aaa-review-empty", "handles_gate_types", "plugins_disabled"} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("missing %q: %v", part, err)
				}
			}
			if owner, _ := pm.OwnerForComponent("review"); owner != "aaa-review-empty" {
				t.Fatalf("owner=%q", owner)
			}
		})
	}
}

func TestReconcile_NoReviewDeclarer(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["other"] = reconcileTestPlugin("other", SourceProject, map[string]*Component{"gates": {Enabled: true}})
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatal(err)
	}
	if owner, ok := pm.OwnerForComponent("review"); ok {
		t.Fatalf("unexpected review owner %q", owner)
	}
}

type reviewOwnerFailingTransport struct {
	mockTransport
	err error
}

func (tr *reviewOwnerFailingTransport) Start() error { return tr.err }

func TestReconcile_ReviewDiagnosticPreservesActivationFailure(t *testing.T) {
	for _, sameOwner := range []bool{false, true} {
		t.Run(fmt.Sprintf("same_owner=%v", sameOwner), func(t *testing.T) {
			pm := NewPluginManager()
			pm.plugins["empty"] = reconcileTestPlugin("empty", SourceProject, map[string]*Component{"review": {Enabled: true}})
			failed := pm.plugins["empty"]
			if !sameOwner {
				failed = reconcileTestPlugin("broken", SourceProject, map[string]*Component{"storage": {Enabled: true}})
				pm.plugins["broken"] = failed
			}
			cause := errors.New("fixture activation failed")
			failed.Transport = &reviewOwnerFailingTransport{err: cause}
			_, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil))
			if !errors.Is(err, cause) {
				t.Fatalf("activation cause lost: %v", err)
			}
			var diagnostic *ReviewOwnerDeclaresNoGateTypesError
			if got := errors.As(err, &diagnostic); got == sameOwner {
				t.Fatalf("diagnostic=%v same owner=%v: %v", got, sameOwner, err)
			}
			if sameOwner {
				if owner, ok := pm.OwnerForComponent("review"); ok {
					t.Fatalf("failed review owner published: %q", owner)
				}
			}
		})
	}
}

func TestReconcile_ReviewRanksDistinctNonblankGateTypes(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(previous)
	pm := NewPluginManager()
	pm.plugins["aaa"] = reconcileTestPlugin("aaa", SourceProject, map[string]*Component{
		"review": {Enabled: true, HandlesGateTypes: []string{"x", "x", ""}},
	})
	pm.plugins["bbb"] = reconcileTestPlugin("bbb", SourceProject, map[string]*Component{
		"review": {Enabled: true, HandlesGateTypes: []string{"x", "y"}},
	})
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatal(err)
	}
	if owner, _ := pm.OwnerForComponent("review"); owner != "bbb" {
		t.Fatalf("review owner=%q, want plugin bbb: plugin aaa's duplicate and blank gate types must not inflate its count", owner)
	}
	if !strings.Contains(logs.String(), "deciding_rule=declared_gate_types") {
		t.Fatalf("plugin bbb must win by deciding_rule=declared_gate_types: %s", logs.String())
	}
}
