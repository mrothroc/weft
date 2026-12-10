package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

func TestProtocolDispatchConstructors_NilRouter(t *testing.T) {
	if NewProtocolDispatchLifecycle(nil) != nil {
		t.Fatal("NewProtocolDispatchLifecycle(nil) returned non-nil")
	}
	if NewProtocolHydrator(nil) != nil {
		t.Fatal("NewProtocolHydrator(nil) returned non-nil")
	}
	if NewProtocolPrerequisitePolicy(nil) != nil {
		t.Fatal("NewProtocolPrerequisitePolicy(nil) returned non-nil")
	}
	if NewProtocolWorkSessionBeginner(nil) != nil {
		t.Fatal("NewProtocolWorkSessionBeginner(nil) returned non-nil")
	}
}

func TestProtocolRouteDaemonMapsProtocolError(t *testing.T) {
	router, _ := newProtocolTestRouter(t, "daemon", func(*plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		return nil, &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: "bad"}, nil
	})

	err := routeDaemon(t.Context(), router, daemon.MethodTaskGet, daemon.TaskGetParams{TaskID: "t1"}, &daemon.TaskGetResult{})
	if err == nil {
		t.Fatal("routeDaemon returned nil, want protocol error")
	}
	if !strings.Contains(err.Error(), "INVALID_PARAMS") || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("routeDaemon error = %q, want code and message", err.Error())
	}
}

func TestProtocolDispatchLifecycleMethodsRouteAndDecode(t *testing.T) {
	router, transport := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		switch req.Method {
		case daemon.MethodTaskGet:
			return marshalTestResult(t, daemon.TaskGetResult{
				Found: true,
				Task: &daemon.DispatchTaskWire{
					ID:          "task-1",
					Title:       "Task",
					Status:      "escalated",
					ContainerID: "project-1",
					ScopeID:     "release-1",
				},
			}), nil, nil
		case daemon.MethodTaskProjectProcessName:
			return marshalTestResult(t, daemon.TaskProjectProcessNameResult{ProcessName: "software-engineering"}), nil, nil
		case daemon.MethodTaskReopenForRedispatch, daemon.MethodTaskRestoreEscalated:
			return nil, nil, nil
		default:
			t.Fatalf("unexpected daemon method %q", req.Method)
			return nil, nil, nil
		}
	})

	lifecycle := NewProtocolDispatchLifecycle(router)
	task, err := lifecycle.Get(t.Context(), "task-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if task == nil || task.ID != "task-1" || task.Status != "escalated" || task.ProjectID != "project-1" || task.ReleaseID != "release-1" {
		t.Fatalf("Get task = %+v, want mapped dispatch task", task)
	}

	processName, err := lifecycle.ProjectProcessNameForTask(t.Context(), "task-1")
	if err != nil {
		t.Fatalf("ProjectProcessNameForTask: %v", err)
	}
	if processName != "software-engineering" {
		t.Fatalf("processName = %q", processName)
	}

	if err := lifecycle.ReopenForRedispatch(t.Context(), "task-1", "retry", "daemon:redispatch"); err != nil {
		t.Fatalf("ReopenForRedispatch: %v", err)
	}
	if err := lifecycle.RestoreEscalated(t.Context(), "task-1", "rollback"); err != nil {
		t.Fatalf("RestoreEscalated: %v", err)
	}

	if len(transport.seen) != 4 {
		t.Fatalf("route count = %d, want 4", len(transport.seen))
	}
	if got := transport.seen[0].Component; got != "daemon" {
		t.Fatalf("component = %q, want daemon", got)
	}
	var getParams daemon.TaskGetParams
	decodeTestParams(t, transport.seen[0], &getParams)
	if getParams.TaskID != "task-1" {
		t.Fatalf("TaskGetParams = %+v", getParams)
	}
	var projectParams daemon.TaskProjectProcessNameParams
	decodeTestParams(t, transport.seen[1], &projectParams)
	if projectParams.TaskID != "task-1" {
		t.Fatalf("TaskProjectProcessNameParams = %+v", projectParams)
	}
	var reopenParams daemon.TaskReopenForRedispatchParams
	decodeTestParams(t, transport.seen[2], &reopenParams)
	if reopenParams.TaskID != "task-1" || reopenParams.Reason != "retry" || reopenParams.Claimant != "daemon:redispatch" {
		t.Fatalf("TaskReopenForRedispatchParams = %+v", reopenParams)
	}
	var restoreParams daemon.TaskRestoreEscalatedParams
	decodeTestParams(t, transport.seen[3], &restoreParams)
	if restoreParams.TaskID != "task-1" || restoreParams.Reason != "rollback" {
		t.Fatalf("TaskRestoreEscalatedParams = %+v", restoreParams)
	}
}

func TestProtocolDispatchLifecycleGetNotFound(t *testing.T) {
	router, _ := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		if req.Method != daemon.MethodTaskGet {
			t.Fatalf("unexpected method %q", req.Method)
		}
		return marshalTestResult(t, daemon.TaskGetResult{Found: false}), nil, nil
	})

	task, err := NewProtocolDispatchLifecycle(router).Get(t.Context(), "missing")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if task != nil {
		t.Fatalf("Get missing = %+v, want nil", task)
	}
}

func TestProtocolDispatchLifecycleEscalatedStateCachesSuccess(t *testing.T) {
	calls := 0
	router, _ := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		if req.Method != daemon.MethodTaskDispatchConfig {
			t.Fatalf("unexpected method %q", req.Method)
		}
		calls++
		return marshalTestResult(t, daemon.TaskDispatchConfigResult{EscalatedState: "escalated"}), nil, nil
	})

	lifecycle := NewProtocolDispatchLifecycle(router)
	if got := lifecycle.EscalatedState(); got != "escalated" {
		t.Fatalf("EscalatedState = %q", got)
	}
	if got := lifecycle.EscalatedState(); got != "escalated" {
		t.Fatalf("cached EscalatedState = %q", got)
	}
	if calls != 1 {
		t.Fatalf("config calls = %d, want 1", calls)
	}
}

func TestProtocolHydratorRoutesAndRequiresTaskID(t *testing.T) {
	home := t.TempDir()
	for name, value := range map[string]string{"HOME": home, "USERPROFILE": home, "WEFT_HOME": filepath.Join(home, ".weft"), "WEFT_RUNTIME_DIR": filepath.Join(home, "runtime"), "WEFT_BUNDLED_PLUGIN_CACHE": filepath.Join(home, "cache")} {
		t.Setenv(name, value)
	}

	router, transport := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		if req.Method != daemon.MethodHydrateTask {
			t.Fatalf("unexpected method %q", req.Method)
		}
		return marshalTestResult(t, daemon.HydrateTaskResult{
			Quest: &executor.Quest{Task: executor.TaskIdentity{ID: "task-1", Title: "Task"}},
		}), nil, nil
	})

	hydrator := NewProtocolHydrator(router)
	if _, err := hydrator.Hydrate(t.Context(), map[string]any{}); err == nil {
		t.Fatal("Hydrate without task_id returned nil error")
	}
	quest, err := hydrator.Hydrate(t.Context(), map[string]any{"task_id": "task-1", "ignored": "value"})
	if err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	if quest == nil || quest.Task.ID != "task-1" {
		t.Fatalf("Quest = %+v", quest)
	}
	var params daemon.HydrateTaskParams
	decodeTestParams(t, transport.seen[0], &params)
	if params.TaskID != "task-1" {
		t.Fatalf("HydrateTaskParams = %+v", params)
	}
	for _, kind := range []string{"selected", "missing_quest", "wrong_key"} {
		t.Run("captured_"+kind, func(t *testing.T) {
			selected := &executor.Quest{Task: executor.TaskIdentity{ID: "task-1", Title: "selected inline title"}, Context: executor.ExecutionContext{Extra: map[string]any{"selected.marker": "preserved"}}}
			payload := daemon.HydratedWorkPayload{Schema: daemon.HydratedWorkPayloadSchema, TaskID: "task-1", Quest: selected}
			if kind == "missing_quest" {
				payload.Quest = nil
			}
			if kind == "wrong_key" {
				payload.Quest.Task.ID = "foreign-task"
			}
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			input := daemon.BuildHydrationContext(daemon.WorkItem{Key: "task-1", Kind: "fixture", Payload: raw})
			input["task_id"] = "task-1"
			before := len(transport.seen)
			got, err := hydrator.Hydrate(t.Context(), input)
			if kind != "selected" {
				if err == nil {
					t.Fatalf("invalid selected payload accepted: %+v", got)
				}
			} else if err != nil || got == nil || got.Task.ID != "task-1" || got.Task.Title != "selected inline title" || got.Context.Extra["selected.marker"] != "preserved" {
				t.Fatalf("captured input was replaced by hydrate_task: %+v %v", got, err)
			}
			if len(transport.seen) != before {
				t.Fatalf("selected input fell back to fresh hydration: calls=%d before=%d", len(transport.seen), before)
			}
		})
	}

	t.Run("captured_binding_refusal", func(t *testing.T) {
		refusal := &plugin.DaemonBindingsChangedError{Surface: "daemon", Reason: "owner changed"}
		checks := 0
		pinned := plugin.NewPinnedComponentRouter(router, nil, func(surface string) error {
			checks++
			if surface != "daemon.hydrate_task" {
				t.Fatalf("wrong binding surface %s", surface)
			}
			return refusal
		})
		payload := daemon.HydratedWorkPayload{Quest: &executor.Quest{Task: executor.TaskIdentity{ID: "task-1"}}}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		_, err = NewProtocolHydrator(pinned).Hydrate(t.Context(), map[string]any{"task_id": "task-1", "work_item_payload": json.RawMessage(raw)})
		if !plugin.IsDaemonRestartRequired(err) || checks != 1 {
			t.Fatalf("inline payload masked owner restart latch: checks=%d error=%v", checks, err)
		}
	})
	t.Run("captured_cancelled", func(t *testing.T) {
		payload := daemon.HydratedWorkPayload{Quest: &executor.Quest{Task: executor.TaskIdentity{ID: "task-1"}}}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = hydrator.Hydrate(ctx, map[string]any{"task_id": "task-1", "work_item_payload": json.RawMessage(raw)})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled protocol hydration succeeded: %v", err)
		}
	})

}

func TestProtocolPrerequisitePolicyRoutesAndMapsPrimers(t *testing.T) {
	router, transport := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		if req.Method != daemon.MethodPrerequisiteCheck {
			t.Fatalf("unexpected method %q", req.Method)
		}
		return marshalTestResult(t, daemon.PrerequisiteCheckResult{
			MayBegin: false,
			Reason:   "needs primer",
			RequiredPrimers: []daemon.PrimerRefWire{
				{Type: "design", State: "approved"},
			},
		}), nil, nil
	})

	policy := NewProtocolPrerequisitePolicy(router)
	result, err := policy(t.Context(), mcp.DispatchTask{ID: "task-1", Status: "stale"}, true)
	if err != nil {
		t.Fatalf("policy: %v", err)
	}
	if result.MayBegin || result.Reason != "needs primer" || len(result.RequiredPrimers) != 1 || result.RequiredPrimers[0].Type != "design" {
		t.Fatalf("PrerequisiteResult = %+v", result)
	}
	var params daemon.PrerequisiteCheckParams
	decodeTestParams(t, transport.seen[0], &params)
	if params.TaskID != "task-1" || !params.Force {
		t.Fatalf("PrerequisiteCheckParams = %+v", params)
	}
}

func TestProtocolWorkSessionBeginnerRoutesExtendedShape(t *testing.T) {
	router, transport := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		switch req.Method {
		case daemonproto.MethodWorkSessionBegin:
			return marshalTestResult(t, daemonproto.WorkSessionBeginResult{SessionID: "session-1"}), nil, nil
		case daemonproto.MethodWorkSessionEnd:
			return nil, nil, nil
		default:
			t.Fatalf("unexpected method %q", req.Method)
			return nil, nil, nil
		}
	})

	beginner := NewProtocolWorkSessionBeginner(router)
	session, err := beginner.BeginWorkSession(t.Context(), mcp.WorkSessionBegin{
		AgentID:         mcp.WorkSessionAgentEnqueue,
		TaskID:          "task-1",
		RepoRoot:        "/repo",
		ExecutionSource: mcp.WorkSessionSourceEnqueue,
		ReleaseID:       "release-1",
		Metadata:        map[string]string{"source": "test"},
	})
	if err != nil {
		t.Fatalf("BeginWorkSession: %v", err)
	}
	if session == nil || session.ID != "session-1" {
		t.Fatalf("session = %+v", session)
	}
	if err := beginner.EndWorkSession(t.Context(), "", mcp.WorkSessionStatusEnded); err != nil {
		t.Fatalf("EndWorkSession empty id: %v", err)
	}
	if err := beginner.EndWorkSession(t.Context(), "session-1", mcp.WorkSessionStatusEnded); err != nil {
		t.Fatalf("EndWorkSession: %v", err)
	}

	if len(transport.seen) != 2 {
		t.Fatalf("route count = %d, want 2", len(transport.seen))
	}
	var beginParams workSessionBeginWire
	decodeTestParams(t, transport.seen[0], &beginParams)
	if beginParams.TaskID != "task-1" ||
		beginParams.RepoRoot != "/repo" ||
		beginParams.AgentID != mcp.WorkSessionAgentEnqueue ||
		beginParams.ExecutionSource != mcp.WorkSessionSourceEnqueue ||
		beginParams.ReleaseID != "release-1" ||
		beginParams.ExecutorName != "" ||
		beginParams.Metadata["source"] != "test" {
		t.Fatalf("workSessionBeginWire = %+v", beginParams)
	}
	var endParams daemonproto.WorkSessionEndParams
	decodeTestParams(t, transport.seen[1], &endParams)
	if endParams.SessionID != "session-1" || endParams.Status != mcp.WorkSessionStatusEnded {
		t.Fatalf("daemonproto.WorkSessionEndParams = %+v", endParams)
	}
}

func TestProtocolWorkSessionBeginnerPreservesProvenance(t *testing.T) {
	for _, tt := range []struct {
		name, result string
		resumed      *bool
	}{
		{name: "Fresh", result: `{"session_id":"session-1","resumed":false}`, resumed: new(false)},
		{name: "AC3_ResumedSessionIsProtected", result: `{"session_id":"session-1","resumed":true}`, resumed: new(true)},
		{name: "AC3_UnknownSessionIsProtected", result: `{"session_id":"session-1"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			router, transport := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
				if req.Method != daemonproto.MethodWorkSessionBegin {
					t.Fatalf("unexpected session operation %q", req.Method)
				}
				return json.RawMessage(tt.result), nil, nil
			})
			session, err := NewProtocolWorkSessionBeginner(router).BeginWorkSession(t.Context(), mcp.WorkSessionBegin{
				AgentID: "manual-agent", TaskID: "task-1", RepoRoot: "/repo", ExecutionSource: "manual",
			})
			if err != nil || session == nil || session.ID != "session-1" {
				t.Fatalf("begin session = %+v, error = %v", session, err)
			}
			if !reflect.DeepEqual(session.Resumed, tt.resumed) {
				t.Fatalf("begin did not preserve resumed provenance from %s", tt.result)
			}
			if len(transport.seen) != 1 {
				t.Fatalf("route count = %d, want only one begin", len(transport.seen))
			}
		})
	}
}
