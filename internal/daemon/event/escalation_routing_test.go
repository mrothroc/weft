package event

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"wefthq.dev/weft/internal/executor"
)

// mockNotifier records escalation notifications for test assertions.
type mockNotifier struct {
	mu            sync.Mutex
	notifications []EscalationNotification
}

func (m *mockNotifier) NotifyEscalation(_ context.Context, n EscalationNotification) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notifications = append(m.notifications, n)
	return nil
}

func (m *mockNotifier) getNotifications() []EscalationNotification {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]EscalationNotification, len(m.notifications))
	copy(result, m.notifications)
	return result
}

// mockRouter tracks whether escalation routing was attempted.
type mockRouter struct {
	mu          sync.Mutex
	hasProvider bool
	requests    []*EscalationRouteRequest
}

func (m *mockRouter) HasEscalationProvider() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hasProvider
}

func (m *mockRouter) RouteEscalation(_ context.Context, req *EscalationRouteRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, req)
	return nil
}

func (m *mockRouter) getRequests() []*EscalationRouteRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]*EscalationRouteRequest, len(m.requests))
	copy(result, m.requests)
	return result
}

// TestEscalationRoutingMode3 verifies that in Mode 3, escalation events are
// routed through the notifier to the cloud (ComponentRouter → BFF → dashboard).
func TestEscalationRoutingMode3(t *testing.T) {
	tasks := &mockTaskUpdater{}
	sessions := &mockSessionTracker{}
	esc := &mockEscalationCreator{}
	notifier := &mockNotifier{}

	p := NewProcessor(tasks, sessions, esc)
	p.SetEscalationNotifier(notifier)

	processEvents(p, executor.EscalateEvent{
		TaskID:   "task-cloud-1",
		Question: "Which region for deployment?",
		Options:  []string{"us-east-1", "eu-west-1", "ap-south-1"},
	})

	// Verify escalation was created locally.
	escCalls := esc.getCalls()
	if len(escCalls) != 1 {
		t.Fatalf("expected 1 escalation creation call, got %d", len(escCalls))
	}
	if escCalls[0].args["taskID"] != "task-cloud-1" {
		t.Errorf("expected taskID task-cloud-1, got %v", escCalls[0].args["taskID"])
	}

	// Verify task was paused.
	taskCalls := tasks.getCalls()
	if len(taskCalls) != 1 {
		t.Fatalf("expected 1 task call, got %d", len(taskCalls))
	}
	if taskCalls[0].method != "PauseTask" {
		t.Errorf("expected PauseTask, got %s", taskCalls[0].method)
	}

	// Verify notification was sent (Mode 3 routing).
	notifications := notifier.getNotifications()
	if len(notifications) != 1 {
		t.Fatalf("expected 1 notification, got %d", len(notifications))
	}
	n := notifications[0]
	if n.TaskID != "task-cloud-1" {
		t.Errorf("notification task_id = %q, want %q", n.TaskID, "task-cloud-1")
	}
	if n.Question != "Which region for deployment?" {
		t.Errorf("notification question = %q, want %q", n.Question, "Which region for deployment?")
	}
	if len(n.Options) != 3 || n.Options[0] != "us-east-1" {
		t.Errorf("notification options = %v, want [us-east-1 eu-west-1 ap-south-1]", n.Options)
	}
	if n.EscalatedAt == "" {
		t.Error("notification escalated_at should not be empty")
	}
}

// TestEscalationRoutingMode3_CloudNotifier verifies the CloudEscalationNotifier
// routes through the EscalationRouter when a provider is available.
func TestEscalationRoutingMode3_CloudNotifier(t *testing.T) {
	router := &mockRouter{hasProvider: true}
	notifier := NewCloudEscalationNotifier(router)

	notification := EscalationNotification{
		TaskID:      "task-42",
		Question:    "Which API version?",
		Options:     []string{"v1", "v2"},
		EscalatedAt: "2026-03-08T13:00:00Z",
		EscalatedBy: "agent-alpha",
	}

	err := notifier.NotifyEscalation(context.Background(), notification)
	if err != nil {
		t.Fatalf("NotifyEscalation: %v", err)
	}

	reqs := router.getRequests()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 route request, got %d", len(reqs))
	}
	if reqs[0].Method != "notify" {
		t.Errorf("method = %q, want %q", reqs[0].Method, "notify")
	}

	// Verify payload contains the notification data.
	var decoded EscalationNotification
	if err := json.Unmarshal(reqs[0].Payload, &decoded); err != nil {
		t.Fatalf("unmarshaling payload: %v", err)
	}
	if decoded.TaskID != "task-42" {
		t.Errorf("payload task_id = %q, want %q", decoded.TaskID, "task-42")
	}
	if decoded.Question != "Which API version?" {
		t.Errorf("payload question = %q, want %q", decoded.Question, "Which API version?")
	}
}

// TestEscalationRoutingMode3_NoProvider verifies CloudEscalationNotifier
// silently returns nil when no escalation provider is active.
func TestEscalationRoutingMode3_NoProvider(t *testing.T) {
	router := &mockRouter{hasProvider: false}
	notifier := NewCloudEscalationNotifier(router)

	err := notifier.NotifyEscalation(context.Background(), EscalationNotification{
		TaskID:   "task-99",
		Question: "ignored?",
	})
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}

	reqs := router.getRequests()
	if len(reqs) != 0 {
		t.Fatalf("expected 0 route requests, got %d", len(reqs))
	}
}

// TestEscalationRoutingMode1 verifies that in Mode 1/2 (no notifier set),
// escalation events are stored locally and no notification is sent. The
// escalations are surfaced via MCP task queries.
func TestEscalationRoutingMode1(t *testing.T) {
	tasks := &mockTaskUpdater{}
	sessions := &mockSessionTracker{}
	esc := &mockEscalationCreator{}

	// Mode 1/2: no notifier set on processor.
	p := NewProcessor(tasks, sessions, esc)

	processEvents(p, executor.EscalateEvent{
		TaskID:   "task-local-1",
		Question: "Which pattern to use?",
		Options:  []string{"singleton", "factory"},
	})

	// Verify escalation was still created locally (for MCP surfacing).
	escCalls := esc.getCalls()
	if len(escCalls) != 1 {
		t.Fatalf("expected 1 escalation creation call, got %d", len(escCalls))
	}
	if escCalls[0].args["taskID"] != "task-local-1" {
		t.Errorf("expected taskID task-local-1, got %v", escCalls[0].args["taskID"])
	}
	if escCalls[0].args["question"] != "Which pattern to use?" {
		t.Errorf("expected question 'Which pattern to use?', got %v", escCalls[0].args["question"])
	}

	// Verify task was paused.
	taskCalls := tasks.getCalls()
	if len(taskCalls) != 1 {
		t.Fatalf("expected 1 task call, got %d", len(taskCalls))
	}
	if taskCalls[0].method != "PauseTask" {
		t.Errorf("expected PauseTask, got %s", taskCalls[0].method)
	}

	// No notification sent — processor.notifier is nil.
	// This is the key behavioral difference: Mode 1/2 stores locally only.
}

// TestEscalationRoutingMode1_LocalNotifier verifies the LocalEscalationNotifier
// is a no-op that always returns nil.
func TestEscalationRoutingMode1_LocalNotifier(t *testing.T) {
	notifier := &LocalEscalationNotifier{}
	err := notifier.NotifyEscalation(context.Background(), EscalationNotification{
		TaskID:   "task-local",
		Question: "anything",
	})
	if err != nil {
		t.Fatalf("LocalEscalationNotifier.NotifyEscalation should return nil, got %v", err)
	}
}

// TestEscalationRoutingMode3_MultipleEvents verifies that multiple escalation
// events each produce their own notification.
func TestEscalationRoutingMode3_MultipleEvents(t *testing.T) {
	tasks := &mockTaskUpdater{}
	sessions := &mockSessionTracker{}
	esc := &mockEscalationCreator{}
	notifier := &mockNotifier{}

	p := NewProcessor(tasks, sessions, esc)
	p.SetEscalationNotifier(notifier)

	processEvents(p,
		executor.EscalateEvent{
			TaskID:   "task-a",
			Question: "Question A?",
			Options:  []string{"a1", "a2"},
		},
		executor.EscalateEvent{
			TaskID:   "task-b",
			Question: "Question B?",
			Options:  []string{"b1"},
		},
	)

	// Both escalations created.
	escCalls := esc.getCalls()
	if len(escCalls) != 2 {
		t.Fatalf("expected 2 escalation calls, got %d", len(escCalls))
	}

	// Both notifications sent.
	notifications := notifier.getNotifications()
	if len(notifications) != 2 {
		t.Fatalf("expected 2 notifications, got %d", len(notifications))
	}
	if notifications[0].TaskID != "task-a" {
		t.Errorf("first notification task_id = %q, want %q", notifications[0].TaskID, "task-a")
	}
	if notifications[1].TaskID != "task-b" {
		t.Errorf("second notification task_id = %q, want %q", notifications[1].TaskID, "task-b")
	}
}
