package surface

import "sync"

var registeredDegradedToolNames struct {
	sync.RWMutex
	names []string
}

// RegisterDegradedToolNames registers the MCP tool names a plugin contributes
// to the degraded tool catalog.
func RegisterDegradedToolNames(names []string) {
	if len(names) == 0 {
		return
	}
	registeredDegradedToolNames.Lock()
	defer registeredDegradedToolNames.Unlock()
	registeredDegradedToolNames.names = append(registeredDegradedToolNames.names, names...)
}

// ActiveDegradedToolNames returns the union of core-owned tool names plus any
// registered by plugins. coreTools is the baseline set always present.
func ActiveDegradedToolNames(coreTools []string) []string {
	registeredDegradedToolNames.RLock()
	pluginNames := make([]string, len(registeredDegradedToolNames.names))
	copy(pluginNames, registeredDegradedToolNames.names)
	registeredDegradedToolNames.RUnlock()

	seen := make(map[string]struct{}, len(coreTools)+len(pluginNames))
	out := make([]string, 0, len(coreTools)+len(pluginNames))
	for _, n := range coreTools {
		if _, dup := seen[n]; !dup {
			seen[n] = struct{}{}
			out = append(out, n)
		}
	}
	for _, n := range pluginNames {
		if _, dup := seen[n]; !dup {
			seen[n] = struct{}{}
			out = append(out, n)
		}
	}
	return out
}
