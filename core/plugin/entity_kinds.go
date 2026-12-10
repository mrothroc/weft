package plugin

import (
	"fmt"

	"wefthq.dev/weft/core/entity"
)

// EntityKindDecl is the parsed form of a single entity-kind entry under
// the plugin manifest's `components.entities.config.kinds` map.
//
// The runtime registry installs the declared kinds when the plugin activates
// so callers can fail fast for
// unknown kinds with apperrors.ErrInvalid.
type EntityKindDecl struct {
	Kind         entity.Kind         `json:"kind"`
	Capabilities entity.Capabilities `json:"capabilities"`
}

// DeclaredEntityKinds returns the entity-kind declarations parsed from
// the manifest's components.entities.config.kinds section. Returns an
// empty slice when no entities component is declared or it has no
// kinds.
//
// Expected manifest shape (YAML):
//
//	components:
//	  entities:
//	    enabled: true
//	    config:
//	      kinds:
//	        - kind: alpha
//	          capabilities:
//	            create: true
//	            list: true
//	            update: true
//	            action: true
//	            lifecycle: true
//	            validate: true
//	        - kind: beta
//	          capabilities:
//	            create: true
//	            list: true
//	            update: true
//
// Unknown capability keys are ignored; missing keys default to false.
// Returns an error only when the kinds list itself is malformed
// (e.g. a kinds entry is not a map or the kind field is missing).
func (m *Manifest) DeclaredEntityKinds() ([]EntityKindDecl, error) {
	if m == nil {
		return nil, nil
	}
	entities := m.Components.Get("entities")
	if entities == nil {
		return nil, nil
	}
	raw, ok := entities.Config["kinds"]
	if !ok {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("components.entities.config.kinds must be a list, got %T", raw)
	}
	out := make([]EntityKindDecl, 0, len(list))
	for i, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("components.entities.config.kinds[%d] must be a map, got %T", i, item)
		}
		kindRaw, ok := entry["kind"]
		if !ok {
			return nil, fmt.Errorf("components.entities.config.kinds[%d]: kind is required", i)
		}
		kindStr, ok := kindRaw.(string)
		if !ok || kindStr == "" {
			return nil, fmt.Errorf("components.entities.config.kinds[%d].kind must be a non-empty string", i)
		}
		decl := EntityKindDecl{Kind: entity.Kind(kindStr)}
		if capsRaw, present := entry["capabilities"]; present {
			capsMap, ok := capsRaw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("components.entities.config.kinds[%d].capabilities must be a map, got %T", i, capsRaw)
			}
			caps, err := parseCapabilities(capsMap)
			if err != nil {
				return nil, fmt.Errorf("components.entities.config.kinds[%d].%w", i, err)
			}
			decl.Capabilities = caps
		}
		out = append(out, decl)
	}
	return out, nil
}

// parseCapabilities parses a capabilities map. Unknown keys are ignored
// (forward-compat — older hosts must tolerate new capability flags from
// newer plugins). Known keys with non-bool values are a hard error: a
// manifest typo like `create: yes` (string) silently disabling the flag
// would be a footgun.
func parseCapabilities(m map[string]any) (entity.Capabilities, error) {
	knownKeys := []string{"create", "get", "list", "update", "delete", "batch_update", "action", "lifecycle", "history", "validate"}
	flags := map[string]bool{}
	for _, key := range knownKeys {
		raw, present := m[key]
		if !present {
			continue
		}
		b, ok := raw.(bool)
		if !ok {
			return entity.Capabilities{}, fmt.Errorf("capabilities.%s must be a bool, got %T", key, raw)
		}
		flags[key] = b
	}
	return entity.Capabilities{
		Create:      flags["create"],
		Get:         flags["get"],
		List:        flags["list"],
		Update:      flags["update"],
		Delete:      flags["delete"],
		BatchUpdate: flags["batch_update"],
		Action:      flags["action"],
		Lifecycle:   flags["lifecycle"],
		History:     flags["history"],
		Validate:    flags["validate"],
	}, nil
}
