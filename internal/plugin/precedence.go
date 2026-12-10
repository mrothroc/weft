package plugin

// PreferredPluginForComponent returns the highest-priority active plugin for a
// component using the same precedence as the component router.
func (pm *PluginManager) PreferredPluginForComponent(component string) (*ManagedPlugin, bool) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	return preferredPluginForComponent(pm.plugins, component, true)
}

// PreferredLoadedPluginForComponent returns the highest-priority loaded plugin
// whose manifest declares support for the given component, regardless of whether
// that component is currently active.
func (pm *PluginManager) PreferredLoadedPluginForComponent(component string) (*ManagedPlugin, bool) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	return preferredPluginForComponent(pm.plugins, component, false)
}

func preferredPluginForComponent(plugins map[string]*ManagedPlugin, component string, activeOnly bool) (*ManagedPlugin, bool) {
	bestRank := -1
	var best *ManagedPlugin

	for _, mp := range plugins {
		if !pluginMatchesComponent(mp, component, activeOnly) {
			continue
		}
		rank := pluginSourceRank(mp.Discovered.Source)
		if rank > bestRank {
			bestRank = rank
			best = mp
		}
	}

	return best, best != nil
}

func pluginMatchesComponent(mp *ManagedPlugin, component string, activeOnly bool) bool {
	if mp == nil || mp.Discovered.Manifest == nil || mp.State == StateFailed {
		return false
	}
	if activeOnly {
		return mp.State == StateActive && mp.ActiveComps[component]
	}
	for _, comp := range mp.Discovered.Manifest.EnabledComponents() {
		if comp == component {
			return true
		}
	}
	return false
}

func pluginSourceRank(source string) int {
	switch source {
	case SourceProject:
		return 4
	case SourceUser, SourceInstalled:
		return 3
	case SourceEmbedded:
		return 2
	case SourceBundled:
		return 1
	default:
		return 0
	}
}

// PluginSourceRank is the canonical precedence accessor for plugin discovery
// sources, exported so host wiring (e.g. internal/app catalog dedup) can apply
// the SAME precedence the component router uses without re-implementing the
// ladder. Higher rank wins: project-local (4) > user/installed (3) > embedded
// (2) > bundled (1) > unknown (0).
//
// Domain-neutral by construction: the ranker operates on the discovery
// source string only and carries no SDLC vocabulary.
func PluginSourceRank(source string) int {
	return pluginSourceRank(source)
}
