package plugin

import (
	"io/fs"
	"log/slog"
	"path"

	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin/bundled"
)

// HasProtocolOnlyComponents reports whether a manifest opts into publication
// admission through an enabled component.
func (m *Manifest) HasProtocolOnlyComponents() bool {
	for _, component := range m.Components.AllComponents() {
		if component != nil && component.Enabled && component.ProtocolOnly {
			return true
		}
	}
	return false
}

// RetainedComponentKinds distinguishes ordinary ownership from runtime
// ownership. A missing declaration cannot grant publication.
func (m *Manifest) RetainedComponentKinds(owners map[string]string) (ordinary, runtime bool) {
	for name, owner := range owners {
		if owner != m.Name {
			continue
		}
		if component := m.Components.Get(name); component != nil && !component.ProtocolOnly {
			return true, true
		}
		runtime = true
	}
	return false, runtime
}

// AdmitBundlePublication is the common gate for static bundle readers.
// A nil ownership view means the caller could not establish ownership.
func AdmitBundlePublication(manifest *Manifest, owners map[string]string) bool {
	if !manifest.HasProtocolOnlyComponents() {
		return true
	}
	ordinary, retained := manifest.RetainedComponentKinds(owners)
	if owners != nil && (ordinary || !retained) {
		return true
	}
	slog.Debug("withholding plugin bundle publication", "plugin", manifest.Name,
		"error_kind", "protocol_only_component", "ownership_known", owners != nil)
	return false
}

// ProjectedPublicationOwners uses the same ownership selector as Reconcile
// with discovery metadata only. For ownership ranking, embedded metadata
// standing in for a staged package uses the bundled source rank.
func ProjectedPublicationOwners(inventory []DiscoveredPlugin, disabled map[string]struct{}) map[string]string {
	plugins := make(map[string]*ManagedPlugin, len(inventory))
	for _, dp := range inventory {
		if dp.Manifest == nil {
			continue
		}
		name := dp.Manifest.Name
		if _, skip := disabled[name]; skip {
			continue
		}
		if dp.Source == SourceEmbedded && hasStagedManifest(name) {
			dp.Source = SourceBundled
		}
		plugins[name] = &ManagedPlugin{Discovered: dp, State: StateLoaded}
	}
	return declaredOwnership(plugins)
}

func hasStagedManifest(name string) bool {
	_, err := fs.Stat(bundled.FS, path.Join(bundledStagedRoot, name, "plugin.yaml"))
	return err == nil
}

// DiscoverPublicationInventory returns a read-only inventory with enough
// evidence to project publication. A degraded caller can keep serving
// unmarked sources with a nil ownership view.
func DiscoverPublicationInventory(root string, resolved *config.Config) ([]DiscoveredPlugin, map[string]string, error) {
	disabled, err := ResolveDisabledSet(root, resolved)
	if err != nil {
		return nil, nil, err
	}
	inventory, err := DiscoverAllIncludingDisabledReadOnly(root, true)
	if err != nil {
		return nil, nil, err
	}
	inventory = FilterEnabled(root, inventory, disabled)
	return inventory, ProjectedPublicationOwners(inventory, nil), nil
}

// PublicationSnapshot pairs the manager's manifest identities and published
// ownership. During a transition an invalidated binding cannot admit assets.
func (pm *PluginManager) PublicationSnapshot() ([]DiscoveredPlugin, map[string]string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	inventory := make([]DiscoveredPlugin, 0, len(pm.plugins))
	owners := make(map[string]string, len(pm.ownership))
	for _, mp := range pm.plugins {
		if mp != nil && mp.Discovered.Manifest != nil {
			inventory = append(inventory, mp.Discovered)
		}
	}
	if !pm.publicationOwnershipReady {
		return inventory, nil
	}
	for component, owner := range pm.ownership {
		mp := pm.plugins[owner]
		if mp == nil || mp.State != StateActive || !mp.ActiveComps[component] {
			return inventory, nil
		}
		owners[component] = owner
	}
	return inventory, owners
}

// ToolPublicationSnapshot captures catalog inputs without keeping live
// ManagedPlugin pointers while schemas are read.
func (pm *PluginManager) ToolPublicationSnapshot() ([]ManagedPlugin, map[string]string, map[string]string, bool) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	plugins := make([]ManagedPlugin, 0, len(pm.plugins))
	for _, mp := range pm.plugins {
		if mp != nil {
			plugins = append(plugins, *mp)
		}
	}
	owners, preferred := pm.ownershipAdmissionSnapshotLocked()
	return plugins, owners, preferred, pm.publicationOwnershipReady
}
