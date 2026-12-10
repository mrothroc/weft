package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/storepaths"
)

// SelectedStoreReadPolicy is the neutral decoded host policy for absent reads.
type SelectedStoreReadPolicy struct {
	AllowEmpty     bool
	RefusalMessage string
}

type refusalReadPolicy struct {
	Version int    `json:"version"`
	Refuse  string `json:"refuse,omitempty"`
}

// DecodeSelectedStoreReadPolicy validates the host's transport snapshot.
func DecodeSelectedStoreReadPolicy(value string) (SelectedStoreReadPolicy, error) {
	if value == "1" {
		return SelectedStoreReadPolicy{AllowEmpty: true}, nil
	}
	if !strings.HasPrefix(strings.TrimSpace(value), "{") {
		return SelectedStoreReadPolicy{}, nil
	}
	var wire refusalReadPolicy
	if err := json.Unmarshal([]byte(value), &wire); err != nil {
		return SelectedStoreReadPolicy{}, fmt.Errorf("invalid selected-store read policy: %w", err)
	}
	if wire.Version != 1 || strings.TrimSpace(wire.Refuse) == "" {
		return SelectedStoreReadPolicy{}, fmt.Errorf("invalid selected-store read policy: expected version 1 and a nonempty refusal message")
	}
	return SelectedStoreReadPolicy{RefusalMessage: wire.Refuse}, nil
}

// SelectedStoreReadAdmission captures the winning declaration and path before
// any plugin can start or be materialized.
type SelectedStoreReadAdmission struct {
	component string
	owner     string
	local     bool
	declared  DiscoveredPlugin
	policy    storepaths.ReadPolicy
}

func PrepareSelectedStoreReadPolicy(root, selected, component string, cfg *config.Config) (SelectedStoreReadAdmission, error) {
	admission := SelectedStoreReadAdmission{component: component}
	if root == "" && selected == "" {
		return admission, nil
	}
	disabled, err := ResolveDisabledSet(root, cfg)
	if err != nil {
		return admission, err
	}
	discovered, err := DiscoverAllIncludingDisabledReadOnly(root)
	if err != nil {
		return admission, err
	}
	declared := make(map[string]*ManagedPlugin, len(discovered))
	for _, candidate := range FilterEnabled(root, discovered, disabled) {
		declared[candidate.Manifest.Name] = &ManagedPlugin{Discovered: candidate}
	}
	admission.owner = rankedOwnershipForComponents(declared, []string{component}, true)[component]
	if owner := declared[admission.owner]; owner != nil {
		admission.declared = owner.Discovered
		admission.local = owner.Discovered.Manifest.ConsumesLocalStore
		if admission.local {
			admission.policy, err = storepaths.EvaluateRead(selected, root, os.Stat)
		}
	}
	return admission, err
}

// Apply checks that executable discovery kept the admitted declaration before
// attaching the path and policy to the selected consumer's transport.
func (a SelectedStoreReadAdmission) Apply(pm *PluginManager) (bool, error) {
	owner, found := pm.PreferredDeclaredPluginForComponent(a.component)
	if found != (a.owner != "") || found && (owner.Discovered.Manifest.Name != a.owner || owner.Discovered.Manifest.ConsumesLocalStore != a.local) {
		return false, fmt.Errorf("selected %s provider changed during store admission", a.component)
	}
	if found && a.declared.Source != SourceEmbedded &&
		(owner.Discovered.Source != a.declared.Source || !sameStoreProviderDirectory(a.declared.Dir, owner.Discovered.Dir)) {
		return false, fmt.Errorf("selected %s declaration changed during store admission", a.component)
	}
	if a.local {
		applyStoreReadEnvironment(owner, a.policy.Path, selectedStoreReadGrant(a.policy, true))
	}
	return a.policy.CanonicalAbsent, nil
}

func sameStoreProviderDirectory(before, after string) bool {
	if before == after {
		return true
	}
	first, err := os.Stat(before)
	if err != nil {
		return false
	}
	second, err := os.Stat(after)
	return err == nil && os.SameFile(first, second)
}

// ApplySelectedStoreReadPolicy updates declarations and transport snapshots before
// child startup. It serializes a decision; path legitimacy remains in storepaths.
func ApplySelectedStoreReadPolicy(pm *PluginManager, policy storepaths.ReadPolicy, enabled bool) {
	for _, mp := range pm.AllPlugins() {
		applyStoreReadEnvironment(mp, policy.Path, selectedStoreReadGrant(policy, enabled))
	}
}

func selectedStoreReadGrant(policy storepaths.ReadPolicy, enabled bool) string {
	grant := "0"
	if policy.RefusalMessage != "" && enabled {
		encoded, _ := json.Marshal(refusalReadPolicy{Version: 1, Refuse: policy.RefusalMessage})
		grant = string(encoded)
	} else if enabled && policy.AllowEmptyWhenAbsent {
		grant = "1"
	}
	return grant
}

func applyStoreReadEnvironment(mp *ManagedPlugin, path, grant string) {
	if mp.Discovered.Env == nil {
		mp.Discovered.Env = make(map[string]string)
	}
	for key, value := range map[string]string{"WEFT_DB": path, StoreAbsentReadsEnvKey: grant} {
		mp.Discovered.Env[key] = value
		if setter, ok := mp.Transport.(EnvSetter); ok {
			setter.SetEnv(key, value)
		}
	}
}
