package cli

import (
	"errors"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/storepaths"
)

func selectedStoreRefusal(err error) *storepaths.ExpectedStoreRefusal {
	var refusal *storepaths.ExpectedStoreRefusal
	errors.As(err, &refusal)
	return refusal
}

func selectedStoreForRoot(root string) string {
	if explicitDBSelection() {
		return dbPath()
	}
	return storepaths.ForProjectStore("", root).ProjectDB()
}

// These operator commands resolve their daemon route in RunE and use the global
// invocation enrollment before Cobra can apply any flag effects.
func usesOwnDaemonRoute(cmd *cobra.Command) bool {
	if cmd == nil || cmd.Parent() == nil {
		return false
	}
	switch cmd.CommandPath() {
	case "weft worker release-hold", "weft workspace recovery-discard-held":
		return true
	}
	return false
}

// This preflight runs before the root command can create runtime or cache state.
// The individual loaders still check the selection when used independently.
func admitStandaloneCLIStore(cmd *cobra.Command, root, selected string) error {
	if root == "" || cmd == nil {
		return nil
	}
	component := ""
	switch cmd {
	case authStatusCmd, workspaceListCmd:
		component = "storage"
	default:
		switch cmd.CommandPath() {
		case "weft worker list":
			component = "daemon"
		}
	}
	if component == "" {
		return nil
	}
	_, err := plugin.PrepareSelectedStoreReadPolicy(root, selected, component, nil)
	if refusal := selectedStoreRefusal(err); refusal != nil && !refusal.Uninitialized {
		return refusal
	}
	// The normal command startup handles configuration failures and canonical
	// initialization guidance. Keep admission ahead of effects for alternate paths.
	return nil
}
