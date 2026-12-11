// Package pluginproxy registers Cobra wrappers for plugin-declared commands.
//
// The host bootstraps command shapes and registers the live catalog before
// Cobra resolves command paths. PersistentPreRunE may refresh routes again
// after resolution, so dispatch closures consult live routes and explicit
// blocked state before falling back to a captured bootstrap definition.
package pluginproxy

import (
	"fmt"
	"log/slog"
	"sort"
	"sync"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

type proxyRegistry struct {
	mu              sync.Mutex
	blockedByName   map[string]*app.BlockedTool
	dynamicByParent map[*cobra.Command]map[string]*cobra.Command
	staticByParent  map[string][]*cobra.Command
	toolByName      map[string]app.ActiveBundleTool
	toolByAction    map[string]map[string]registeredActionTool
	mergedByParent  map[*cobra.Command][]*cobra.Command
}

func newProxyRegistry() *proxyRegistry {
	return &proxyRegistry{
		blockedByName:   make(map[string]*app.BlockedTool),
		dynamicByParent: make(map[*cobra.Command]map[string]*cobra.Command),
		staticByParent:  make(map[string][]*cobra.Command),
		toolByName:      make(map[string]app.ActiveBundleTool),
		toolByAction:    make(map[string]map[string]registeredActionTool),
		mergedByParent:  make(map[*cobra.Command][]*cobra.Command),
	}
}

var defaultRegistry = newProxyRegistry()

type registeredActionTool struct {
	tool    app.ActiveBundleTool
	command *cobra.Command
}

// proxyRegistry holds the current ActiveBundleTool definition for each
// proxy-built bare tool name and action subcommand. command_builder.go reads
// from this registry at dispatch time so callers can register proxy
// commands at init() (before any plugin transport exists, so callers can
// pass Transport=nil), then call Register again from PersistentPreRunE
// once the plugin manager has wired transports. The second call updates
// the registry entry rather than rebuilding the cobra command, so the
// command tree built at init() time stays valid for cobra's pre-execute
// command-path resolution. See command_builder.go's dispatch closures.

// lookupTool returns the current ActiveBundleTool registered under name,
// preferring the most recently registered entry. Returns the zero value
// when no entry exists.
func lookupTool(name string) app.ActiveBundleTool {
	return defaultRegistry.lookupTool(name)
}

func (r *proxyRegistry) lookupTool(name string) app.ActiveBundleTool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.toolByName[name]
}

// hasLiveRoute reports whether any registered route currently carries a
// transport, that is, whether at least one plugin is running here. Host-shim
// tools register only action routes, so both route tables are consulted.
func hasLiveRoute() bool {
	return defaultRegistry.hasLiveRoute()
}

func (r *proxyRegistry) hasLiveRoute() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, bt := range r.toolByName {
		if bt.Transport != nil {
			return true
		}
	}
	for _, actions := range r.toolByAction {
		for _, route := range actions {
			if route.tool.Transport != nil {
				return true
			}
		}
	}
	return false
}

// liveOwner returns the registered route for name that carries a transport
// and a manifest identity: the bare tool route, or, for a host-shim tool that
// registers only action routes, one of its action routes.
func liveOwner(name string) (app.ActiveBundleTool, bool) {
	return defaultRegistry.liveOwner(name)
}

func (r *proxyRegistry) liveOwner(name string) (app.ActiveBundleTool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	live := func(bt app.ActiveBundleTool) bool { return bt.Transport != nil && bt.ServingIdentity.ID != "" }
	if bt := r.toolByName[name]; live(bt) {
		return bt, true
	}
	actions := r.toolByAction[name]
	keys := make([]string, 0, len(actions))
	for action := range actions {
		keys = append(keys, action)
	}
	sort.Strings(keys)
	for _, action := range keys {
		if bt := actions[action].tool; live(bt) {
			return bt, true
		}
	}
	return app.ActiveBundleTool{}, false
}

// lookupActionTool returns the current ActiveBundleTool registered for a
// tool/action pair, falling back to the bare tool route for compatibility
// with previously built single-plugin command trees.
func lookupActionTool(name, action string) app.ActiveBundleTool {
	return defaultRegistry.lookupActionTool(name, action)
}

func (r *proxyRegistry) lookupActionTool(name, action string) app.ActiveBundleTool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if actions := r.toolByAction[name]; actions != nil {
		if route, ok := actions[action]; ok {
			return route.tool
		}
	}
	return r.toolByName[name]
}

// liveActionTool resolves only registered, executable proxy actions. Guidance
// uses the exact route because the bare tool may own different actions.
func (r *proxyRegistry) liveActionTool(name, action string) (app.ActiveBundleTool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tool := r.toolByAction[name][action].tool
	return tool, tool.Transport != nil && r.blockedByName[name] == nil
}

// registerToolLocked records the live bare-tool route. Caller must hold r.mu.
func (r *proxyRegistry) registerToolLocked(bt app.ActiveBundleTool) {
	r.toolByName[bt.Name] = bt
}

// registerActionToolLocked records the live action route. Caller must hold r.mu.
func (r *proxyRegistry) registerActionToolLocked(bt app.ActiveBundleTool, action string, cmd *cobra.Command) {
	actions := r.toolByAction[bt.Name]
	if actions == nil {
		actions = make(map[string]registeredActionTool)
		r.toolByAction[bt.Name] = actions
	}
	actions[action] = registeredActionTool{tool: bt, command: cmd}
}

// unregisterActionToolLocked removes one action route. Caller must hold r.mu.
func (r *proxyRegistry) unregisterActionToolLocked(name, action string) {
	actions := r.toolByAction[name]
	if actions == nil {
		return
	}
	delete(actions, action)
	if len(actions) == 0 {
		delete(r.toolByAction, name)
	}
}

// unregisterActionCommandLocked removes routes that point at cmd. Caller must hold r.mu.
func (r *proxyRegistry) unregisterActionCommandLocked(name string, cmd *cobra.Command) {
	actions := r.toolByAction[name]
	for action, route := range actions {
		if route.command == cmd {
			delete(actions, action)
		}
	}
	if len(actions) == 0 {
		delete(r.toolByAction, name)
	}
}

// unregisterToolLocked removes all routes for name. Caller must hold r.mu.
func (r *proxyRegistry) unregisterToolLocked(name string) {
	delete(r.toolByName, name)
	delete(r.toolByAction, name)
}

// actionRoutesLocked copies the current action routes for name. Caller must hold r.mu.
func (r *proxyRegistry) actionRoutesLocked(name string) map[string]registeredActionTool {
	actions := r.toolByAction[name]
	if len(actions) == 0 {
		return nil
	}
	out := make(map[string]registeredActionTool, len(actions))
	for action, route := range actions {
		out[action] = route
	}
	return out
}

// Register adds runtime plugin commands to parent.
//
// When a top-level command with the same name as a plugin tool already exists
// (a "host shim"), the proxy merges its action subcommands into that existing
// parent instead of skipping the whole tool. Per-action collisions still skip
// the colliding action subcommand so static cobra commands keep ownership of
// their name.
func Register(parent *cobra.Command, sel []app.ActiveBundleTool) error {
	return defaultRegistry.Register(parent, sel)
}

func (r *proxyRegistry) Register(parent *cobra.Command, sel []app.ActiveBundleTool) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if parent == nil {
		return fmt.Errorf("parent command is required")
	}
	if len(sel) == 0 {
		return nil
	}

	registered := r.dynamicByParent[parent]
	if registered == nil {
		registered = make(map[string]*cobra.Command)
		r.dynamicByParent[parent] = registered
	}

	for _, group := range groupToolsByName(sel) {
		name := group[0].Name
		sort.SliceStable(group, func(i, j int) bool {
			return group[i].SourceRank > group[j].SourceRank
		})

		if conflict, topOwners := groupRankConflict(group); conflict {
			r.withdrawToolLocked(parent, name)
			logSameRankToolConflict(name, group[0].SourceRank, topOwners)
			continue
		}

		if group[0].Blocked != nil {
			r.blockToolLocked(parent, group[0])
			continue
		}
		if r.blockedByName[name] != nil {
			r.withdrawToolLocked(parent, name)
			delete(r.blockedByName, name)
		}

		droppedActions := make(map[string]int)
		if existing := registered[name]; existing != nil {
			// Refresh the winner's bare-name route so bare top-level commands
			// (e.g. `weft export`) and action fallback dispatch pick up the
			// wired transport on the second Register, then merge or refresh
			// every group member's action subcommands; bare members are no-ops
			// in mergeActionsLocked. Name-level same-rank conflicts were already
			// dropped by groupRankConflict above. Host shims keep ownership of
			// their bare name (the static parent owns the RunE), so — exactly
			// like the initial-registration path below — we do NOT claim
			// toolByName for them; only their merged action subcommands refresh.
			trackMerged := r.wasHostShimLocked(existing)
			if !trackMerged {
				next, current := group[0], r.toolByName[name]
				if sameOwner(current, next) && len(actionEnum(current.Schema)) == 0 &&
					len(actionEnum(next.Schema)) == 0 && !sameBareShape(current, next) {
					parent.RemoveCommand(existing)
					existing = buildToolParentCommand(next)
					parent.AddCommand(existing)
					registered[name] = existing
				}
				r.registerToolLocked(next)
			}
			r.attachStaticSubcommandsLocked(existing, name)
			for _, bt := range group {
				outcome := r.mergeActionsLocked(existing, bt, trackMerged, droppedActions)
				logMergeOutcome(bt, outcome)
			}
			continue
		}

		if existing := childWithName(parent, name); existing != nil {
			r.attachStaticSubcommandsLocked(existing, name)
			for _, bt := range group {
				outcome := r.mergeIntoExistingLocked(existing, bt, droppedActions)
				logMergeOutcome(bt, outcome)
			}
			// Record the existing parent in the dynamic-commands map so
			// Reset() can detach the actions we merged in (handled via
			// per-subcommand tracking — see resetMerged below).
			registered[name] = existing
			continue
		}

		bt := group[0]
		r.registerToolLocked(bt)
		cmd := buildToolParentCommand(bt)
		parent.AddCommand(cmd)
		registered[name] = cmd
		r.attachStaticSubcommandsLocked(cmd, name)
		if len(actionEnum(bt.Schema)) == 0 {
			r.registerBuiltActionRoutesLocked(cmd, bt)
		} else {
			outcome := r.mergeActionsLocked(cmd, bt, false, droppedActions)
			logMergeOutcome(bt, outcome)
		}
		for _, next := range group[1:] {
			outcome := r.mergeActionsLocked(cmd, next, false, droppedActions)
			logMergeOutcome(next, outcome)
		}
	}
	return nil
}

// groupRankConflict reports whether the highest-SourceRank cohort of the group
// contains entries from more than one distinct owner. The group is sorted by
// SourceRank DESC by the caller. Same-rank entries that are all the same owner
// are the legitimate two-phase re-registration case (init()+PersistentPreRunE)
// and are not a conflict. This mirrors app.pickActiveBundleToolRankWinner's
// drop-both-on-tie policy but is owner-aware so same-plugin refresh is allowed.
func groupRankConflict(group []app.ActiveBundleTool) (bool, []string) {
	if len(group) == 0 {
		return false, nil
	}
	winner := group[0]
	conflict := false
	topOwners := []string{winner.OwnerPlugin}
	for _, candidate := range group[1:] {
		if candidate.SourceRank != winner.SourceRank {
			break
		}
		topOwners = append(topOwners, candidate.OwnerPlugin)
		if !sameOwner(winner, candidate) {
			conflict = true
		}
	}
	return conflict, topOwners
}

func groupToolsByName(sel []app.ActiveBundleTool) [][]app.ActiveBundleTool {
	order := make([]string, 0, len(sel))
	groups := make(map[string][]app.ActiveBundleTool, len(sel))
	for _, bt := range sel {
		if bt.Name == "" {
			continue
		}
		if _, ok := groups[bt.Name]; !ok {
			order = append(order, bt.Name)
		}
		groups[bt.Name] = append(groups[bt.Name], bt)
	}
	out := make([][]app.ActiveBundleTool, 0, len(order))
	for _, name := range order {
		out = append(out, groups[name])
	}
	return out
}

// mergeIntoExistingLocked attaches the plugin tool's action subcommands to the
// existing host parent command. Per-action name collisions skip the
// colliding action so the host's static subcommand keeps ownership.
// Returns a mergeOutcome describing what happened. Caller must hold r.mu.
func (r *proxyRegistry) mergeIntoExistingLocked(existing *cobra.Command, bt app.ActiveBundleTool, droppedActions map[string]int) mergeOutcome {
	return r.mergeActionsLocked(existing, bt, true, droppedActions)
}

// mergeActionsLocked plans and applies action subcommand merges. Caller must hold r.mu.
func (r *proxyRegistry) mergeActionsLocked(existing *cobra.Command, bt app.ActiveBundleTool, trackMerged bool, droppedActions map[string]int) mergeOutcome {
	if trackMerged {
		r.ensureMergedParentLocked(existing)
	}
	actions := actionEnum(bt.Schema)
	if len(actions) == 0 {
		// Bare (no-action) tools cannot merge into an existing parent
		// without overwriting its RunE — skip rather than clobber. This is a
		// no-op by design, not an "all collided" condition.
		return mergeOutcome{bare: true}
	}
	built := buildToolCommand(bt)
	plan := resolveCommandPlan(bt, built.Commands(), childMapByName(existing), r.actionRoutesLocked(bt.Name), droppedActions)
	return r.applyCommandPlanLocked(existing, bt, plan, trackMerged, droppedActions)
}

// logMergeOutcome emits an accurate debug line for a zero-add merge. It
// differentiates the bare-tool skip and the registry-only refresh (normal on
// the second Register once transports are wired) from the genuine
// all-actions-collided case. A merge that added subcommands logs nothing.
func logMergeOutcome(bt app.ActiveBundleTool, outcome mergeOutcome) {
	if outcome.merged > 0 {
		return
	}
	switch {
	case outcome.bare:
		slog.Debug("bare plugin command skipped; existing parent already owns the name",
			"name", bt.Name,
			"owner_plugin", bt.OwnerPlugin)
	case outcome.refreshed > 0:
		slog.Debug("plugin command added no new actions; refreshed existing action routes",
			"name", bt.Name,
			"owner_plugin", bt.OwnerPlugin,
			"refreshed", outcome.refreshed)
	default:
		slog.Debug("plugin command merged no new actions; all collided with existing subcommands",
			"name", bt.Name,
			"owner_plugin", bt.OwnerPlugin)
	}
}

// mergeOutcome distinguishes the reasons a merge of one tool's action
// subcommands added zero new commands, so the caller can log an accurate
// message instead of always claiming "all collided with existing subcommands".
//
//   - bare: the tool declares no actions; it was intentionally skipped (a bare
//     tool cannot merge into a parent without clobbering its RunE).
//   - merged: number of action subcommands actually added or replaced.
//   - refreshed: number of existing action routes re-pointed at the live
//     transport (the normal second-Register refresh path) without adding a new
//     subcommand.
//
// merged==0 && refreshed==0 && !bare is the genuine "every action collided
// with an existing subcommand" case.
type mergeOutcome struct {
	bare      bool
	merged    int
	refreshed int
}

// applyCommandPlanLocked mutates Cobra and route state according to plan. Caller must hold r.mu.
func (r *proxyRegistry) applyCommandPlanLocked(existing *cobra.Command, bt app.ActiveBundleTool, plan []commandPlanDecision, trackMerged bool, droppedActions map[string]int) mergeOutcome {
	outcome := mergeOutcome{}
	merged := &outcome.merged
	for _, decision := range plan {
		switch decision.op {
		case skipOp:
			switch decision.skipReason {
			case skipDroppedConflict:
				slog.Debug("plugin action subcommand skipped; same-rank conflict already dropped higher-rank candidates",
					"tool", bt.Name,
					"action", decision.action,
					"owner_plugin", bt.OwnerPlugin)
			case skipHostCollision:
				slog.Debug("plugin action subcommand skipped; name collides with existing subcommand",
					"tool", bt.Name,
					"action", decision.action,
					"owner_plugin", bt.OwnerPlugin)
			case skipLowerRank:
				slog.Debug("plugin action subcommand skipped; lower-rank plugin action loses collision",
					"tool", bt.Name,
					"action", decision.action,
					"owner_plugin", bt.OwnerPlugin,
					"rank", bt.SourceRank,
					"winning_owner_plugin", decision.route.tool.OwnerPlugin,
					"winning_rank", decision.route.tool.SourceRank)
			}
		case addOp:
			detachSubcommand(decision.sub)
			existing.AddCommand(decision.sub)
			if trackMerged {
				r.trackMergedSubcommandLocked(existing, decision.sub)
			}
			r.registerActionToolLocked(bt, decision.action, decision.sub)
			*merged++
		case refreshRouteOp:
			r.registerActionToolLocked(bt, decision.action, decision.current)
			outcome.refreshed++
		case replaceOp:
			existing.RemoveCommand(decision.current)
			if trackMerged {
				r.untrackMergedSubcommandLocked(existing, decision.current)
			}
			detachSubcommand(decision.sub)
			existing.AddCommand(decision.sub)
			if trackMerged {
				r.trackMergedSubcommandLocked(existing, decision.sub)
			}
			r.registerActionToolLocked(bt, decision.action, decision.sub)
			*merged++
		case dropBothOp:
			existing.RemoveCommand(decision.current)
			if trackMerged {
				r.untrackMergedSubcommandLocked(existing, decision.current)
			}
			r.unregisterActionToolLocked(bt.Name, decision.action)
			droppedActions[decision.action] = bt.SourceRank
			logSameRankActionConflict(bt.Name, decision.action, bt.SourceRank, []string{decision.route.tool.OwnerPlugin, bt.OwnerPlugin})
		}
	}
	return outcome
}

func detachSubcommand(cmd *cobra.Command) {
	if parent := cmd.Parent(); parent != nil {
		parent.RemoveCommand(cmd)
	}
}

func logSameRankActionConflict(tool, action string, rank int, plugins []string) {
	slog.Error("MCP catalog dedup: same-rank tool-action conflict; both entries dropped",
		"tool", tool,
		"action", action,
		"rank", rank,
		"plugins", sortedUniqueOwners(plugins),
	)
}

func logSameRankToolConflict(tool string, rank int, plugins []string) {
	slog.Error("MCP catalog dedup: same-rank tool-name conflict; both entries dropped",
		"tool", tool,
		"rank", rank,
		"plugins", sortedUniqueOwners(plugins),
	)
}

// sortedUniqueOwners returns owners sorted and de-duplicated. A single plugin
// that supplies multiple same-name, same-rank entries would otherwise list its
// owner name more than once in the conflict log; collapsing the set keeps the
// emitted "plugins" list a faithful set of the distinct owners in conflict.
func sortedUniqueOwners(owners []string) []string {
	if len(owners) == 0 {
		return owners
	}
	seen := make(map[string]struct{}, len(owners))
	out := make([]string, 0, len(owners))
	for _, o := range owners {
		if _, dup := seen[o]; dup {
			continue
		}
		seen[o] = struct{}{}
		out = append(out, o)
	}
	sort.Strings(out)
	return out
}

// registerBuiltActionRoutesLocked records routes for command actions. Caller must hold r.mu.
func (r *proxyRegistry) registerBuiltActionRoutesLocked(cmd *cobra.Command, bt app.ActiveBundleTool) {
	for _, action := range actionEnum(bt.Schema) {
		if sub := childWithName(cmd, action); sub != nil {
			r.registerActionToolLocked(bt, action, sub)
		}
	}
}

// Reset removes plugin commands previously added to parent. For host shims
// the proxy merged subcommands into, Reset detaches only the proxy-added
// action subcommands and leaves the host parent + its static subcommands in
// place.
func Reset(parent *cobra.Command) {
	defaultRegistry.Reset(parent)
}

func (r *proxyRegistry) Reset(parent *cobra.Command) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if parent == nil {
		return
	}

	registered := r.dynamicByParent[parent]
	for name, cmd := range registered {
		delete(r.blockedByName, name)
		if cmd.Parent() == parent && !r.wasHostShimLocked(cmd) {
			parent.RemoveCommand(cmd)
			r.unregisterToolLocked(name)
		} else {
			r.resetMergedSubcommandsLocked(cmd)
		}
		delete(registered, name)
	}
	if len(registered) == 0 {
		delete(r.dynamicByParent, parent)
	}
}

// wasHostShimLocked reports whether cmd existed on parent before Register attached
// anything to it — i.e. the proxy merged into a pre-existing host shim
// rather than building a brand-new parent. The decision is keyed purely on the
// cmd pointer in mergedByParent; the parent is not consulted.
// Caller must hold r.mu.
func (r *proxyRegistry) wasHostShimLocked(cmd *cobra.Command) bool {
	_, ok := r.mergedByParent[cmd]
	return ok
}

// ensureMergedParentLocked starts tracking proxy subcommands on host. Caller must hold r.mu.
func (r *proxyRegistry) ensureMergedParentLocked(host *cobra.Command) {
	if _, tracked := r.mergedByParent[host]; !tracked {
		r.mergedByParent[host] = nil
	}
}

// trackMergedSubcommandLocked records one proxy-added host-shim subcommand. Caller must hold r.mu.
func (r *proxyRegistry) trackMergedSubcommandLocked(host, sub *cobra.Command) {
	r.mergedByParent[host] = append(r.mergedByParent[host], sub)
}

// untrackMergedSubcommandLocked removes one proxy-added host-shim subcommand. Caller must hold r.mu.
func (r *proxyRegistry) untrackMergedSubcommandLocked(host, sub *cobra.Command) {
	subs := r.mergedByParent[host]
	for i, existing := range subs {
		if existing == sub {
			r.mergedByParent[host] = append(subs[:i], subs[i+1:]...)
			return
		}
	}
}

// resetMergedSubcommandsLocked detaches the proxy-added action subcommands from a
// host shim parent. The host shim itself is left in place along with its
// own static subcommands.
// Caller must hold r.mu.
func (r *proxyRegistry) resetMergedSubcommandsLocked(host *cobra.Command) {
	subs := r.mergedByParent[host]
	for _, sub := range subs {
		r.unregisterActionCommandLocked(host.Name(), sub)
		host.RemoveCommand(sub)
	}
	delete(r.mergedByParent, host)
}

func childWithName(parent *cobra.Command, name string) *cobra.Command {
	return childNameIndex(parent)[name]
}

func childMapByName(parent *cobra.Command) map[string]*cobra.Command {
	return childNameIndex(parent)
}

func childNameIndex(parent *cobra.Command) map[string]*cobra.Command {
	out := make(map[string]*cobra.Command, len(parent.Commands()))
	for _, child := range parent.Commands() {
		if _, exists := out[child.Name()]; !exists {
			out[child.Name()] = child
		}
		for _, alias := range child.Aliases {
			if _, exists := out[alias]; !exists {
				out[alias] = child
			}
		}
	}
	return out
}
