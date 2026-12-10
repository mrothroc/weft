package daemoncontract_test

import (
	"context"
	"encoding/json"
	"fmt"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func requireRunEntryEvidence(ctx context.Context, plugin *weftlocal.Plugin, taskID, releaseID string) error {
	history, err := plugin.Store().ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: taskID})
	if err != nil {
		return err
	}
	for _, row := range history {
		if row.ActionAudit == nil || row.ActionAudit.Event != "release_checked_work" || row.Reason != "dispatch run entry" {
			continue
		}
		check := row.ActionAudit.ReleaseCheck
		if check == nil || check.Outcome != "passed" || check.Status != "in_progress" || check.ReleaseID != releaseID {
			return fmt.Errorf("invalid dispatch release check: %+v", check)
		}
		return nil
	}
	return fmt.Errorf("task %s has no release-checked dispatch entry before engine invocation", taskID)
}

func dumpDispatchEvidence(ctx context.Context, p *weftlocal.Plugin, taskID string) string {
	rows, err := p.Store().ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: taskID})
	if err != nil {
		return err.Error()
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return err.Error()
	}
	return string(raw)
}
