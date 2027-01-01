package dispatch

import (
	"context"
	"os"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// AdhocRecovery describes verified retained material or an incomplete inspection.
type AdhocRecovery struct {
	BindingID      string   `json:"binding_id,omitempty"`
	BindingScan    string   `json:"binding_scan,omitempty"`
	BindingCommand string   `json:"binding_recovery_command,omitempty"`
	Workspaces     []string `json:"retained_workspaces,omitempty"`
	WorkspaceScan  string   `json:"workspace_scan,omitempty"`
	NextStep       string   `json:"recovery_next_step"`
}

func retainedAdhocMaterial(ctx context.Context, authority *adhoclease.Store, layout runtimepath.Layout, inputs runtimepath.Inputs, grant adhoclease.Grant, binding *adhoclease.TaskBinding, workspacePossible bool) *AdhocRecovery {
	recovery := &AdhocRecovery{}
	var steps []string
	env := recoveryEnvironment(layout, inputs)
	list := workspaceListAdvice(layout, inputs, grant.SourceRoot)
	if binding != nil {
		row, err := authority.RetainedBinding(ctx, grant.SourceRoot, binding.ID)
		switch {
		case err != nil:
			recovery.BindingScan = "unavailable"
			steps = append(steps, "The binding inventory could not be read. "+list)
		case row != nil:
			steps = append(steps, recovery.bindingAdvice(row, env))
		}
	}
	if workspacePossible {
		entries, err := executor.InspectManagedWorktrees(ctx, layout.Workspaces(), grant.SourceRoot)
		if err != nil {
			recovery.WorkspaceScan = "unavailable"
		}
		for _, entry := range entries {
			if entry.Err != nil && recovery.WorkspaceScan == "" {
				recovery.WorkspaceScan = "incomplete"
			}
			if entry.Record == nil || entry.Record.RunID != grant.Run.RunID ||
				entry.Record.LeaseToken != grant.Run.Lease.Token || entry.Record.LeaseGeneration != grant.Run.Lease.Generation {
				continue
			}
			info, err := os.Lstat(entry.RootDir)
			if err == nil && info.IsDir() {
				recovery.Workspaces = append(recovery.Workspaces, entry.RootDir)
			} else if !os.IsNotExist(err) && recovery.WorkspaceScan == "" {
				recovery.WorkspaceScan = "incomplete"
			}
		}
		if recovery.hasWorkspace() {
			steps = append(steps, list)
		}
	}
	if len(steps) == 0 {
		return nil
	}
	recovery.NextStep = strings.Join(steps, " ")
	return recovery
}

func recoveryEnvironment(layout runtimepath.Layout, inputs runtimepath.Inputs) string {
	env := "WEFT_RUNTIME_DIR=" + shellWord(layout.Root) + " "
	if root, err := inputs.ExistingAuthorityRoot(); err == nil {
		env += "WEFT_ADHOC_AUTHORITY_ROOT=" + shellWord(root) + " "
	}
	return env
}

func workspaceListAdvice(layout runtimepath.Layout, inputs runtimepath.Inputs, source string) string {
	return "Run " + recoveryEnvironment(layout, inputs) + "weft workspace recovery-list --root " + shellWord(source) + "."
}

func (a *AdhocRecovery) hasWorkspace() bool {
	return a != nil && (len(a.Workspaces) != 0 || a.WorkspaceScan != "")
}

func (a *AdhocRecovery) bindingAdvice(row *adhoclease.BindingRecoveryEntry, env string) string {
	a.BindingID = row.ID
	command := append([]string(nil), row.Command...)
	for i, word := range command {
		command[i] = shellWord(word)
	}
	a.BindingCommand = env + strings.Join(command, " ")
	return "A task binding is retained. Run " + a.BindingCommand + " and replace the reason placeholder with your audit reason."
}
