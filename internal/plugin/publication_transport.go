package plugin

import wire "wefthq.dev/weft/core/plugin/transport"

// protocolOnlyRequestAdmission guards even callers that hold a direct
// transport handle. Handshake and shutdown use lifecycle frames, and ping
// remains available to monitor the retained process.
func (pm *PluginManager) protocolOnlyRequestAdmission(mp *ManagedPlugin) func(*Request) error {
	if !mp.Discovered.Manifest.HasProtocolOnlyComponents() {
		return nil
	}
	return func(req *Request) error {
		if req.Component == "plugin" && req.Method == wire.MethodPing {
			return nil
		}
		pm.mu.Lock()
		defer pm.mu.Unlock()
		manifest := mp.Discovered.Manifest
		if pm.publicationOwnershipReady && pm.plugins[manifest.Name] == mp && mp.State == StateActive {
			for component, active := range mp.ActiveComps {
				if !active || pm.ownership[component] != manifest.Name {
					continue
				}
				if declared := manifest.Components.Get(component); declared != nil && declared.Enabled {
					if !declared.ProtocolOnly || component == req.Component {
						return nil
					}
				}
			}
		}
		return &ProtocolError{
			Code:    wire.ProtocolCodeForbidden,
			Message: "protocol-only plugin transport cannot serve the requested component",
			Details: map[string]any{"error_kind": "protocol_only_component"},
		}
	}
}
