package plugin

import (
	"fmt"
	"path/filepath"
	"sort"

	"wefthq.dev/weft/core/process"
)

// StaticGateInventory collects bundle.gates from enabled component owners
// and gate types from the selected, enabled review component.
// It uses the same ownership selection as Reconcile without transports,
// activation, or handler probing. A partially superseded plugin still
// contributes its declarations; membership makes no routing guarantee.
func StaticGateInventory(discovered []DiscoveredPlugin, disabled map[string]struct{}) []process.GateInventory {
	plugins := make(map[string]*ManagedPlugin)
	for _, dp := range discovered {
		if dp.Manifest == nil {
			continue
		}
		name := dp.Manifest.Name
		if _, skip := disabled[name]; skip {
			continue
		}
		if old := plugins[name]; old != nil && pluginSourceRank(old.Discovered.Source) >= pluginSourceRank(dp.Source) {
			continue
		}
		plugins[name] = &ManagedPlugin{Discovered: dp, State: StateLoaded}
	}
	owners := declaredOwnership(plugins)
	active := make(map[string]bool)
	for _, name := range owners {
		active[name] = true
	}
	var inventory []process.GateInventory
	for name := range active {
		dp := plugins[name].Discovered
		origin := dp.Source
		if dp.Dir != "" {
			manifestName := "plugin.yaml"
			if dp.PackageJSON != nil {
				manifestName = "plugin.json"
			}
			origin = filepath.Join(dp.Dir, manifestName)
		}
		source := fmt.Sprintf("%s@%s (%s; source=%s)", name, dp.Manifest.Version, origin, dp.Source)
		if dp.Manifest.Bundle != nil && len(dp.Manifest.Bundle.Gates) > 0 {
			entry := process.GateInventory{Source: source + " bundle.gates"}
			for _, declaration := range dp.Manifest.Bundle.Gates {
				entry.Names = append(entry.Names, declaration.Name)
			}
			entry.Names = process.UniqueSortedNames(entry.Names)
			inventory = append(inventory, entry)
		}
		if owners["review"] == name {
			review := dp.Manifest.Components.Get("review")
			// Ownership requires a declared, enabled component here: these plugins
			// have no runtime ActiveComps. Do not use Manifest.GateTypes, which
			// includes unrelated components and applies a manifest-wide fallback.
			names, field := declaredReviewGateTypes(review)
			inventory = append(inventory, process.GateInventory{
				Source: source + " review component " + field,
				Names:  process.UniqueSortedNames(names),
			})
		}
	}
	sort.Slice(inventory, func(i, j int) bool { return inventory[i].Source < inventory[j].Source })
	return inventory
}
