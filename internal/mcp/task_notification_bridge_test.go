package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"wefthq.dev/weft/internal/taskevents"
)

type notificationTestTaskCreator struct{}

func (notificationTestTaskCreator) CreateTask(context.Context, string, string, string, string) (string, error) {
	return "task-123", nil
}

type notificationTestUploader struct{}

func (notificationTestUploader) Upload(context.Context, string, string) (*daemonproto.WorkspaceUploadResult, error) {
	return &daemonproto.WorkspaceUploadResult{
		ArtifactURI: "artifact://workspace.tar.gz",
		SHA256:      "sha-123",
	}, nil
}

type notificationTestSubscriber struct {
	events     chan taskevents.Event
	subscribed []string
}

func newNotificationTestSubscriber() *notificationTestSubscriber {
	return &notificationTestSubscriber{events: make(chan taskevents.Event, 8)}
}

func (s *notificationTestSubscriber) Subscribe(taskID string) {
	s.subscribed = append(s.subscribed, taskID)
}

func (s *notificationTestSubscriber) Events() <-chan taskevents.Event {
	return s.events
}

// notificationDeliveryBound bounds one in-process notification hop. Delivery
// is local (a loopback socket and buffered channels) and takes milliseconds on
// an idle host; a full gate at load 12-19 once took 2.11 s, which the former 2 s
// deadline turned into a failure. Only a dropped notification reaches this
// bound, and it fails there instead of hanging the package.
const notificationDeliveryBound = 30 * time.Second

func awaitNotification(t *testing.T, ch <-chan gomcp.JSONRPCNotification, what string) gomcp.JSONRPCNotification {
	t.Helper()
	select {
	case notification := <-ch:
		return notification
	case <-time.After(notificationDeliveryBound):
		t.Fatalf("no %s within %s", what, notificationDeliveryBound)
		return gomcp.JSONRPCNotification{}
	}
}

// observedSubscriber forwards a real subscriber's events and closes delivered
// when the first one arrives, the barrier between socket delivery and the bridge.
type observedSubscriber struct {
	taskevents.Subscriber
	events    chan taskevents.Event
	delivered chan struct{}
}

func observeSubscriber(t *testing.T, inner taskevents.Subscriber) *observedSubscriber {
	o := &observedSubscriber{Subscriber: inner, events: make(chan taskevents.Event, 8), delivered: make(chan struct{})}
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		first := true
		for {
			select {
			case <-stop:
				return
			case evt, ok := <-inner.Events():
				if !ok {
					close(o.events)
					return
				}
				if first {
					close(o.delivered)
					first = false
				}
				select {
				case o.events <- evt:
				case <-stop:
					return
				}
			}
		}
	}()
	return o
}

func (o *observedSubscriber) Events() <-chan taskevents.Event { return o.events }

type notificationTestSession struct {
	id          string
	initialized bool
	ch          chan gomcp.JSONRPCNotification
}

func newNotificationTestSession(id string) *notificationTestSession {
	return &notificationTestSession{
		id: id,
		ch: make(chan gomcp.JSONRPCNotification, 8),
	}
}

func (s *notificationTestSession) Initialize() { s.initialized = true }
func (s *notificationTestSession) Initialized() bool {
	return s.initialized
}
func (s *notificationTestSession) NotificationChannel() chan<- gomcp.JSONRPCNotification {
	return s.ch
}
func (s *notificationTestSession) SessionID() string { return s.id }

func TestMCPTaskNotification(t *testing.T) {
	t.Run("enqueue subscribes and completion notifies connected client", func(t *testing.T) {
		subscriber := newNotificationTestSubscriber()
		srv := server.NewMCPServer("weft", "test")
		bridge := newTaskNotificationBridge(srv, subscriber, nil)
		if bridge == nil {
			t.Fatal("expected notification bridge")
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go bridge.run(ctx)

		session := newNotificationTestSession("session-1")
		if err := srv.RegisterSession(context.Background(), session); err != nil {
			t.Fatalf("register session: %v", err)
		}
		session.Initialize()
		bridge.handleSessionInitialized(session)
		defer srv.UnregisterSession(context.Background(), session.SessionID())

		tool := NewDaemonToolWithDeps(nil, DaemonToolDeps{ProjectRoot: t.TempDir(),
			Enqueuer:          &captureEnqueuer{},
			LocalEnqueuer:     &captureEnqueuer{},
			EventSubscriber:   subscriber,
			TaskCreator:       notificationTestTaskCreator{},
			WorkspaceUploader: notificationTestUploader{},
		})

		req := gomcp.CallToolRequest{}
		req.Params.Arguments = map[string]any{
			"action":     "enqueue",
			"prompt":     "ship the fix",
			"target":     "cloud",
			"executor":   "test",
			"project_id": "project-1",
		}

		result, err := tool.Handle(context.Background(), req)
		if err != nil {
			t.Fatalf("enqueue error: %v", err)
		}
		if result == nil || result.IsError {
			t.Fatalf("enqueue failed: %#v", result)
		}
		if len(subscriber.subscribed) != 1 || subscriber.subscribed[0] != "task-123" {
			t.Fatalf("subscribed = %v, want [task-123]", subscriber.subscribed)
		}

		payload, err := json.Marshal(map[string]any{
			"status":          "completed",
			"summary":         "Implemented MCP task push notifications",
			"duration":        "2m15s",
			"patch_available": true,
			"patch_uri":       "gs://bucket/task-123/result.patch",
			"diff_stats":      "internal/mcp/task_notification_bridge.go | 6 ++++++",
		})
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}

		subscriber.events <- taskevents.Event{
			TaskID:  "task-123",
			Type:    taskevents.TaskEventCompleted,
			Payload: payload,
		}

		notification := awaitNotification(t, session.ch, "MCP notification")
		if notification.Method != taskEventNotificationMethod {
			t.Fatalf("method = %q, want %q", notification.Method, taskEventNotificationMethod)
		}
		if got := notification.Params.AdditionalFields["task_id"]; got != "task-123" {
			t.Fatalf("task_id = %v, want task-123", got)
		}
		if got := notification.Params.AdditionalFields["status"]; got != "completed" {
			t.Fatalf("status = %v, want completed", got)
		}
		if got := notification.Params.AdditionalFields["summary"]; got != "Implemented MCP task push notifications" {
			t.Fatalf("summary = %v", got)
		}
		if got := notification.Params.AdditionalFields["duration"]; got != "2m15s" {
			t.Fatalf("duration = %v, want 2m15s", got)
		}
		if got := notification.Params.AdditionalFields["patch_available"]; got != true {
			t.Fatalf("patch_available = %v, want true", got)
		}
		if got := notification.Params.AdditionalFields["patch_uri"]; got != "gs://bucket/task-123/result.patch" {
			t.Fatalf("patch_uri = %v", got)
		}
		if got := notification.Params.AdditionalFields["diff_stats"]; got != "internal/mcp/task_notification_bridge.go | 6 ++++++" {
			t.Fatalf("diff_stats = %v", got)
		}
		data, ok := notification.Params.AdditionalFields["data"].(string)
		if !ok {
			t.Fatalf("data = %T, want string", notification.Params.AdditionalFields["data"])
		}
		if !strings.Contains(data, "patch_available: true") {
			t.Fatalf("data should mention patch availability, got %q", data)
		}
		if !strings.Contains(data, "diff_stats: internal/mcp/task_notification_bridge.go | 6 ++++++") {
			t.Fatalf("data should mention diff stats, got %q", data)
		}
	})

	t.Run("reconnect flushes missed notification fetched with cursor catch-up", func(t *testing.T) {
		// The subscriber now routes through the daemon component (event_poll)
		// rather than a direct C2 HTTP client. The cursor catch-up that the old
		// HTTP path carried as a query param is carried in the event_poll
		// request params; the plugin owns the C2 endpoint, BFF auth, and tenant
		// scoping.
		var gotCursor string
		var gotTaskIDs []string
		subscriber := &ProtocolEventSubscriber{
			pollInterval: defaultEventPollInterval,
			subscribed:   map[string]struct{}{"task-456": {}},
			lastCursor:   "cursor-1",
			events:       make(chan taskevents.Event, 8),
			pollTrigger:  make(chan struct{}, 1),
			invoke: func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
				if method != daemonMethodEventPoll {
					t.Errorf("method = %q, want %q", method, daemonMethodEventPoll)
				}
				var p eventPollParams
				if err := json.Unmarshal(params, &p); err != nil {
					return nil, err
				}
				gotCursor = p.Cursor
				gotTaskIDs = p.TaskIDs
				return json.Marshal(map[string]any{
					"events": []map[string]any{
						{
							"task_id": "task-456",
							"type":    taskevents.TaskEventFailed,
							"payload": map[string]any{
								"status":   "failed",
								"summary":  "gate verification failed",
								"duration": "41s",
							},
						},
					},
					"cursor": "cursor-2",
				})
			},
		}

		srv := server.NewMCPServer("weft", "test")
		bridge := newTaskNotificationBridge(srv, subscriber, nil)
		if bridge == nil {
			t.Fatal("expected notification bridge")
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go bridge.run(ctx)

		if err := subscriber.pollOnce(context.Background()); err != nil {
			t.Fatalf("pollOnce: %v", err)
		}
		if gotCursor != "cursor-1" {
			t.Fatalf("event_poll cursor = %q, want %q", gotCursor, "cursor-1")
		}
		if len(gotTaskIDs) != 1 || gotTaskIDs[0] != "task-456" {
			t.Fatalf("event_poll task_ids = %v, want [task-456]", gotTaskIDs)
		}

		session := newNotificationTestSession("session-2")
		if err := srv.RegisterSession(context.Background(), session); err != nil {
			t.Fatalf("register session: %v", err)
		}
		session.Initialize()
		bridge.handleSessionInitialized(session)
		defer srv.UnregisterSession(context.Background(), session.SessionID())

		notification := awaitNotification(t, session.ch, "replayed notification")
		if got := notification.Params.AdditionalFields["task_id"]; got != "task-456" {
			t.Fatalf("task_id = %v, want task-456", got)
		}
		if got := notification.Params.AdditionalFields["status"]; got != "failed" {
			t.Fatalf("status = %v, want failed", got)
		}
		if got := notification.Params.AdditionalFields["summary"]; got != "gate verification failed" {
			t.Fatalf("summary = %v, want gate verification failed", got)
		}
		if got := notification.Params.AdditionalFields["duration"]; got != "41s" {
			t.Fatalf("duration = %v, want 41s", got)
		}
	})

	t.Run("failed reconnect flush preserves entire pending backlog", func(t *testing.T) {
		subscriber := newNotificationTestSubscriber()
		srv := server.NewMCPServer("weft", "test")
		bridge := newTaskNotificationBridge(srv, subscriber, nil)
		if bridge == nil {
			t.Fatal("expected notification bridge")
		}

		pending := []taskEventNotification{
			{TaskID: "task-1", Status: "completed", Summary: "first"},
			{TaskID: "task-2", Status: "failed", Summary: "second"},
		}
		bridge.requeueMany(pending)

		// Simulate a reconnect hook firing for a session that is already gone.
		ghost := newNotificationTestSession("ghost-session")
		ghost.Initialize()
		bridge.handleSessionInitialized(ghost)

		bridge.mu.Lock()
		if got := len(bridge.pending); got != len(pending) {
			bridge.mu.Unlock()
			t.Fatalf("pending len after failed flush = %d, want %d", got, len(pending))
		}
		bridge.mu.Unlock()

		session := newNotificationTestSession("session-3")
		if err := srv.RegisterSession(context.Background(), session); err != nil {
			t.Fatalf("register session: %v", err)
		}
		defer srv.UnregisterSession(context.Background(), session.SessionID())
		session.Initialize()
		bridge.handleSessionInitialized(session)

		for i, want := range pending {
			notification := awaitNotification(t, session.ch, fmt.Sprintf("notification %d", i))
			if got := notification.Params.AdditionalFields["task_id"]; got != want.TaskID {
				t.Fatalf("notification %d task_id = %v, want %q", i, got, want.TaskID)
			}
			if got := notification.Params.AdditionalFields["status"]; got != want.Status {
				t.Fatalf("notification %d status = %v, want %q", i, got, want.Status)
			}
			if got := notification.Params.AdditionalFields["summary"]; got != want.Summary {
				t.Fatalf("notification %d summary = %v, want %q", i, got, want.Summary)
			}
		}
	})

	t.Run("local task event publisher passively notifies active MCP session", func(t *testing.T) {
		root := t.TempDir()

		subscriber, err := taskevents.NewSocketSubscriber(root)
		if err != nil {
			if strings.Contains(err.Error(), "operation not permitted") {
				t.Skipf("listener creation blocked in sandbox: %v", err)
			}
			t.Fatalf("NewSocketSubscriber: %v", err)
		}
		defer func() { _ = subscriber.Close() }()

		observed := observeSubscriber(t, subscriber)
		srv := server.NewMCPServer("weft", "test")
		bridge := newTaskNotificationBridge(srv, observed, nil)
		if bridge == nil {
			t.Fatal("expected notification bridge")
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go bridge.run(ctx)

		session := newNotificationTestSession("session-local")
		if err := srv.RegisterSession(context.Background(), session); err != nil {
			t.Fatalf("register session: %v", err)
		}
		defer srv.UnregisterSession(context.Background(), session.SessionID())
		session.Initialize()
		bridge.handleSessionInitialized(session)

		tool := NewDaemonToolWithDeps(nil, DaemonToolDeps{ProjectRoot: t.TempDir(),
			Enqueuer:        &captureEnqueuer{},
			LocalEnqueuer:   &captureEnqueuer{},
			EventSubscriber: subscriber,
			TaskCreator:     notificationTestTaskCreator{},
		})

		req := gomcp.CallToolRequest{}
		req.Params.Arguments = map[string]any{
			"action":     "enqueue",
			"prompt":     "ship the fix",
			"executor":   "test",
			"project_id": "project-1",
		}

		result, err := tool.Handle(context.Background(), req)
		if err != nil {
			t.Fatalf("enqueue error: %v", err)
		}
		if result == nil || result.IsError {
			t.Fatalf("enqueue failed: %#v", result)
		}

		now := time.Now().UTC()
		payload, err := json.Marshal(map[string]any{
			"status":   "completed",
			"summary":  "Implemented local passive notifications",
			"duration": "3s",
		})
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}

		publisher := taskevents.NewSocketPublisher(root)
		if err := publisher.Publish(context.Background(), taskevents.Event{
			TaskID:    "task-123",
			Type:      taskevents.TaskEventCompleted,
			Timestamp: &now,
			Payload:   payload,
		}); err != nil {
			t.Fatalf("Publish: %v", err)
		}

		// Two observable hops: the socket subscriber handing the event over,
		// then the bridge forwarding it. A failure names the hop that stalled.
		select {
		case <-observed.delivered:
		case <-time.After(notificationDeliveryBound):
			t.Fatalf("socket subscriber did not deliver the published event within %s", notificationDeliveryBound)
		}
		notification := awaitNotification(t, session.ch, "passive MCP notification")
		if got := notification.Params.AdditionalFields["task_id"]; got != "task-123" {
			t.Fatalf("task_id = %v, want task-123", got)
		}
		if got := notification.Params.AdditionalFields["status"]; got != "completed" {
			t.Fatalf("status = %v, want completed", got)
		}
		if got := notification.Params.AdditionalFields["summary"]; got != "Implemented local passive notifications" {
			t.Fatalf("summary = %v", got)
		}
	})
}
