package pluginserver

import (
	"context"
	"encoding/json"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

func TestSchedulerProducer_ServiceExactCancel(t *testing.T) {
	f, deps, selected := schedulerServiceFixture(t, nil)
	s := dispatch.NewService(deps)
	prepared, err := s.PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	if _, err = prepared.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	cancel, ok := any(s).(interface {
		CancelSchedulerTask(context.Context, string) (bool, error)
	})
	if !ok {
		t.Fatal("Service has no exact durable scheduler cancellation use case")
	}
	handled, err := cancel.CancelSchedulerTask(t.Context(), selected.Grant.Item.Key)
	if err != nil || !handled {
		t.Fatalf("exact Service cancellation: handled=%v err=%v", handled, err)
	}
	f.assertLifecycle(t, selected.Grant.Item.Key, "cancelled", "")
}

func TestSchedulerProducer_DaemonActionExactCancel(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		name := "current"
		if replaced {
			name = "successor_wins"
		}
		t.Run(name, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "daemon action cancel")
			h := newSchedulerHostFixture(t, f)
			if err := h.producer(t).Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			legacyCalls := 0
			invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method == daemonproto.MethodSchedulerDispatchCancel && replaced {
					if _, err := f.store.DB().Exec("UPDATE dispatch_lifecycle_handles SET generation=generation+1 WHERE authority_kind='task_execution' AND task_id=?", task); err != nil {
						t.Fatal(err)
					}
				}
				if strings.Contains(method, "cancel") && method != daemonproto.MethodSchedulerDispatchCancel {
					legacyCalls++
				}
				return h.registry.HandleRequest(ctx, "daemon-action", "daemon", method, raw)
			}
			q := mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine"} })
			tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: h.root, Enqueuer: q, QueueAdmin: mcp.NewProtocolWorkerQuerier(invoke)})
			req := gomcp.CallToolRequest{}
			req.Params.Arguments = map[string]any{"action": "cancel", "task_id": task}
			result, err := tool.Handle(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError != replaced || legacyCalls != 0 {
				t.Fatalf("daemon action did not use exact identity: error=%v replaced=%v taskID_calls=%d content=%+v", result.IsError, replaced, legacyCalls, result.Content)
			}
			if replaced {
				f.assertLifecycle(t, task, "todo", "")
			} else {
				f.assertLifecycle(t, task, "cancelled", "")
			}
		})
	}
}
