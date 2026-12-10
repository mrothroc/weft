package cli

import (
	"context"
	"errors"
	"os"
	"strconv"

	"github.com/spf13/cobra"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

// coreProcessHolds reads the core pool store's holds without creating or
// initializing daemon.db; see poolstore.ReadProcessHolds.
func coreProcessHolds(ctx context.Context, root string) ([]poolstore.ProcessHold, error) {
	if root == "" {
		return nil, nil
	}
	return poolstore.ReadProcessHolds(ctx, root)
}

func mergeCoreProcessHolds(result host.WorkerListResult, holds []poolstore.ProcessHold) host.WorkerListResult {
	indices := make(map[string]int, len(result.Workers))
	for i, item := range result.Workers {
		indices[item.WorkerID] = i
	}
	for _, hold := range holds {
		var state string
		switch {
		case hold.CapacityState == "held":
			state = "held_unknown"
		case hold.MaterialState == "held":
			state = "workspace_retained"
		default:
			continue
		}
		i, ok := indices[hold.WorkerID]
		if !ok {
			i = len(result.Workers)
			indices[hold.WorkerID] = i
			result.Workers = append(result.Workers, host.WorkerListItem{WorkerID: hold.WorkerID, Source: "local"})
		}
		item := &result.Workers[i]
		if item.ProcessDrainMode == "" {
			item.ProcessDrainMode = "hold_v1"
		}
		taskID := hold.TaskRef
		if taskID == "" {
			taskID = hold.RunID
		}
		item.ProcessDrains = append(item.ProcessDrains, public.WorkerProcessDrainStatus{
			Provider: "pool", TaskID: taskID, RunID: hold.RunID, ExecutionCorrelation: "unavailable",
			HoldID: hold.HoldID, HoldRevision: hold.Revision, LeaseID: hold.LeaseID, State: state,
			ObservedAt: hold.HeldAt, HeldAt: &hold.HeldAt, Drain: &hold.Drain,
		})
	}
	return result
}

// tryReleaseCoreProcessHold releases a hold the core store owns. The hold is
// found through the read-only listing first, so a hold ID the core store does
// not own never opens the store for writing and keeps routing to the plugin.
func tryReleaseCoreProcessHold(cmd *cobra.Command, root string, p public.WorkerReleaseHoldParams) (result public.WorkerReleaseHoldResult, found bool, err error) {
	ctx := cmd.Context()
	holds, err := coreProcessHolds(ctx, root)
	if err != nil {
		return result, false, err
	}
	for _, hold := range holds {
		found = found || hold.HoldID == p.HoldID
	}
	if !found {
		return result, false, nil
	}
	// The plugin path reads the same identity from its process credentials.
	uid := os.Geteuid()
	if uid < 0 {
		return result, true, processHoldOperatorRequired()
	}
	finish, err := maintenanceCommandScope(cmd, root, "process-hold-release")
	if err != nil {
		return result, true, err
	}
	defer finish()
	ctx = cmd.Context()
	if err := announceProcessHoldRelease(cmd, p.OperationID); err != nil {
		return result, true, err
	}
	store, err := poolstore.Open(ctx, root, nil)
	if err != nil {
		return result, true, err
	}
	result, err = store.ReleaseProcessHold(ctx, p, "uid:"+strconv.Itoa(uid), "local_os_project_owner")
	return result, true, errors.Join(err, store.Close())
}
