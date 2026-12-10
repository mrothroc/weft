package service

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// SchedulerDispatchAdmissionPolicy reuses the ordinary prerequisite owner with
// a fresh transaction-backed lookup. Historical acceptance replay precedes this
// callback in the store and never reevaluates today's mutable release policy.
func SchedulerDispatchAdmissionPolicy(root string) storage.DispatchAdmissionPolicy {
	return func(ctx context.Context, store storage.Store, task *model.Task) error {
		policy := NewSDLCPrerequisitePolicy(WithPrerequisiteReleaseStore(store), WithPrerequisiteProcessDefinitions(NewWorkflowProcessDefinitionLookup(store, root)))
		result, err := policy.CheckPrerequisites(ctx, task, false)
		if err != nil {
			return err
		}
		if !result.MayBegin {
			return fmt.Errorf("scheduler prerequisites refused: %w", model.ErrForbidden)
		}
		return nil
	}
}
