package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/storepaths"
)

// OpenLandRuntime boots the provider layer without dispatch or a store probe.
func OpenLandRuntime(j *landqueue.Journal, stop ReviewStopLoader) (landqueue.Coordinator, func() error, error) {
	var coordinator landqueue.Coordinator
	m := j.Manifest
	cfg, err := config.Resolve(m.Scope.Project)
	if err != nil {
		return coordinator, nil, err
	}
	reg := capability.New()
	pr := initPlugins(context.Background(), storepaths.ForProjectStore("", m.Scope.Project).ProjectDB(), m.Scope.Project, cfg.Config, "", reg, nil)
	closeRuntime := func() error {
		for _, heartbeat := range pr.heartbeats {
			heartbeat.Stop()
		}
		return pr.pluginMgr.Close()
	}
	ok := false
	defer func() {
		if !ok {
			_ = closeRuntime()
		}
	}()
	if pr.bootErr != nil {
		return coordinator, nil, pr.bootErr
	}
	pm := pr.pluginMgr
	if err = registerManifestCapabilitiesByOwnership(pm, reg); err != nil {
		return coordinator, nil, err
	}
	router := plugin.NewComponentRouter(pm)
	gitBinding, gitIdentity, err := landBinding(router, reg, m.Scope.Project, wire.ComponentGitHost, wire.CapabilityGitLandV1, m.GitProvider)
	if err != nil {
		return coordinator, nil, err
	}
	verifyBinding, verifyIdentity, err := landBinding(router, reg, m.Scope.Project, "gates", wire.LandVerificationCapability, m.VerificationProvider)
	if err != nil {
		return coordinator, nil, err
	}
	coordinator.Identity = landqueue.Identity{Git: gitIdentity, Verification: verifyIdentity}
	if j.LegacyTerminalOutcome() != "" {
		ok = true
		return coordinator, closeRuntime, nil
	}

	storageBinding, storageIdentity, err := landStorageBinding(router, reg)
	if err != nil {
		return coordinator, nil, err
	}

	bindings := []plugin.ComponentBinding{gitBinding, verifyBinding, storageBinding}
	latch := &daemonBindingLatch{manager: pm, bindings: bindings}
	unwatch := pm.OnOwnershipChange(func(_ []plugin.OwnershipChange) { _ = latch.check("land") })
	if err = latch.check("land"); err != nil {
		unwatch()
		return coordinator, nil, err
	}
	pinned := plugin.NewPinnedComponentRouter(router, bindings, latch.check)
	gitLatch := &daemonBindingLatch{manager: pm, bindings: bindings[:1]}
	cleanup := plugin.NewPinnedComponentRouter(router, bindings[:1], gitLatch.check)
	verifyBindings := []plugin.ComponentBinding{verifyBinding}
	verifyLatch := &daemonBindingLatch{manager: pm, bindings: verifyBindings}
	status := plugin.NewPinnedComponentRouter(router, verifyBindings, verifyLatch.check)
	discovered, owners := pm.PublicationSnapshot()
	disabled := plugin.DisabledSetFromConfig(cfg.PluginsDisabled)
	var patternSources []plugin.DiscoveredPlugin
	for _, candidate := range discovered {
		if candidate.Manifest.Name == owners["patterns"] && plugin.AdmitBundlePublication(candidate.Manifest, owners) {
			patternSources = append(patternSources, candidate)
		}
	}
	patterns, err := plugin.NewBundledProcessProviderExcluding(patternSources, disabled)
	if err != nil {
		return coordinator, nil, fmt.Errorf("build land verification process provider: %w", err)
	}
	fallback, err := landVerificationFallback(context.Background(), m.Scope.Project, patterns, cfg.Process)
	if err != nil {
		return coordinator, nil, err
	}
	var names []string
	for _, inventory := range plugin.StaticGateInventory(discovered, disabled) {
		names = append(names, inventory.Names...)
	}
	admission := NewLandAdmissionPolicy(landqueue.AdmissionClient{Router: pinned, Scope: m.Scope})
	if stop != nil {
		admission.Resolver = landAdhocResolver{project: m.Scope.Project, dbPath: filepath.Join(m.Scope.Project, storepaths.DirName, storepaths.DaemonDBFileName), stop: stop}
	}
	coordinator.Identity.Storage = storageIdentity
	coordinator = landqueue.Coordinator{
		Git:      landqueue.GitClient{Router: pinned, CleanupRouter: cleanup},
		Verifier: landqueue.VerificationClient{Router: pinned, StatusRouter: status, Workflow: cfg.Process, Fallback: fallback, Gates: names},
		Identity: coordinator.Identity,
		Validate: func() error { return latch.check("land") },
		Ports: landqueue.Ports{
			Admit:         admission.Admit,
			AdmitAtTarget: admission.AdmitAtTarget,
			Settle:        landqueue.SettlementClient{Router: pinned}.Settle,
		},
	}
	ok = true
	return coordinator, func() error { unwatch(); return closeRuntime() }, nil
}

func landStorageBinding(router *plugin.ComponentRouter, reg *capability.Registry) (plugin.ComponentBinding, string, error) {
	const component = "storage"
	const name = wire.LandSettlementCapability
	b := router.Binding(component)
	if err := b.Validate(); err != nil {
		return b, "", fmt.Errorf("landing requires %s on the active %s owner: %w", name, component, err)
	}
	if b.Owner == "" || !router.HasComponentProvider(component) {
		return b, "", fmt.Errorf("landing requires an active %s owner serving %s", component, name)
	}
	// Ownership selected the route already. A declaration elsewhere cannot supply it.
	if !slices.ContainsFunc(b.Capabilities, func(decl plugin.CapabilityDecl) bool { return decl.Name == name }) ||
		!slices.ContainsFunc(reg.Contributions(), func(decl capability.Capability) bool {
			return decl.Name == name && decl.Source == b.Owner && decl.Component == component && decl.DiscoverySource == b.Source
		}) {
		return b, "", fmt.Errorf("active %s owner %q does not supply %s", component, b.Owner, name)
	}
	id, err := landInstallationIdentity(router.Manager(), b)
	if err != nil {
		return b, "", fmt.Errorf("identify %s owner %q for %s: %w", component, b.Owner, name, err)
	}
	return b, id, nil
}

func landBinding(router *plugin.ComponentRouter, reg *capability.Registry, root, component, name, expected string) (plugin.ComponentBinding, string, error) {
	b := router.Binding(component)
	if err := b.Validate(); err != nil {
		return b, "", err
	}
	if b.Owner != expected || !router.HasComponentProvider(component) ||
		(b.Source != plugin.SourceInstalled && b.Source != plugin.SourceUser && b.Source != plugin.SourceBundled) ||
		!TrustedDaemonOperatorSource(b.Source, b.Dir, b.TransportKind, root) {
		return b, "", fmt.Errorf("no trusted %s binding for %q", component, expected)
	}
	for _, decl := range reg.All() {
		if decl.Name == name && decl.Source == b.Owner && decl.Component == component && decl.DiscoverySource == b.Source {
			id, err := landInstallationIdentity(router.Manager(), b)
			return b, id, err
		}
	}
	return b, "", fmt.Errorf("active owner %q does not supply %s", expected, name)
}

func landInstallationIdentity(pm *plugin.PluginManager, b plugin.ComponentBinding) (string, error) {
	p, ok := pm.GetPlugin(b.Owner)
	if !ok {
		return "", errors.New("provider installation disappeared")
	}
	manifest := p.Discovered.Manifest
	digest := sha256.New()
	identity := []any{b.Dir, b.Source, manifest.Name, manifest.Version, manifest.Components.Get(b.Component)}
	if b.TransportKind == "http" {
		endpoint, err := plugin.SubstituteEnv(manifest.Endpoint)
		if err != nil {
			return "", err
		}
		identity = append(identity, b.TransportKind, endpoint)
		if err = json.NewEncoder(digest).Encode(identity); err != nil {
			return "", err
		}
		return fmt.Sprintf("%x", digest.Sum(nil)), nil
	}
	path, err := plugin.ResolveBinary(manifest.Binary, p.Discovered.Dir)
	if err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	if err = json.NewEncoder(digest).Encode(identity); err != nil {
		return "", err
	}
	if _, err = io.Copy(digest, file); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}
