package plugin

import (
	"path/filepath"
	"strings"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// PlacementProviderResolver joins a pinned discovery inventory (including
// disabled installations) to the manager's current component bindings.
type PlacementProviderResolver struct {
	manager     *PluginManager
	projectRoot string
	declared    map[string][]placementDeclaration
}

type placementDeclaration struct {
	owner, component, source, dir string
}

// NewPlacementProviderResolver takes the unfiltered discovery result. The
// manager must have been loaded using the same discovery precedence.
func NewPlacementProviderResolver(manager *PluginManager, projectRoot string, inventory []DiscoveredPlugin) *PlacementProviderResolver {
	r := &PlacementProviderResolver{manager: manager, projectRoot: projectRoot, declared: make(map[string][]placementDeclaration)}
	selected := make(map[string]DiscoveredPlugin)
	for _, plugin := range inventory {
		if plugin.Manifest == nil {
			continue
		}
		name := plugin.Manifest.Name
		if prior, ok := selected[name]; !ok || pluginSourceRank(plugin.Source) > pluginSourceRank(prior.Source) {
			selected[name] = plugin
		}
	}
	for _, plugin := range selected {
		manifest := plugin.Manifest
		if !trustedPlacementInstallation(plugin.Source, plugin.Dir, manifest.Transport, projectRoot) ||
			coreplugin.ValidatePlacementCapabilities(manifest.Components, manifest.Transport) != nil {
			continue
		}
		for _, component := range manifest.Components.Names() {
			declaration := manifest.Components.Get(component)
			if declaration == nil {
				continue
			}
			for _, capability := range declaration.Capabilities {
				if name, ok := strings.CutPrefix(capability.Name, "placement:"); ok {
					r.declared[name] = append(r.declared[name], placementDeclaration{manifest.Name, component, plugin.Source, placementPhysicalPath(plugin.Dir)})
				}
			}
		}
	}
	return r
}

// Resolve finds one trusted declared owner and returns its current binding.
// Ambiguity includes eligible installations whose components are disabled.
func (r *PlacementProviderResolver) Resolve(name string) (ComponentBinding, error) {
	r.manager.mu.Lock()
	defer r.manager.mu.Unlock()
	return r.resolveLocked(name)
}

// ResolveForTaskOwner verifies the pinned task binding in the same ownership
// snapshot used to resolve the placement.
func (r *PlacementProviderResolver) ResolveForTaskOwner(name string, task ComponentBinding) (ComponentBinding, bool, error) {
	pm := r.manager
	pm.mu.Lock()
	defer pm.mu.Unlock()
	binding, err := r.resolveLocked(name)
	if err != nil || task.Owner == "" || task.Component == "" || task.Validate() != nil {
		return binding, false, err
	}
	current := pm.componentBindingsLocked(task.Component)[0]
	same := current.Same(task) && binding.provider == current.provider &&
		binding.Source == current.Source && placementPhysicalPath(binding.Dir) == placementPhysicalPath(current.Dir) &&
		binding.transport == current.transport
	return binding, same, nil
}

func (r *PlacementProviderResolver) resolveLocked(name string) (ComponentBinding, error) {
	candidates := r.declared[name]
	if len(candidates) == 0 {
		return ComponentBinding{}, &daemonproto.UnregisteredPlacementError{Placement: name}
	}
	if len(candidates) > 1 {
		return ComponentBinding{}, &daemonproto.DisabledPlacementProviderError{Placement: name, Reason: daemonproto.PlacementProviderAmbiguous}
	}
	candidate := candidates[0]
	pm := r.manager
	mp := pm.plugins[candidate.owner]
	if mp == nil || mp.Discovered.Manifest == nil {
		return ComponentBinding{}, &daemonproto.DisabledPlacementProviderError{Placement: name, Reason: daemonproto.PlacementProviderInactive}
	}
	discovered := mp.Discovered
	if !trustedPlacementInstallation(discovered.Source, discovered.Dir, discovered.Manifest.Transport, r.projectRoot) {
		return ComponentBinding{}, &daemonproto.DisabledPlacementProviderError{Placement: name, Reason: daemonproto.PlacementProviderUntrusted}
	}
	switch mp.Transport.(type) {
	case nil:
		return ComponentBinding{}, &daemonproto.DisabledPlacementProviderError{Placement: name, Reason: daemonproto.PlacementProviderInactive}
	case *StdioTransport, *RecoverableTransport:
	default:
		return ComponentBinding{}, &daemonproto.DisabledPlacementProviderError{Placement: name, Reason: daemonproto.PlacementProviderUntrusted}
	}

	binding := pm.componentBindingsLocked(candidate.component)[0]
	if binding.provider != mp || binding.Source != candidate.source || placementPhysicalPath(binding.Dir) != candidate.dir || binding.Validate() != nil || !declaresPlacement(binding.Capabilities, name) {
		return ComponentBinding{}, &daemonproto.DisabledPlacementProviderError{Placement: name, Reason: daemonproto.PlacementProviderInactive}
	}
	return binding, nil
}

func declaresPlacement(capabilities []CapabilityDecl, name string) bool {
	for _, capability := range capabilities {
		if capability.Name == "placement:"+name && capability.Category == "worker" && capability.Trust == "cloud" {
			return true
		}
	}
	return false
}

func trustedPlacementInstallation(source, dir, transport, root string) bool {
	if (source != SourceUser && source != SourceInstalled) || transport != "stdio" || !filepath.IsAbs(dir) || !filepath.IsAbs(root) {
		return false
	}
	projectPlugins := placementPhysicalPath(filepath.Join(root, ".weft", "plugins"))
	candidate := placementPhysicalPath(dir)
	rel, err := filepath.Rel(projectPlugins, candidate)
	return err == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// Resolve existing ancestors too, so a missing leaf cannot hide a project-local
// installation behind a symlinked prefix.
func placementPhysicalPath(abs string) string {
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	parent := filepath.Dir(abs)
	if parent == abs {
		return abs
	}
	return filepath.Join(placementPhysicalPath(parent), filepath.Base(abs))
}
