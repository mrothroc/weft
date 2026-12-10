package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/fixture"
	widgetexecutor "wefthq.dev/weft/internal/testutil/fixture/runtimeexecutor"
)

func nativePayloadCase(t *testing.T, kind string) {
	f := newNativeProducerFixture(t)
	widget := fixture.NewWidget("w-1", "Alpha", "green")
	const title = "selected payload title"
	var id string
	if strings.HasPrefix(kind, "widget") {
		// Install the widget key before the addition creates task history.
		id = f.create("tasks", map[string]any{"project_id": f.project, "name": title})
		f.write("UPDATE tasks SET id=? WHERE id=?", widget.ID, id)
		id = widget.ID
		raw, err := json.Marshal(map[string]any{
			"action": "update", "task_id": id, "release_id": f.release,
			"release_addition_approved_by": "fixture operator",
			"release_addition_reason":      "seed widget selection in active scheduler frontier",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.plugin.HandleRequest(t.Context(), "tasks", raw); err != nil {
			t.Fatal(err)
		}
		if f.count("SELECT count(*) FROM pragma_foreign_key_check") != 0 {
			t.Fatal("widget authority fixture has foreign-key violations")
		}
		f.deps.Hydration.Hydrator = widgetexecutor.NewHydrator()
	} else {
		id = f.task(title)
		f.workflow()
	}
	var once sync.Once
	var captured daemonproto.SchedulerWorkLease
	// This test provider projects a widget payload over the same native grant
	// authority. Only public WorkItem vocabulary changes; the exact acquisition,
	// occurrence and provider acceptance still cross the real native handlers.
	f.wire = func(ctx context.Context, m string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		data, e := next(ctx, m, raw)
		if e != nil || m != daemonproto.MethodSchedulerLease {
			return data, e
		}
		out, e := daemonproto.DecodeSchedulerLeaseResult(data)
		if e != nil || out.Grant == nil || out.GrantState != "ready" {
			return data, e
		}
		if strings.HasPrefix(kind, "widget") {
			out.Grant.Item.Kind = fixture.EntityKindWidget
			projected := widget
			if kind == "widget_wrong_key" {
				projected.ID = "unselected-widget"
			}
			out.Grant.Item.Payload, e = json.Marshal(projected)
			if e != nil {
				return nil, e
			}
		} else {
			var payload daemon.HydratedWorkPayload
			if e = json.Unmarshal(out.Grant.Item.Payload, &payload); e != nil || payload.Quest == nil {
				return nil, fmt.Errorf("native provider did not hydrate its selection: %w", e)
			}
			switch kind {
			case "missing_quest":
				payload.Quest = nil
			case "wrong_key":
				payload.Quest.Task.ID = "unselected-task"
			default:
				if payload.Quest.Context.Extra == nil {
					payload.Quest.Context.Extra = map[string]any{}
				}
				payload.Quest.Context.Extra["selected.marker"] = "retained"
			}
			out.Grant.Item.Payload, e = json.Marshal(payload)
			if e != nil {
				return nil, e
			}
			once.Do(func() { f.write("UPDATE tasks SET title='changed after selection' WHERE id=?", id) })
		}
		captured = *out.Grant
		return json.Marshal(out)
	}
	var calls atomic.Int32
	e := f.producer(1).Pass(t.Context())
	if kind == "missing_quest" || kind == "wrong_key" || kind == "widget_wrong_key" {
		if e == nil || f.count("SELECT count(*) FROM task_queue") != 0 || f.capacity() != 0 || f.count("SELECT count(*) FROM tasks WHERE id=? AND status='todo' AND claimed_by=''", id) != 1 {
			t.Fatalf("invalid selected payload executed or retained a known-unsent claim: error=%v queue=%d capacity=%d", e, f.count("SELECT count(*) FROM task_queue"), f.capacity())
		}
		return
	}
	if e != nil {
		t.Fatal(e)
	}
	b, lease, a := f.clockedLease(t, nil)
	if captured.Item.Key != id || lease.TaskID != id || lease.Workflow == nil && kind != "widget" {
		t.Fatalf("selection/workflow was lost: capture=%+v worker=%+v", captured.Item, lease)
	}
	engine := nativeEventRuntime(t, nativeEventExecutor(func(_ context.Context, root string, q *iexecutor.Quest) (<-chan iexecutor.Event, error) {
		n := calls.Add(1)
		if root != f.root || q.Task.ID != id {
			return nil, errors.New("payload/workspace identity changed")
		}
		if strings.HasPrefix(kind, "widget") {
			if q.Task.Title != "Alpha" || q.Context.Extra["widget.color"] != "green" || q.Context.Extra["widget.status"] != fixture.WidgetStatusPending {
				return nil, fmt.Errorf("neutral widget payload lost: %+v", q)
			}
		} else {
			if q.Task.Title != "selected payload title" || q.Context.Extra["selected.marker"] != "retained" {
				return nil, fmt.Errorf("selected payload was rehydrated from newer store data: title=%q context=%+v", q.Task.Title, q.Context.Extra)
			}
			if n == 1 && q.Revision != nil {
				return nil, errors.New("first attempt already has revision")
			}
			if n == 2 && (q.Revision == nil || q.Revision.Attempt != 1 || len(q.Revision.Findings) == 0 || !strings.Contains(q.Revision.PriorOutputSummary, "selected prior output")) {
				return nil, fmt.Errorf("selected payload lost revision/prior output: %+v", q.Revision)
			}
		}
		ch := make(chan iexecutor.Event, 1)
		ch <- iexecutor.CompleteEvent{TaskID: id, Evidence: []iexecutor.Evidence{{Type: iexecutor.EvidenceTypeOutput, Content: "selected prior output"}}}
		close(ch)
		return ch, nil
	}))
	var gates executor.GateRunnerIface
	if kind != "widget" {
		gates = &nativeRetryGate{}
	}
	_, done := f.runOnce(t, b, lease, a, engine, gates)
	out := nativeAwait(t, done)
	want := int32(2)
	if strings.HasPrefix(kind, "widget") {
		want = 1
	}
	if out.err != nil || !out.observation.Terminal.Confirmed || calls.Load() != want {
		t.Fatalf("selected payload did not complete on worker: calls=%d want=%d observation=%+v error=%v", calls.Load(), want, out.observation, out.err)
	}
	f.reconcile()
	if f.capacity() != 0 || f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND status='completed' AND run_attempt=1", id, lease.Run.RunID) != 1 || f.count("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_feedback'") != 1 {
		t.Fatal("selected domain-neutral spec did not settle its correlated worker run")
	}
}
