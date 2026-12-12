package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/capability"
)

// ErrCapabilityConflict prevents serving a partial or stale provider list.
var ErrCapabilityConflict = errors.New("capability publication refused")

// manifestCapability projects a declaration into the registry's precedence record.
func manifestCapability(pluginID, component, source string, decl CapabilityDecl) (capability.Capability, bool) {
	if decl.Name == "" {
		slog.Warn("skipping plugin capability with empty name", "plugin", pluginID, "component", component)
		return capability.Capability{}, false
	}
	var trust capability.Trust
	switch decl.Trust {
	case "local":
		trust = capability.TrustLocal
	case "cloud":
		trust = capability.TrustCloud
	default:
		slog.Warn("skipping plugin capability with unknown trust", "plugin", pluginID, "component", component, "capability", decl.Name, "trust", decl.Trust)
		return capability.Capability{}, false
	}
	return capability.Capability{
		Name: decl.Name, Composable: decl.Composable, Source: pluginID, Component: component, DiscoverySource: source,
		SourceRank: PluginSourceRank(source), Trust: trust, Category: decl.Category, Label: decl.Label,
	}, true
}

type runtimeContextSnapshot struct {
	composable    bool
	owners        map[string]transport.PluginIdentity
	providers     map[string][]transport.CapabilityProvider
	contributions []capability.Capability
}

// publishRuntimeContextLocked uses the same active ownership transaction as
// routing. The registry resolves declaration conflicts and ranks contributions.
func (pm *PluginManager) publishRuntimeContextLocked() error {
	snapshot := &runtimeContextSnapshot{
		owners:    make(map[string]transport.PluginIdentity),
		providers: make(map[string][]transport.CapabilityProvider),
	}
	// Include declarations with invalid trust in agreement before filtering.
	modes := make(map[string]capability.Capability)
	var scalarErr error
	for component, owner := range pm.ownership {
		mp := pm.plugins[owner]
		if mp == nil || mp.State != StateActive || !mp.ActiveComps[component] {
			continue
		}
		source := mp.Discovered.Source
		snapshot.owners[component] = transport.PluginIdentity{PluginID: owner, DiscoverySource: source}
		declaration := mp.Discovered.Manifest.Components.Get(component)
		if declaration == nil {
			continue
		}
		seen := make(map[string]CapabilityDecl, len(declaration.Capabilities))
		for _, decl := range declaration.Capabilities {
			if decl.Composable && strings.TrimSpace(decl.Name) == "" {
				return fmt.Errorf("%w: empty capability name from %q/%q", ErrCapabilityConflict, owner, component)
			}
			candidate := capability.Capability{Name: decl.Name, Source: owner, Component: component, Composable: decl.Composable}
			if prior, ok := modes[decl.Name]; ok && prior.Composable != decl.Composable {
				return fmt.Errorf("%w: %w", ErrCapabilityConflict, &capability.ConflictError{Name: decl.Name, First: prior, Second: candidate})
			}
			modes[decl.Name] = candidate
			if decl.Name != "" {
				if previous, exists := seen[decl.Name]; exists && previous != decl {
					err := fmt.Errorf("conflicting capability declaration %q from %q/%q", decl.Name, owner, component)
					if decl.Composable {
						return fmt.Errorf("%w: %w", ErrCapabilityConflict, err)
					}
					// Keep scanning so a scalar error cannot mask a fatal mixed declaration.
					scalarErr = err
				}
				seen[decl.Name] = decl
			}
			if record, ok := manifestCapability(owner, component, source, decl); ok {
				snapshot.contributions = append(snapshot.contributions, record)
			} else if decl.Composable {
				return fmt.Errorf("%w: invalid capability %q from %q/%q", ErrCapabilityConflict, decl.Name, owner, component)
			}
		}
	}

	if scalarErr != nil {
		return scalarErr
	}
	registry := capability.New()
	if err := registry.ReplaceNamespace("manifest", snapshot.contributions); err != nil {
		return fmt.Errorf("%w: %w", ErrCapabilityConflict, err)
	}
	for _, provider := range registry.AllProviders() {
		snapshot.composable = snapshot.composable || provider.Composable
		snapshot.providers[provider.Name] = append(snapshot.providers[provider.Name], transport.CapabilityProvider{
			PluginIdentity: transport.PluginIdentity{PluginID: provider.Source, DiscoverySource: provider.DiscoverySource},
			Component:      provider.Component,
		})
	}
	pm.runtimeContext = snapshot
	return nil
}

// ManifestCapabilityContributions returns the latest coherent manifest
// contribution set for publication into the application's wider registry.
func (pm *PluginManager) ManifestCapabilityContributions() ([]capability.Capability, bool) {
	records, ready, _ := pm.ManifestCapabilitySnapshot()
	return records, ready
}

// ManifestCapabilitySnapshot also reports a latched refusal so publishers can
// withdraw stale manifest contributions even when component owners did not change.
func (pm *PluginManager) ManifestCapabilitySnapshot() ([]capability.Capability, bool, error) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.capabilityErr != nil {
		return nil, false, pm.capabilityErr
	}
	if !pm.publicationOwnershipReady || pm.runtimeContext == nil {
		return nil, false, nil
	}
	return append([]capability.Capability(nil), pm.runtimeContext.contributions...), true, nil
}

// StampRuntimeContext takes a copy before applying host-owned request metadata.
func (pm *PluginManager) stampRuntimeContext(identity ServingPluginIdentity, target Transport, component string, req *Request) (*Request, error) {
	bound := *req
	bound.RuntimeContext = nil
	pm.mu.Lock()
	snapshot := pm.runtimeContext
	conflict := pm.capabilityErr
	mp := pm.plugins[identity.ID]
	ready := pm.publicationOwnershipReady
	valid := mp != nil && mp.Transport == target &&
		ServingIdentityFromDiscovered(mp.Discovered) == identity
	active := valid && mp.State == StateActive
	if component != "" {
		valid = active && pm.ownership[component] == identity.ID
	} else {
		// The tool catalog can admit a non-stdio fallback with no owned
		// components. It remains callable without an active recipient stamp.
		valid = valid && (active || mp.State == StateLoaded && mp.Discovered.Manifest.Transport != "stdio")
	}
	pm.mu.Unlock()
	if conflict != nil {
		return nil, conflict
	}
	if !ready || snapshot == nil {
		// A protected recipient refuses omission. Keep unprotected paths
		// callable for managers that have no admitted snapshot.
		return &bound, nil
	}
	if !valid {
		return nil, &ProtocolError{Code: "FORBIDDEN", Message: "plugin binding changed before request admission"}
	}
	if !active {
		return &bound, nil
	}
	switch target.(type) {
	case *HTTPTransport:
		return &bound, nil
	}
	value := transport.RuntimeContext{
		Version: transport.RuntimeContextVersion,
		Recipient: transport.PluginIdentity{
			PluginID: identity.ID, DiscoverySource: identity.Origin,
		},
		ComponentOwners: snapshot.owners,
		Capabilities:    snapshot.providers,
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if snapshot.composable {
		if _, err := transport.DecodeRuntimeContext(raw); err != nil {
			return nil, err
		}
	}
	bound.RuntimeContext = raw
	return &bound, nil
}

type runtimeContextToolTransport struct {
	Transport
	manager  *PluginManager
	identity ServingPluginIdentity
}

// Unwrap returns the provider transport for identity inspection.
func (t runtimeContextToolTransport) Unwrap() Transport {
	return t.Transport
}

func (t runtimeContextToolTransport) Send(ctx context.Context, req *Request) (*Response, error) {
	bound, err := t.manager.stampRuntimeContext(t.identity, t.Transport, "", req)
	if err != nil {
		return nil, err
	}
	return t.Transport.Send(ctx, bound)
}

// BindToolRuntimeContext admits a direct bundle tool send against current ownership.
func (pm *PluginManager) BindToolRuntimeContext(target Transport, identity ServingPluginIdentity) Transport {
	if pm == nil || target == nil || identity.ID == "" {
		return target
	}
	return runtimeContextToolTransport{Transport: target, manager: pm, identity: identity}
}
