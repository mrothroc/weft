package pluginserver

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func taskRangePositionHandler(p *weftlocal.Plugin, root string) MethodHandler {
	return func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		request, err := daemonproto.DecodeTaskRangePositionParams(raw)
		if err != nil {
			return nil, err
		}
		var position daemonproto.TaskRangePosition
		err = storage.ReadTx(ctx, p.Store(), func(tx storage.Store) error {
			storeID, e := sqlite.AdhocStoreID(ctx, tx)
			if e != nil {
				return e
			}
			svc := newRootTaskService(tx, root).InTransaction(tx)
			position, e = svc.ReadTaskRangePosition(ctx, tx, request.TaskID, storeID)
			if e != nil {
				return e
			}
			_, e = taskRangeStart(root)(ctx, tx, position)
			if e != nil {
				return e
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return hostproto.MarshalResult(position, "task range position")
	}
}

func taskRangeStart(root string) func(context.Context, storage.Store, daemonproto.TaskRangePosition) (string, error) {
	return func(ctx context.Context, tx storage.Store, position daemonproto.TaskRangePosition) (string, error) {
		task, err := tx.GetTask(ctx, position.TaskID)
		if err != nil {
			return "", err
		}
		_, def, err := service.NewWorkflowProcessDefinitionLookup(tx, root).ResolvedProcessForTask(ctx, task)
		if err != nil {
			return "", err
		}
		mapping, decline := mapWorkflowStartState(def, position.Status, position.RecordedState)
		if decline != nil {
			return "", decline
		}
		return mapping.StartState, nil
	}
}
