package plugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"

	coreplugin "wefthq.dev/weft/core/plugin"
)

// OwnershipChange describes a single component's ownership transition during a
// reconcile. OldOwner is "" when no plugin previously owned the component.
// NewOwner is "" when the component lost its owner (no plugin matches the new
// snapshot).
type OwnershipChange struct {
	Component string
	OldOwner  string
	NewOwner  string
}

// OwnershipListener is invoked AFTER a Reconcile pass with the diff of
// component ownership changes. The diff can be empty when capability
// publication is refused or recovers. Listeners are called outside pm.mu so they may
// safely call back into PluginManager APIs. Used by app/initServices to swap
// owner-aware tool registrations and by the MCP server to refresh its tool
// catalog.
type OwnershipListener func(changes []OwnershipChange)

// OnOwnershipChange registers a listener that is invoked AFTER a Reconcile
// pass with the diff of component ownership changes. Returns an unregister
// function. Listeners are called outside pm.mu so they may safely call back
// into PluginManager APIs.
func (pm *PluginManager) OnOwnershipChange(fn OwnershipListener) func() {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.ownershipListeners == nil {
		pm.ownershipListeners = make(map[uint64]OwnershipListener)
	}
	id := pm.nextListenerID
	pm.nextListenerID++
	pm.ownershipListeners[id] = fn
	return func() {
		pm.mu.Lock()
		defer pm.mu.Unlock()
		delete(pm.ownershipListeners, id)
	}
}

// notifyOwnershipListeners calls all registered ownership listeners.
// Must be called without holding pm.mu to avoid deadlocks.
func (pm *PluginManager) notifyOwnershipListeners(changes []OwnershipChange) {
	pm.mu.Lock()
	listeners := make([]OwnershipListener, 0, len(pm.ownershipListeners))
	for _, fn := range pm.ownershipListeners {
		if fn != nil {
			listeners = append(listeners, fn)
		}
	}
	pm.mu.Unlock()

	for _, fn := range listeners {
		fn(changes)
	}
}

// OwnerForComponent returns the plugin name that currently owns the given
// component. Returns ("", false) when no plugin owns it. This is the
// authoritative routing source — ComponentRouter and tool-registration logic
// should consult OwnerForComponent rather than walking ActiveComps.
func (pm *PluginManager) OwnerForComponent(component string) (string, bool) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	owner, ok := pm.ownership[component]
	if !ok || owner == "" {
		return "", false
	}
	return owner, true
}

// OwnershipSnapshot returns a copy of the component → owner map.
// Useful for tests and debugging; do not mutate.
func (pm *PluginManager) OwnershipSnapshot() map[string]string {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	out := make(map[string]string, len(pm.ownership))
	for k, v := range pm.ownership {
		out[k] = v
	}
	return out
}

// OwnershipAdmissionSnapshot reads published owners and preferred declarations
// under one lock. Preferred declarations include failed plugins, using the same
// ranking as component binding admission. They are rejection evidence only:
// callers must never use the preferred map as component routing authority.
// Both maps are copies; this does not activate plugins or publish ownership.
func (pm *PluginManager) OwnershipAdmissionSnapshot() (owners, preferred map[string]string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	return pm.ownershipAdmissionSnapshotLocked()
}

func (pm *PluginManager) ownershipAdmissionSnapshotLocked() (owners, preferred map[string]string) {
	owners = make(map[string]string, len(pm.ownership))
	for component, owner := range pm.ownership {
		owners[component] = owner
	}
	preferred = rankedOwnershipForComponents(pm.plugins, reconcileComponentsFromPlugins(pm.plugins), true)
	return owners, preferred
}

// ActiveOwnersForComponent returns every plugin currently flagged active for
// the given component. Under correct invariants this returns 0 or 1 names.
// Provided for tests/debugging — production routing must use
// OwnerForComponent.
func (pm *PluginManager) ActiveOwnersForComponent(component string) []string {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	var out []string
	for name, mp := range pm.plugins {
		if mp == nil || mp.State != StateActive {
			continue
		}
		if mp.ActiveComps[component] {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// reconcileComponentsFromPlugins returns the union of component names declared
// by all loaded plugins. This drives Reconcile without hard-coding any
// component names in core — the manifest declarations are the authority.
//
// The function also ensures that components already active on loaded plugins
// (e.g. via legacy ActivateFromConfig paths) appear in the set even if no
// loaded manifest explicitly declares them. This preserves backward
// compatibility with callers that set ActiveComps directly.
func reconcileComponentsFromPlugins(plugins map[string]*ManagedPlugin) []string {
	seen := make(map[string]bool)
	for _, mp := range plugins {
		if mp == nil {
			continue
		}
		// Collect from manifest declarations.
		if mp.Discovered.Manifest != nil {
			for name := range mp.Discovered.Manifest.Components.AllNamedComponents() {
				seen[name] = true
			}
		}
		// Collect from already-active components (legacy ActivateFromConfig path).
		for name := range mp.ActiveComps {
			seen[name] = true
		}
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	return names
}

// componentOf returns the *Component declaration for the named component on
// the given manifest, or nil if the manifest does not declare it.
func componentOf(cm ComponentMap, name string) *Component {
	return cm.Get(name)
}

// authComponentName identifies the neutral authentication component whose
// owner must be capable of receiving operator credentials.
const authComponentName = "auth"

// reviewComponentName identifies the component that declares a gate vocabulary.
const reviewComponentName = "review"

// Reconcile recomputes component ownership based on the current set of loaded
// plugins. For each declared component it picks at most one owner using:
//
//  1. The plugin's source rank (project > user/installed > embedded > bundled)
//  2. For auth only, whether the plugin consumes credentials
//  3. For review only, the number of declared gate types (descending)
//  4. Alphabetical plugin name as a deterministic final tie-break (with a WARN
//     log noting the colliding plugins)
//
// Ownership is resolved primarily by source precedence, with the narrowly
// scoped component tie-breaks above. The legacy deployment-mode concept
// (basic/local/cloud) no longer gates eligibility: a component's owner is the
// highest-precedence ENABLED provider, independent of any mode. The snapshot
// parameter is retained on the signature for callers but its values are no
// longer matched against component activate_when rules here.
//
// Eligibility is keyed off manifest declaration + Enabled, NOT off the presence
// of an activate_when rule. A component declared by an enabled manifest is a
// candidate purely on source rank. The only "manifest-silent" path that remains
// is a component a plugin does NOT declare but carries an active flag for (a
// legacy ActivateFromConfig / LoadEmbedded path); that path stays gated on the
// plugin already being active for the component.
//
// Reconcile is the single authoritative entry point for changing ownership.
// Activate/DeactivateComponents remain exported for embedded/test paths but
// are not the recommended way to flip ownership during normal operation.
//
// Atomicity guarantees:
//
//   - The package-level reconcileMutex serializes Reconcile passes per
//     PluginManager so two overlapping flips (e.g. a plugin set being
//     installed or removed concurrently) cannot interleave their planning and
//     transition steps.
//   - Deactivations run BEFORE the new ownership map is published — a
//     mid-reconcile observer of OwnerForComponent never sees an entry
//     pointing at a plugin whose component has already been torn down.
//   - Activations also run BEFORE ownership is published. If activation
//     fails for a component, that component is dropped from the published
//     map so callers never route to a half-up plugin.
//
// Reconcile deactivates every active loser, not just the previous owner
// recorded in pm.ownership. An embedded plugin that LoadEmbedded started
// with ActiveComps[c]=true loses that flag the moment Reconcile picks a
// different winner. This converges ActiveComps with the ownership map and
// removes the leak that downstream consumers (notably
// pluginruntime.InitRuntimeServices and host helpers like
// hasActivePluginComponents) used to expose. Those consumers also moved to
// OwnerForComponent — both views now agree.
func (pm *PluginManager) Reconcile(snapshot coreplugin.ConfigSnapshot) ([]OwnershipChange, error) {
	return pm.reconcileSubset(context.Background(), snapshot, nil)
}

func (pm *PluginManager) reconcileSubset(ctx context.Context, snapshot coreplugin.ConfigSnapshot, components []string) ([]OwnershipChange, error) {
	rm := &pm.reconcileMu
	rm.Lock()
	defer rm.Unlock()

	// Step 1: snapshot plugins under pm.mu, compute desired ownership.
	pm.mu.Lock()
	pm.publicationOwnershipReady = false
	pm.runtimeContext = nil

	allComponents := components
	if allComponents == nil {
		allComponents = reconcileComponentsFromPlugins(pm.plugins)
	}
	desired := declaredOwnershipForComponents(pm.plugins, allComponents)

	// Step 2: compute the diff (old ownership map → desired).
	old := pm.ownership
	if old == nil {
		old = make(map[string]string)
	}
	var changes []OwnershipChange
	// Components that gained or changed owner.
	for comp, newOwner := range desired {
		if oldOwner := old[comp]; oldOwner != newOwner {
			changes = append(changes, OwnershipChange{
				Component: comp,
				OldOwner:  oldOwner,
				NewOwner:  newOwner,
			})
		}
	}
	// Components that lost their owner entirely.
	for comp, oldOwner := range old {
		if _, ok := desired[comp]; !ok && oldOwner != "" {
			changes = append(changes, OwnershipChange{
				Component: comp,
				OldOwner:  oldOwner,
				NewOwner:  "",
			})
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Component < changes[j].Component })

	// Step 3: plan transitions.
	//
	// Activations: every (newOwner, component) where the plugin does not
	// already have ActiveComps[component]=true.
	//
	// Deactivations: every active loser, not just the previous map owner.
	// Once downstream callers consume OwnerForComponent instead of scanning
	// ActiveComps directly (see internal/pluginruntime and internal/app),
	// it is safe to converge ActiveComps with the ownership map. This
	// catches the case where LoadEmbedded auto-activated a plugin's
	// component flag without going through Reconcile and a later Reconcile
	// picks a different winner: the embedded loser previously kept
	// ActiveComps[c]=true, leaking through any consumer that still walked
	// ActiveComps.
	activates := map[string][]string{}
	deactivates := map[string][]string{}
	for _, ch := range changes {
		if ch.OldOwner != "" && ch.OldOwner != ch.NewOwner {
			deactivates[ch.OldOwner] = append(deactivates[ch.OldOwner], ch.Component)
		}
		if ch.NewOwner != "" && ch.NewOwner != ch.OldOwner {
			mp := pm.plugins[ch.NewOwner]
			if mp == nil || !mp.ActiveComps[ch.Component] {
				activates[ch.NewOwner] = append(activates[ch.NewOwner], ch.Component)
			}
		}
	}
	// Also deactivate every CURRENTLY-active loser whose
	// ActiveComps[component]=true but desired[component] != that plugin.
	// This converges ActiveComps with the ownership map regardless of how
	// the loser became active (LoadEmbedded auto-activation,
	// ActivateFromConfig from a stale config, prior Reconcile that did not
	// run this branch). Skip the new owner so we never schedule a
	// deactivate-then-activate dance for the winner.
	for _, comp := range allComponents {
		newOwner := desired[comp]
		for name, mp := range pm.plugins {
			if mp == nil || mp.State != StateActive {
				continue
			}
			if !mp.ActiveComps[comp] {
				continue
			}
			if name == newOwner {
				continue
			}
			alreadyScheduled := false
			for _, c := range deactivates[name] {
				if c == comp {
					alreadyScheduled = true
					break
				}
			}
			if !alreadyScheduled {
				deactivates[name] = append(deactivates[name], comp)
			}
		}
	}

	type plan struct {
		plugin     string
		components []string
	}
	mapToSortedPlans := func(in map[string][]string) []plan {
		out := make([]plan, 0, len(in))
		for name, comps := range in {
			sort.Strings(comps)
			out = append(out, plan{plugin: name, components: comps})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].plugin < out[j].plugin })
		return out
	}
	deactPlans := mapToSortedPlans(deactivates)
	actPlans := mapToSortedPlans(activates)

	pm.mu.Unlock()

	// Step 4: apply transitions BEFORE publishing ownership.
	//
	// Deactivate first so a plugin that loses one component and gains
	// another in the same reconcile (rare but possible) ends in a clean
	// state. If activation fails for a target component, drop it from
	// desired and adjust the diff so the published map never names a
	// non-active winner.
	var firstErr error
	for _, p := range deactPlans {
		if err := pm.DeactivateComponents(p.plugin, p.components); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("deactivating %v on %s: %w", p.components, p.plugin, err)
		}
	}
	for _, p := range actPlans {
		if err := pm.activate(ctx, p.plugin, p.components); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("activating %v on %s: %w", p.components, p.plugin, err)
			}
			for _, comp := range p.components {
				delete(desired, comp)
			}
			rebuilt := changes[:0]
			for _, ch := range changes {
				if ch.NewOwner == p.plugin {
					if ch.OldOwner == "" {
						// Component never had an owner before, and
						// activation failed. Drop the change entirely.
						continue
					}
					// Component had a prior owner; the failed activation
					// means it is now ownerless.
					ch.NewOwner = ""
				}
				rebuilt = append(rebuilt, ch)
			}
			changes = rebuilt
		}
	}

	// Step 5: publish ownership and notify listeners.
	pm.mu.Lock()
	if owner := desired[reviewComponentName]; owner != "" {
		if mp := pm.plugins[owner]; mp != nil && mp.Discovered.Manifest != nil {
			names, _ := declaredReviewGateTypes(mp.Discovered.Manifest.Components.Get(reviewComponentName))
			if len(names) == 0 {
				firstErr = errors.Join(firstErr, &ReviewOwnerDeclaresNoGateTypesError{Plugin: owner})
			}
		}
	}
	pm.ownership = desired
	pm.publicationOwnershipReady = true
	// Agreement must hold even on the surviving subset after activation failures.
	wasRefused := pm.capabilityErr != nil
	publicationErr := pm.publishRuntimeContextLocked()
	if errors.Is(publicationErr, ErrCapabilityConflict) {
		pm.capabilityErr = publicationErr
	} else if firstErr == nil && publicationErr == nil {
		pm.capabilityErr = nil
	}
	if pm.capabilityErr != nil {
		firstErr = errors.Join(firstErr, pm.capabilityErr)
	} else if firstErr == nil {
		firstErr = publicationErr
	}
	if firstErr != nil {
		pm.runtimeContext = nil
	}
	changedAdmission := wasRefused != (pm.capabilityErr != nil)
	pm.mu.Unlock()

	if len(changes) > 0 || changedAdmission {
		pm.notifyOwnershipListeners(changes)
	}

	return changes, firstErr
}

// declaredOwnership computes ownership without activating or contacting plugins.
// Reconcile and static authoring validation share this selection policy.
func declaredOwnership(plugins map[string]*ManagedPlugin) map[string]string {
	// Derive the component set dynamically from manifest declarations and
	// already-active components. This avoids hard-coding component names in
	// core: only plugin manifests enumerate the components they own.
	return declaredOwnershipForComponents(plugins, reconcileComponentsFromPlugins(plugins))
}

func declaredOwnershipForComponents(plugins map[string]*ManagedPlugin, allComponents []string) map[string]string {
	return rankedOwnershipForComponents(plugins, allComponents, false)
}

// rankedOwnershipForComponents also serves binding admission, where a failed
// preferred declaration must block a lower-ranked surviving provider.
func rankedOwnershipForComponents(plugins map[string]*ManagedPlugin, allComponents []string, includeFailed bool) map[string]string {
	type candidate struct {
		name                string
		rank                int
		consumesCredentials bool
		declaredGateTypes   int
	}
	desired := make(map[string]string)

	for _, comp := range allComponents {
		var candidates []candidate
		for name, mp := range plugins {
			if mp == nil || (!includeFailed && mp.State == StateFailed) || mp.Discovered.Manifest == nil {
				continue
			}
			c := componentOf(mp.Discovered.Manifest.Components, comp)
			if c == nil {
				// Genuine manifest-silent path: this plugin does NOT declare
				// `comp` in its manifest, yet it carries an active flag for it
				// (a legacy ActivateFromConfig / LoadEmbedded path set
				// ActiveComps[comp] directly). Such a plugin is eligible to
				// keep ownership only while it is actually active — it never
				// becomes a candidate from a cold start because no manifest
				// declaration authorizes it. Skip otherwise.
				if mp.State != StateActive || !mp.ActiveComps[comp] {
					continue
				}
				candidates = append(candidates, candidate{
					name:                name,
					rank:                pluginSourceRank(mp.Discovered.Source),
					consumesCredentials: mp.Discovered.Manifest.ConsumesCredentials,
				})
				continue
			}
			if !c.Enabled {
				continue
			}
			// Manifest-declared and enabled: eligible purely on source
			// precedence. Deployment mode (the legacy basic/local/cloud concept)
			// no longer filters candidates, and an enabled declared component is
			// owned by precedence regardless of whether it carries an
			// activate_when rule — the rule is now inert. The explicit-vs-silent
			// distinction is keyed off manifest declaration + Enabled (handled
			// above for the non-declared case), NOT off ActivateWhen != nil.
			var gateTypeCount int
			if comp == reviewComponentName {
				names, _ := declaredReviewGateTypes(c)
				gateTypeCount = len(names)
			}
			candidates = append(candidates, candidate{
				name:                name,
				rank:                pluginSourceRank(mp.Discovered.Source),
				consumesCredentials: mp.Discovered.Manifest.ConsumesCredentials,
				declaredGateTypes:   gateTypeCount,
			})
		}
		if len(candidates) == 0 {
			continue
		}
		// BuildPluginEnvironment in plugin_env.go deliberately withholds operator
		// credentials from plugins that do not declare ConsumesCredentials. For
		// auth only, such a plugin must not beat an equal-rank plugin that the host
		// permits to receive credentials. Name remains the final tie-break.
		sort.Slice(candidates, func(i, j int) bool {
			if candidates[i].rank != candidates[j].rank {
				return candidates[i].rank > candidates[j].rank
			}
			if comp == authComponentName && candidates[i].consumesCredentials != candidates[j].consumesCredentials {
				return candidates[i].consumesCredentials
			}
			if comp == reviewComponentName && candidates[i].declaredGateTypes != candidates[j].declaredGateTypes {
				return candidates[i].declaredGateTypes > candidates[j].declaredGateTypes
			}
			return candidates[i].name < candidates[j].name
		})
		winner := candidates[0]
		desired[comp] = winner.name

		// Detect tie within winning rank for WARN logging.
		if len(candidates) > 1 && candidates[1].rank == winner.rank {
			// Mirror the comparator exactly: a capability rule decided the tie
			// only if the winner is preferred over the immediate runner-up.
			// Equal credentials/counts still resolve by alphabetical name.
			decidingRule := "alphabetical_name"
			if comp == authComponentName && winner.consumesCredentials && !candidates[1].consumesCredentials {
				decidingRule = "consumes_credentials"
			}
			if comp == reviewComponentName && winner.declaredGateTypes > candidates[1].declaredGateTypes {
				decidingRule = "declared_gate_types"
			}
			others := []string{}
			for _, m := range candidates {
				if m.rank == winner.rank && m.name != winner.name {
					others = append(others, m.name)
				}
			}
			slog.Warn("plugin component ownership tie resolved",
				"component", comp,
				"winner", winner.name,
				"runners_up", others,
				"deciding_rule", decidingRule,
				"hint", "use plugins_disabled to remove the loser explicitly",
			)
		}
	}

	return desired
}
