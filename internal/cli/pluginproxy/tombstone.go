package pluginproxy

import (
	"sort"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

// withdrawToolLocked is shared with same-rank conflict handling. It removes
// executable routes, preserving pre-existing host parents and static children.
// The caller holds r.mu; explicit blocking is deliberately separate from deletion.
func (r *proxyRegistry) withdrawToolLocked(parent *cobra.Command, name string) {
	registered := r.dynamicByParent[parent]
	if existing := registered[name]; existing != nil {
		if r.wasHostShimLocked(existing) {
			r.resetMergedSubcommandsLocked(existing)
		} else if existing.Parent() == parent {
			parent.RemoveCommand(existing)
		}
		delete(registered, name)
	}
	r.unregisterToolLocked(name)
}

func refuseBlockedTool(cmd *cobra.Command, name string) error {
	defaultRegistry.mu.Lock()
	blocked := defaultRegistry.blockedByName[name]
	defaultRegistry.mu.Unlock()
	if blocked == nil {
		return nil
	}
	// A blocked fallback never served the call, so it has no serving identity.
	renderOODAError(cmd.ErrOrStderr(), app.PrecedenceInversionCode, blocked.Error(), map[string]any{"next_action": blocked.Remedy()}, plugin.ServingPluginIdentity{})
	return blocked
}

func refusalCommand(name, tool string, blocked *app.BlockedTool) *cobra.Command {
	return &cobra.Command{Use: name, Short: blocked.Error(), DisableFlagParsing: true, Args: cobra.ArbitraryArgs, SilenceUsage: true, SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error { return refuseBlockedTool(cmd, tool) }}
}

func (r *proxyRegistry) blockToolLocked(parent *cobra.Command, bt app.ActiveBundleTool) {
	// Retain previously advertised actions, including actions absent from the
	// surviving provider's schema, so stale invocations get a naming error.
	names := make(map[string]bool)
	for _, action := range actionEnum(bt.Schema) {
		names[action] = true
	}
	for action := range r.actionRoutesLocked(bt.Name) {
		names[action] = true
	}
	if r.blockedByName[bt.Name] != nil {
		if existing := r.dynamicByParent[parent][bt.Name]; existing != nil {
			for _, sub := range existing.Commands() {
				names[sub.Name()] = true
			}
		}
	}
	r.withdrawToolLocked(parent, bt.Name)
	r.blockedByName[bt.Name] = bt.Blocked
	host := childWithName(parent, bt.Name)
	trackMerged := host != nil
	if host == nil {
		host = refusalCommand(bt.Name, bt.Name, bt.Blocked)
		parent.AddCommand(host)
	} else {
		r.ensureMergedParentLocked(host)
	}
	r.attachStaticSubcommandsLocked(host, bt.Name)
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	for _, name := range ordered {
		if childWithName(host, name) != nil {
			continue
		}
		sub := refusalCommand(name, bt.Name, bt.Blocked)
		host.AddCommand(sub)
		if trackMerged {
			r.trackMergedSubcommandLocked(host, sub)
		}
	}
	r.dynamicByParent[parent][bt.Name] = host
}
