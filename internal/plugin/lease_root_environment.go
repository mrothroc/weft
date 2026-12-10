package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"

	"wefthq.dev/weft/core/jsonstrict"
	coreplugin "wefthq.dev/weft/core/plugin"
)

// AttachLeaseRootEnvironment only grants bootstrap to explicitly supporting
// local providers. Ambient or previously attached values never grant authority.
func AttachLeaseRootEnvironment(discovered []DiscoveredPlugin) {
	for i := range discovered {
		p := &discovered[i]
		if p.Env == nil {
			p.Env = make(map[string]string)
		}
		for _, key := range coreplugin.LeaseRootEnvKeys {
			p.Env[key] = ""
		}
	}
}

// ApplyLeaseRootEnvironment runs after Load and before Reconcile starts any
// child, using the same preferred-owner selection as component ownership.
func ApplyLeaseRootEnvironment(ctx context.Context, manager *PluginManager) error {
	r, _ := coreplugin.LeaseRootRegistrarFromContext(ctx).(*LeaseRootRegistry)
	if r == nil {
		return nil
	}
	owner, ok := manager.PreferredDeclaredPluginForComponent("gates")
	if !ok || owner.State != StateLoaded || !supportsLeaseRoots(owner.Discovered.Manifest) {
		return nil
	}
	setter, ok := owner.Transport.(EnvSetter)
	if !ok {
		return errors.New("lease_root_bootstrap_unsupported")
	}
	bootstrap, err := r.Bootstrap(owner.Discovered.Manifest.Name)
	if err != nil {
		return err
	}
	for key, value := range bootstrap.Environment() {
		owner.Discovered.Env[key] = value
		setter.SetEnv(key, value)
	}
	return nil
}

func supportsLeaseRoots(m *Manifest) bool {
	if m == nil || (m.Transport != "" && m.Transport != "stdio") {
		return false
	}
	c := m.Components.Get("gates")
	if c == nil || !c.Enabled {
		return false
	}
	for _, capability := range c.Capabilities {
		if capability.Name == coreplugin.LeaseRootContract && capability.Trust == "local" {
			return true
		}
	}
	return false
}

func leaseRootRequestParams(ctx context.Context, router *ComponentRouter, params json.RawMessage) (json.RawMessage, error) {
	value := coreplugin.LeaseRootFromContext(ctx)
	if value == nil {
		return params, nil
	}
	router.mu.RLock()
	owner := router.findProvider("gates")
	audience := ""
	supported := false
	if owner != nil && owner.Discovered.Manifest != nil {
		supported = supportsLeaseRoots(owner.Discovered.Manifest)
		audience = owner.Discovered.Manifest.Name
	}
	router.mu.RUnlock()
	if !supported {
		return nil, errors.New("lease_root_attestation_unsupported")
	}
	// Static declaration is only a hint. The selected handler must answer.
	response, err := router.RouteComponent(ctx, "gates", &Request{Type: TypeRequest, Component: "gates", Method: "workspace_root_contract", RequestID: uuid.NewString(), Params: json.RawMessage(`{}`)})
	if err != nil {
		return nil, err
	}
	var contract struct {
		Version   int  `json:"version"`
		Supported bool `json:"supported"`
	}
	if response == nil || response.Error != nil || jsonstrict.Decode(response.Result, &contract) != nil || contract.Version != 1 || !contract.Supported {
		return nil, errors.New("lease_root_attestation_unsupported")
	}
	value.Audience = audience
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(params, &envelope); err != nil {
		return nil, err
	}
	envelope["lease_root_context"], err = json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope)
}
