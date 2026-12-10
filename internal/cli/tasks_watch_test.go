package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/taskevents"
)

type watchTestSubscriber struct {
	subscribed []string
	events     chan taskevents.Event
}

func newWatchTestSubscriber() *watchTestSubscriber {
	return &watchTestSubscriber{events: make(chan taskevents.Event, 8)}
}

func (s *watchTestSubscriber) Subscribe(taskID string) {
	s.subscribed = append(s.subscribed, taskID)
}

func (s *watchTestSubscriber) Events() <-chan taskevents.Event {
	return s.events
}

type closingWatchTestSubscriber struct {
	watchTestSubscriber
	closeCalls int
}

func (s *closingWatchTestSubscriber) Close() error {
	s.closeCalls++
	return nil
}

func TestTasksWatchClosesSubscriberOnStatusFactoryError(t *testing.T) {
	savedSubscriberFactory, savedStatusFactory := taskWatchSubscriberFactory, taskWatchStatusFactory
	t.Cleanup(func() {
		taskWatchSubscriberFactory = savedSubscriberFactory
		taskWatchStatusFactory = savedStatusFactory
	})

	subscriber := &closingWatchTestSubscriber{}
	taskWatchSubscriberFactory = func() (taskWatchSubscriber, error) {
		return subscriber, nil
	}
	wantErr := errors.New("status factory failed")
	taskWatchStatusFactory = func() (mcp.TaskStatusQuerier, error) {
		return nil, wantErr
	}

	cmd := newTasksWatchCommand()
	cmd.SetArgs([]string{"task-1"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	if err := cmd.ExecuteContext(t.Context()); !errors.Is(err, wantErr) {
		t.Fatalf("watch error = %v, want %v", err, wantErr)
	}
	if subscriber.closeCalls != 1 {
		t.Fatalf("subscriber Close called %d times, want 1", subscriber.closeCalls)
	}
}

type watchTestStatusQuerier struct {
	results []*mcp.TaskStatusResult
}

func (q *watchTestStatusQuerier) GetTaskStatus(context.Context, string) (*mcp.TaskStatusResult, error) {
	if len(q.results) == 0 {
		return nil, context.DeadlineExceeded
	}
	result := q.results[0]
	if len(q.results) > 1 {
		q.results = q.results[1:]
	}
	return result, nil
}

// orderRecordingStatusQuerier records whether the watched task had already
// been Subscribe()d at the moment GetTaskStatus is first called, so a test
// can assert subscription happens BEFORE the initial fetch.
type orderRecordingStatusQuerier struct {
	subscriber                 *watchTestSubscriber
	results                    []*mcp.TaskStatusResult
	firstFetch                 bool
	subscribedBeforeFirstFetch bool
}

func (q *orderRecordingStatusQuerier) GetTaskStatus(_ context.Context, taskID string) (*mcp.TaskStatusResult, error) {
	if !q.firstFetch {
		q.firstFetch = true
		for _, id := range q.subscriber.subscribed {
			if id == taskID {
				q.subscribedBeforeFirstFetch = true
				break
			}
		}
	}
	if len(q.results) == 0 {
		return nil, context.DeadlineExceeded
	}
	result := q.results[0]
	if len(q.results) > 1 {
		q.results = q.results[1:]
	}
	return result, nil
}

// TestTaskWatchFactoriesRouteThroughDaemonComponent proves the CLI task-watch
// clients are built on the neutral daemon-component invoke seam (cloud
// capability routing) rather than a direct remote HTTP client: the subscriber
// routes the `event_poll` method and the status querier routes `status`.
func TestTaskWatchFactoriesRouteThroughDaemonComponent(t *testing.T) {
	saved := taskWatchDaemonInvokeSource
	t.Cleanup(func() { taskWatchDaemonInvokeSource = saved })

	var gotMethods []string
	taskWatchDaemonInvokeSource = func() (mcp.DaemonInvoke, error) {
		return func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
			gotMethods = append(gotMethods, method)
			switch method {
			case "event_poll":
				return json.RawMessage(`{"events":[{"task_id":"task-1","type":"task.completed"}],"cursor":"c1"}`), nil
			case "status":
				return json.RawMessage(`{"task_id":"task-1","status":"completed"}`), nil
			default:
				return json.RawMessage(`{}`), nil
			}
		}, nil
	}

	sub, err := newTaskWatchSubscriber()
	if err != nil {
		t.Fatalf("newTaskWatchSubscriber: %v", err)
	}
	if closer, ok := sub.(interface{ Close() error }); ok {
		t.Cleanup(func() { _ = closer.Close() })
	}
	sub.Subscribe("task-1")
	select {
	case evt := <-sub.Events():
		if evt.TaskID != "task-1" {
			t.Fatalf("event TaskID = %q, want task-1", evt.TaskID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event_poll-routed lifecycle event")
	}

	querier, err := newTaskWatchStatusQuerier()
	if err != nil {
		t.Fatalf("newTaskWatchStatusQuerier: %v", err)
	}
	status, err := querier.GetTaskStatus(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("GetTaskStatus: %v", err)
	}
	if status.Status != "completed" {
		t.Fatalf("status = %q, want completed", status.Status)
	}

	var sawEventPoll, sawStatus bool
	for _, m := range gotMethods {
		switch m {
		case "event_poll":
			sawEventPoll = true
		case "status":
			sawStatus = true
		}
	}
	if !sawEventPoll {
		t.Errorf("subscriber did not route event_poll; methods=%v", gotMethods)
	}
	if !sawStatus {
		t.Errorf("status querier did not route status; methods=%v", gotMethods)
	}
}

// TestTaskWatchFactoriesFailClosedWithoutApp proves the unsupported/degraded
// path: with no application (local-only / not-initialized), both factories
// fail closed with explicit guidance before any subscribe, rather than
// constructing a direct remote client.
func TestTaskWatchFactoriesFailClosedWithoutApp(t *testing.T) {
	savedSource := taskWatchDaemonInvokeSource
	savedApp := cliApp
	t.Cleanup(func() {
		taskWatchDaemonInvokeSource = savedSource
		cliApp = savedApp
	})
	// Exercise the real precondition path (not the test seam).
	taskWatchDaemonInvokeSource = newTaskWatchDaemonInvoke
	cliApp = nil

	if _, err := newTaskWatchSubscriber(); err == nil {
		t.Fatal("expected subscriber error when application is not initialized")
	} else if !strings.Contains(err.Error(), "not initialized") {
		t.Fatalf("subscriber error = %v, want 'not initialized'", err)
	}
	if _, err := newTaskWatchStatusQuerier(); err == nil {
		t.Fatal("expected status querier error when application is not initialized")
	} else if !strings.Contains(err.Error(), "not initialized") {
		t.Fatalf("status querier error = %v, want 'not initialized'", err)
	}
}

func TestTasksWatch(t *testing.T) {
	t.Run("completed task exits zero and prints progress", func(t *testing.T) {
		progress := 42
		subscriber := newWatchTestSubscriber()
		querier := &watchTestStatusQuerier{
			results: []*mcp.TaskStatusResult{
				{TaskID: "task-123", Status: "queued"},
				{TaskID: "task-123", Status: "leased", ProgressPercentage: &progress, ProgressMessage: "running"},
				{TaskID: "task-123", Status: "completed", Output: "all checks passed"},
			},
		}
		var out bytes.Buffer

		done := make(chan error, 1)
		go func() {
			done <- runTaskWatch(context.Background(), taskWatchConfig{
				TaskID:        "task-123",
				Timeout:       2 * time.Second,
				Subscriber:    subscriber,
				StatusQuerier: querier,
				Out:           &out,
			})
		}()

		subscriber.events <- taskevents.Event{TaskID: "task-123", Type: taskevents.TaskEventQueued}
		subscriber.events <- taskevents.Event{TaskID: "task-123", Type: taskevents.TaskEventCompleted}

		if err := <-done; err != nil {
			t.Fatalf("runTaskWatch: %v", err)
		}
		if len(subscriber.subscribed) != 1 || subscriber.subscribed[0] != "task-123" {
			t.Fatalf("subscribed = %v, want [task-123]", subscriber.subscribed)
		}

		output := out.String()
		for _, want := range []string{
			"Task task-123 status: queued",
			"Task task-123 status: leased",
			"Progress: 42% - running",
			"Task task-123 completed: all checks passed",
		} {
			if !strings.Contains(output, want) {
				t.Fatalf("output missing %q:\n%s", want, output)
			}
		}
	})

	t.Run("subscribes before the initial status fetch", func(t *testing.T) {
		// Regression for the fetch-vs-subscribe race: if the task reaches a
		// terminal state in the window between the initial fetch and the
		// subscription, the terminal event is published before we listen and
		// watch hangs until timeout. Subscribing first closes the gap.
		subscriber := newWatchTestSubscriber()
		ordering := &orderRecordingStatusQuerier{
			subscriber: subscriber,
			results: []*mcp.TaskStatusResult{
				{TaskID: "task-order", Status: "queued"},
				{TaskID: "task-order", Status: "completed", Output: "done"},
			},
		}

		done := make(chan error, 1)
		go func() {
			done <- runTaskWatch(context.Background(), taskWatchConfig{
				TaskID:        "task-order",
				Timeout:       2 * time.Second,
				Subscriber:    subscriber,
				StatusQuerier: ordering,
				Out:           &bytes.Buffer{},
			})
		}()

		subscriber.events <- taskevents.Event{TaskID: "task-order", Type: taskevents.TaskEventCompleted}

		if err := <-done; err != nil {
			t.Fatalf("runTaskWatch: %v", err)
		}
		if !ordering.subscribedBeforeFirstFetch {
			t.Fatal("initial status fetch happened before Subscribe; the fetch-vs-subscribe race is still open")
		}
	})

	t.Run("terminal transition in the fetch/subscribe gap is not missed", func(t *testing.T) {
		// The initial fetch observes a NON-terminal status (the terminal
		// transition occurred just after the snapshot it read). The only way
		// the watcher learns the task finished is the subscribed event. With
		// Subscribe before the fetch, the terminal event lands on the channel
		// and the watcher exits cleanly instead of blocking until timeout.
		subscriber := newWatchTestSubscriber()
		querier := &watchTestStatusQuerier{
			results: []*mcp.TaskStatusResult{
				// Initial fetch: still running.
				{TaskID: "task-gap", Status: "leased"},
				// Refresh after the event: now terminal.
				{TaskID: "task-gap", Status: "completed", Output: "finished in the gap"},
			},
		}
		var out bytes.Buffer

		done := make(chan error, 1)
		go func() {
			done <- runTaskWatch(context.Background(), taskWatchConfig{
				TaskID:        "task-gap",
				Timeout:       2 * time.Second,
				Subscriber:    subscriber,
				StatusQuerier: querier,
				Out:           &out,
			})
		}()

		subscriber.events <- taskevents.Event{TaskID: "task-gap", Type: taskevents.TaskEventCompleted}

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("runTaskWatch: %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("runTaskWatch hung: terminal transition in the fetch/subscribe gap was missed")
		}
		if !strings.Contains(out.String(), "Task task-gap completed: finished in the gap") {
			t.Fatalf("output missing terminal completion:\n%s", out.String())
		}
	})

	t.Run("timeout exits non-zero", func(t *testing.T) {
		subscriber := newWatchTestSubscriber()
		querier := &watchTestStatusQuerier{
			results: []*mcp.TaskStatusResult{
				{TaskID: "task-timeout", Status: "queued"},
			},
		}
		var out bytes.Buffer

		err := runTaskWatch(context.Background(), taskWatchConfig{
			TaskID:        "task-timeout",
			Timeout:       20 * time.Millisecond,
			Subscriber:    subscriber,
			StatusQuerier: querier,
			Out:           &out,
		})
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if !strings.Contains(err.Error(), "timed out waiting for task task-timeout") {
			t.Fatalf("timeout error = %v", err)
		}
	})

	t.Run("failed task exits non-zero", func(t *testing.T) {
		subscriber := newWatchTestSubscriber()
		querier := &watchTestStatusQuerier{
			results: []*mcp.TaskStatusResult{
				{TaskID: "task-fail", Status: "queued"},
				{TaskID: "task-fail", Status: "failed", Reason: "worker crashed"},
			},
		}

		done := make(chan error, 1)
		go func() {
			done <- runTaskWatch(context.Background(), taskWatchConfig{
				TaskID:        "task-fail",
				Timeout:       time.Second,
				Subscriber:    subscriber,
				StatusQuerier: querier,
				Out:           &bytes.Buffer{},
			})
		}()

		subscriber.events <- taskevents.Event{TaskID: "task-fail", Type: taskevents.TaskEventFailed}

		err := <-done
		if err == nil {
			t.Fatal("expected failed task error")
		}
		if !strings.Contains(err.Error(), "task task-fail failed: worker crashed") {
			t.Fatalf("error = %v", err)
		}
	})
}

// TestTaskWatchRefusalNamesMissingCapability proves the local-provider refusal
// (AC2): the error names the daemon methods the active provider does not serve
// (`status`, `event_poll`), names that provider, and points at the local
// alternative (`weft tasks get`). It must NOT resurrect the retired "cloud
// mode" terminology. This drives the REAL precondition builder, not the test
// seam.
func TestTaskWatchRefusalNamesMissingCapability(t *testing.T) {
	err := taskWatchDaemonInvokeRefusal(false, "weft-local")
	if err == nil {
		t.Fatal("expected a refusal error when the local provider lacks storage:cloud")
	}
	msg := err.Error()
	for _, want := range []string{"status", "event_poll", "weft-local", "weft tasks get"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q missing %q", msg, want)
		}
	}
	if strings.Contains(msg, "cloud mode") {
		t.Errorf("refusal %q still contains retired 'cloud mode' wording", msg)
	}
}

// TestTaskWatchRefusalRendersNoneConfigured proves the documented contract of
// DaemonProviderName: an empty provider name is rendered "none configured",
// never an invented name.
func TestTaskWatchRefusalRendersNoneConfigured(t *testing.T) {
	err := taskWatchDaemonInvokeRefusal(false, "")
	if err == nil {
		t.Fatal("expected a refusal error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "none configured") {
		t.Errorf("refusal %q missing 'none configured'", msg)
	}
	if strings.Contains(msg, "cloud mode") {
		t.Errorf("refusal %q still contains retired 'cloud mode' wording", msg)
	}
}

// TestTaskWatchRefusalLocalProviderRealFunction drives the REAL precondition
// (newTaskWatchDaemonInvokeFor) with a local provider: a real capability
// registry WITHOUT storage:cloud and a real component router whose active daemon
// owner is named "weft-local". The refusal must name that provider and the
// missing methods, and it must come BEFORE any routing: the fixture server fails
// the test if a request reaches it.
func TestTaskWatchRefusalLocalProviderRealFunction(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("task watch routed %s to the daemon provider before refusing", r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	pm := plugin.NewPluginManager()
	if err := pm.Load([]plugin.DiscoveredPlugin{{
		Manifest: &plugin.Manifest{
			Name:      "weft-local",
			Version:   "1.0.0",
			Transport: "http",
			Endpoint:  server.URL,
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"daemon": {Enabled: true},
			}),
		},
		Dir:    t.TempDir(),
		Source: plugin.SourceProject,
	}}); err != nil {
		t.Fatalf("load plugin: %v", err)
	}
	if err := pm.Activate("weft-local", []string{"daemon"}); err != nil {
		t.Fatalf("activate plugin: %v", err)
	}
	host := fakeTaskWatchHost{caps: capability.New(), router: plugin.NewComponentRouter(pm)}

	invoke, err := newTaskWatchDaemonInvokeFor(host)
	if err == nil || invoke != nil {
		t.Fatalf("local provider: invoke=%v err=%v, want a refusal", invoke != nil, err)
	}
	msg := err.Error()
	for _, want := range []string{"(weft-local)", "`status`", "`event_poll`", "weft tasks get --task-id"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q missing %q", msg, want)
		}
	}
	if strings.Contains(msg, "cloud mode") {
		t.Errorf("refusal %q contains retired 'cloud mode' wording", msg)
	}
}

type fakeTaskWatchHost struct {
	caps   *capability.Registry
	router *plugin.ComponentRouter
}

func (h fakeTaskWatchHost) CapabilityRegistry() *capability.Registry       { return h.caps }
func (h fakeTaskWatchHost) DaemonComponentRouter() *plugin.ComponentRouter { return h.router }

// TestTasksWatchHelpStatesProviderScope proves AC1's second option: the help
// Long states that watch needs a daemon provider serving task status and
// lifecycle events, and names the local alternative.
func TestTasksWatchHelpStatesProviderScope(t *testing.T) {
	long := tasksWatchCmd.Long
	if long == "" {
		t.Fatal("tasksWatchCmd.Long is empty; the provider scope is undocumented")
	}
	for _, want := range []string{"event", "weft tasks get", "weft worker logs"} {
		if !strings.Contains(long, want) {
			t.Errorf("help Long missing %q:\n%s", want, long)
		}
	}
	if strings.Contains(long, "cloud mode") {
		t.Errorf("help Long contains retired 'cloud mode' wording:\n%s", long)
	}
}
