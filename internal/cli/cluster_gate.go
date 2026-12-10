package cli

// cluster_gate.go implements capability gating for top-level CLI command
// clusters (worker/scheduler and their subcommands). A cluster registers and
// is visible ONLY when the active daemon provider advertises the matching
// DECLARED capability (a manifest CapabilityDecl name) — never by runtime
// method-probing. This is the gating foundation the worker-lifecycle,
// scheduler-frontier, and tasks-dispatch sibling clusters attach into via
// RegisterCapabilityGatedCommand.
//
// The gate has two effects on an unadvertised command:
//   - visibility: cmd.Hidden = true removes it from --help / completion;
//   - invocation: its RunE is replaced with a guard that returns an error, so
//     a user who types the exact path still gets a clear rejection rather than
//     a silent no-op. Hidden alone does NOT block invocation — the RunE guard
//     is the authoritative block.
//
// The capability set is resolved from the active daemon provider's manifest via
// discovery (no subprocess spawn, no bundled-cache materialization), so gating
// applies uniformly to every invocation including bare `weft --help`, where the
// full App is not built.
//
// This file deliberately imports only capability + plugin (+ cobra) and NOT
// internal/app, keeping it clear of the daemon-worker import boundary lint and
// the composition root.

import (
	"fmt"
	"log/slog"
	"sort"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/plugin"
)

// gatedClusterAnnotation marks a command whose RunE has been wrapped by the
// capability gate. Its presence lets the gate be idempotent: a second pass
// never double-wraps, and re-gating with the capability now advertised restores
// the original handlers recorded in gatedOriginalHandlers.
const gatedClusterAnnotation = "weft/cluster-gate"

// gatedCommand pairs a cobra command with the daemon capability that must be
// advertised for it to register/appear. Sibling tasks register their clusters
// here in init(); applyClusterCapabilityGates consumes the list once per
// invocation.
type gatedCommand struct {
	cmd        *cobra.Command
	capability string
}

// capabilityGatedCommands is the registry of capability-gated commands. It is
// populated at init() time by RegisterCapabilityGatedCommand and consumed by
// applyClusterCapabilityGates.
var capabilityGatedCommands []gatedCommand

// gatedHandlers records a command's original invocation handlers so the gate
// can restore full pass-through (BOTH the modern RunE and the legacy Run) when
// the capability becomes advertised. Preserving Run too means a command wired
// with the legacy signature is not silently dropped by a gate/un-gate cycle.
type gatedHandlers struct {
	run  func(*cobra.Command, []string)
	runE func(*cobra.Command, []string) error
}

// gatedOriginalHandlers remembers each gated command's original handlers so the
// gate can restore pass-through when the capability becomes advertised
// (idempotence). Keyed by the command pointer.
var gatedOriginalHandlers = map[*cobra.Command]gatedHandlers{}

// RegisterCapabilityGatedCommand records that child must be gated on the given
// daemon capability name. Call from init(); applyClusterCapabilityGates applies
// the gate once the active provider's advertised set is known. This is the seam
// sibling tasks (worker start, scheduler start/status, tasks dispatch) attach
// their clusters into.
func RegisterCapabilityGatedCommand(child *cobra.Command, capabilityName string) {
	if child == nil || capabilityName == "" {
		return
	}
	capabilityGatedCommands = append(capabilityGatedCommands, gatedCommand{cmd: child, capability: capabilityName})
}

// applyClusterCapabilityGates gates every registered command against advertised,
// then prunes any parent left with no visible subcommands. advertised is the set
// of capability names the active daemon provider declares (see
// resolveDaemonClusterCapabilities). It runs once per invocation before cobra
// resolves the command path.
func applyClusterCapabilityGates(root *cobra.Command, advertised map[string]bool) {
	for _, gc := range capabilityGatedCommands {
		gateCommandOnCapability(gc.cmd, gc.capability, advertised)
	}
	if root != nil {
		pruneFullyGatedParents(root)
	}
}

// gateCommandOnCapability applies (or removes) the capability gate on child.
//
// When advertised[capabilityName] is false, child is hidden and its handlers are
// replaced with a guard that returns a clear "unavailable" error. When it is
// true, any prior gate is removed and the original handlers (both Run and RunE)
// restored. The operation is idempotent: repeated calls converge to the correct
// state without stacking wrappers, because the originals are recorded once under
// gatedOriginalHandlers / gatedClusterAnnotation.
//
// Each command is gated on exactly ONE capability (a 1:1 command↔capability
// contract). Registering the same command under two capabilities is unsupported
// — the last pass would decide its visibility — so callers must not do so.
func gateCommandOnCapability(child *cobra.Command, capabilityName string, advertised map[string]bool) {
	if child == nil || capabilityName == "" {
		return
	}

	if advertised[capabilityName] {
		// Capability present: ensure the command passes through. If a prior
		// pass gated it, restore the original handlers and clear the marker.
		if child.Annotations != nil && child.Annotations[gatedClusterAnnotation] != "" {
			if orig, ok := gatedOriginalHandlers[child]; ok {
				child.Run = orig.run
				child.RunE = orig.runE
				delete(gatedOriginalHandlers, child)
			}
			delete(child.Annotations, gatedClusterAnnotation)
			// Restore default (parent-inherited) help rendering.
			child.SetHelpFunc(nil)
		}
		child.Hidden = false
		return
	}

	// Capability absent: hide and block invocation.
	child.Hidden = true
	if child.Annotations != nil && child.Annotations[gatedClusterAnnotation] != "" {
		// Already gated; nothing to re-wrap. Refresh the capability annotation
		// in case the same command is gated on a different capability.
		child.Annotations[gatedClusterAnnotation] = capabilityName
		return
	}

	// Record the original handlers (either may be nil, e.g. a pure parent)
	// exactly once, then install the guard. cobra's legacy Run is cleared so
	// dispatch goes through the erroring RunE; both are restored on un-gate.
	gatedOriginalHandlers[child] = gatedHandlers{run: child.Run, runE: child.RunE}
	if child.Annotations == nil {
		child.Annotations = map[string]string{}
	}
	child.Annotations[gatedClusterAnnotation] = capabilityName

	guardCap := capabilityName
	guardName := child.Name()
	child.Run = nil
	child.RunE = func(cmd *cobra.Command, args []string) error {
		return fmt.Errorf("%s unavailable: active daemon provider does not advertise %s", guardName, guardCap)
	}
	// Override help so `weft <cluster> <cmd> --help` on a gated command does not
	// leak the full usage of a command the backend cannot serve. cobra renders
	// --help (and bare-command help) BEFORE RunE and even for Hidden commands,
	// so the RunE guard alone would not cover the help path.
	child.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s unavailable: active daemon provider does not advertise %s\n", guardName, guardCap)
	})
}

// pruneFullyGatedParents hides any parent command whose every subcommand is
// hidden and that is not independently runnable, and gives it an erroring RunE
// so a direct invocation of the bare parent (e.g. `weft worker` in OSS, where
// only operator subcommands exist and all are gated away) reports the cluster
// is unavailable rather than printing help for a cluster with nothing usable.
// A parent reappears automatically once a sibling registers a visible
// (advertised) subcommand under it.
//
// Scope: this operates on the DIRECT children of root (the top-level clusters
// and their subcommands), which matches weft's two-level command layout
// (`weft worker <sub>`, `weft scheduler <sub>`). Deeper nesting is not pruned;
// if a future cluster introduces a third level, extend this to recurse.
func pruneFullyGatedParents(root *cobra.Command) {
	for _, parent := range root.Commands() {
		children := parent.Commands()
		if len(children) == 0 {
			continue
		}
		// Only manage parents this capability gate actually touches: a parent is
		// a pruning candidate only if at least one of its children (or the
		// parent itself, from a prior pass) carries the gate annotation. This
		// prevents clobbering unrelated clusters whose subcommands happen to be
		// Hidden for other reasons.
		if !parentHasGatedChild(parent) && parent.Annotations[gatedClusterAnnotation] == "" {
			continue
		}
		// A parent that carries its own RunE is a runnable command in its own
		// right; leave its visibility to its own gate.
		if parent.Runnable() && parent.Annotations[gatedClusterAnnotation] == "" {
			continue
		}
		allHidden := true
		for _, c := range children {
			if c.IsAdditionalHelpTopicCommand() {
				continue
			}
			if !c.Hidden {
				allHidden = false
				break
			}
		}
		if !allHidden {
			// Some usable subcommand remains: ensure the parent is visible and
			// clear any prior "unavailable" guard we installed.
			if parent.Annotations != nil && parent.Annotations[gatedClusterAnnotation] != "" {
				if orig, ok := gatedOriginalHandlers[parent]; ok {
					parent.Run = orig.run
					parent.RunE = orig.runE
					delete(gatedOriginalHandlers, parent)
				}
				delete(parent.Annotations, gatedClusterAnnotation)
				parent.SetHelpFunc(nil)
			}
			parent.Hidden = false
			continue
		}
		// Every subcommand is hidden: hide the parent and block bare invocation.
		parent.Hidden = true
		if parent.Annotations != nil && parent.Annotations[gatedClusterAnnotation] != "" {
			continue
		}
		gatedOriginalHandlers[parent] = gatedHandlers{run: parent.Run, runE: parent.RunE}
		if parent.Annotations == nil {
			parent.Annotations = map[string]string{}
		}
		parent.Annotations[gatedClusterAnnotation] = "parent"
		name := parent.Name()
		parent.RunE = func(cmd *cobra.Command, args []string) error {
			return fmt.Errorf("%s unavailable: no %s subcommands available in this deployment", name, name)
		}
		parent.Run = nil
		parent.SetHelpFunc(func(cmd *cobra.Command, args []string) {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s unavailable: no %s subcommands available in this deployment\n", name, name)
		})
	}
}

// parentHasGatedChild reports whether any direct child of parent carries the
// capability-gate annotation (i.e. this gate hid it). Used to scope
// pruneFullyGatedParents to clusters the gate manages.
func parentHasGatedChild(parent *cobra.Command) bool {
	for _, c := range parent.Commands() {
		if c.Annotations != nil && c.Annotations[gatedClusterAnnotation] != "" {
			return true
		}
	}
	return false
}

// clusterGateDiscoverManifests is the discovery seam the resolver uses. It is a
// variable so tests can inject synthetic manifests (including a fake
// cloud-capability provider) without touching disk or the embedded FS. The
// default enumerates disk plugins plus the always-compiled-in embedded plugins,
// deliberately skipping bundled-cache materialization (a side effect we do not
// want on every `weft --help`); embedded weft-local mirrors the bundled
// manifest, so the daemon-component capabilities are always resolvable.
var clusterGateDiscoverManifests = discoverDaemonManifests

// discoverDaemonManifests returns the discovered plugins used for gating: disk
// plugins (project/user/installed) unioned with embedded plugins, without
// spawning subprocesses or materializing the bundled cache.
func discoverDaemonManifests(root string) []plugin.DiscoveredPlugin {
	var out []plugin.DiscoveredPlugin
	if disk, err := plugin.Discover(root); err == nil {
		out = append(out, disk...)
	}
	if embedded, err := plugin.DiscoverEmbedded(); err == nil {
		out = append(out, embedded...)
	}
	return out
}

// resolveDaemonClusterCapabilities returns the set of capability NAMES declared
// by the single highest-precedence daemon provider, mirroring the runtime
// component-ownership selection: plugins in disabled are skipped; only a plugin
// whose `daemon` component is enabled is a candidate; the winner is the highest
// plugin source rank with an alphabetical name tie-break. Gating keys off the
// capability name only (data-residency Trust governs the separate credential
// gate, not CLI visibility).
func resolveDaemonClusterCapabilities(root string, disabled map[string]struct{}) map[string]bool {
	discovered := clusterGateDiscoverManifests(root)

	var winner *plugin.DiscoveredPlugin
	winnerRank := -1
	for i := range discovered {
		dp := &discovered[i]
		if dp.Manifest == nil {
			continue
		}
		if _, skip := disabled[dp.Manifest.Name]; skip {
			continue
		}
		comp := dp.Manifest.Components.Get("daemon")
		if comp == nil || !comp.Enabled {
			continue
		}
		rank := plugin.PluginSourceRank(dp.Source)
		switch {
		case rank > winnerRank:
			winner, winnerRank = dp, rank
		case rank == winnerRank && winner != nil && dp.Manifest.Name < winner.Manifest.Name:
			// Deterministic tie-break so the resolved provider is stable
			// regardless of discovery iteration order.
			winner = dp
		}
	}

	out := map[string]bool{}
	if winner == nil {
		return out
	}
	comp := winner.Manifest.Components.Get("daemon")
	if comp == nil {
		return out
	}
	for _, decl := range comp.Capabilities {
		if decl.Name == "" {
			continue
		}
		out[decl.Name] = true
	}
	return out
}

// resolveDisabledPluginSet resolves the operator's plugin enablement policy
// through the single authority, plugin.ResolveDisabledSet. On failure it logs a
// warning naming the error and reports ok=false; callers fail closed by
// publishing no capabilities and withholding plugin-specific help.
func resolveDisabledPluginSet(root string) (map[string]struct{}, bool) {
	disabled, err := plugin.ResolveDisabledSet(root, nil)
	if err != nil {
		slog.Warn("plugin configuration could not be resolved; withholding plugin capabilities", "error", err, "project_root", root)
		return nil, false
	}
	return disabled, true
}

// clusterCapabilities resolves the active daemon provider's advertised
// capability set for the given project root. An unresolvable plugin
// configuration publishes nothing rather than treating every plugin as enabled.
func clusterCapabilities(root string) map[string]bool {
	disabled, ok := resolveDisabledPluginSet(root)
	if !ok {
		return map[string]bool{}
	}
	return resolveDaemonClusterCapabilities(root, disabled)
}

// sortedCapabilityNames is a small helper for deterministic diagnostics/tests.
func sortedCapabilityNames(set map[string]bool) []string {
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
