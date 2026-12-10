package plugin

import (
	"fmt"

	"wefthq.dev/weft/internal/process"
)

// DiscoverBundledProcessProvider loads process YAMLs from discovered plugin
// bundle declarations using the same precedence as the component router.
//
// Resolves the same disabled-plugin policy as runtime discovery.
func DiscoverBundledProcessProvider(projectRoot string) (process.ProcessProvider, error) {
	disabled, err := ResolveDisabledSet(projectRoot, nil)
	if err != nil {
		return nil, err
	}
	return DiscoverBundledProcessProviderExcluding(projectRoot, disabled)
}

// DiscoverBundledProcessProviderExcluding is the disabled-aware variant.
// Discovered plugins whose Manifest.Name is in `disabled` are excluded from
// the bundled provider. A nil or empty `disabled` map matches the legacy
// unfiltered behavior.
func DiscoverBundledProcessProviderExcluding(projectRoot string, disabled map[string]struct{}) (process.ProcessProvider, error) {
	discovered, err := DiscoverAllIncludingDisabled(projectRoot)
	if err != nil {
		return nil, err
	}
	return NewBundledProcessProviderExcluding(discovered, disabled)
}

// NewBundledProcessProvider constructs a static process provider from plugin
// bundle workflow declarations.
//
// Equivalent to NewBundledProcessProviderExcluding(discovered, nil).
func NewBundledProcessProvider(discovered []DiscoveredPlugin) (process.ProcessProvider, error) {
	return NewBundledProcessProviderExcluding(discovered, nil)
}

// NewBundledProcessProviderExcluding is the disabled-aware variant of
// NewBundledProcessProvider. Plugins whose Manifest.Name is in `disabled`
// contribute no workflows. A nil or empty `disabled` map matches the legacy
// unfiltered behavior.
func NewBundledProcessProviderExcluding(discovered []DiscoveredPlugin, disabled map[string]struct{}) (process.ProcessProvider, error) {
	type sourceEntry struct {
		priority int
		data     []byte
	}

	processes := make(map[string]sourceEntry)
	register := func(name string, priority int, data []byte) {
		existing, ok := processes[name]
		if ok && existing.priority > priority {
			return
		}
		processes[name] = sourceEntry{
			priority: priority,
			data:     data,
		}
	}

	for _, dp := range discovered {
		if dp.Manifest == nil || dp.Manifest.Bundle == nil || dp.ReadFile == nil {
			continue
		}
		if _, skip := disabled[dp.Manifest.Name]; skip {
			continue
		}
		patternsComponent := dp.Manifest.Components.Get("patterns")
		if patternsComponent == nil || !patternsComponent.Enabled {
			continue
		}
		priority := pluginSourceRank(dp.Source)
		for _, workflow := range dp.Manifest.Bundle.Workflows {
			data, err := dp.ReadFile(workflow.Path)
			if err != nil {
				return nil, fmt.Errorf("read workflow %q from plugin %q: %w", workflow.Name, dp.Manifest.Name, err)
			}
			register(workflow.Name, priority, data)
		}
	}

	if len(processes) == 0 {
		return nil, nil
	}

	flat := make(map[string][]byte, len(processes))
	for name, entry := range processes {
		flat[name] = entry.data
	}
	return process.NewProcessProviderFromMap(flat), nil
}
