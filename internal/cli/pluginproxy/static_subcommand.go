package pluginproxy

import "github.com/spf13/cobra"

// RegisterStaticSubcommand records a host-owned cobra subcommand that should be
// attached to the proxy-managed parent for parentToolName.
func RegisterStaticSubcommand(parentToolName string, sub *cobra.Command) {
	defaultRegistry.RegisterStaticSubcommand(parentToolName, sub)
}

func (r *proxyRegistry) RegisterStaticSubcommand(parentToolName string, sub *cobra.Command) {
	if parentToolName == "" || sub == nil || sub.Name() == "" {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	for _, existing := range r.staticByParent[parentToolName] {
		if existing == sub {
			return
		}
	}
	r.staticByParent[parentToolName] = append(r.staticByParent[parentToolName], sub)
}

// attachStaticSubcommandsLocked attaches registered static subcommands before
// plugin action planning runs, so same-name plugin actions are treated as
// ordinary host collisions. Caller must hold r.mu.
func (r *proxyRegistry) attachStaticSubcommandsLocked(parent *cobra.Command, parentToolName string) {
	for _, sub := range r.staticByParent[parentToolName] {
		if sub == nil || sub.Name() == "" {
			continue
		}
		if childWithName(parent, sub.Name()) != nil {
			continue
		}
		detachSubcommand(sub)
		parent.AddCommand(sub)
	}
}
