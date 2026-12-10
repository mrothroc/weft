package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/mark3labs/mcp-go/server"
	"wefthq.dev/weft/internal/taskevents"
)

const taskEventNotificationMethod = "notifications/message"

type taskEventNotification struct {
	TaskID         string `json:"task_id"`
	Title          string `json:"title,omitempty"`
	Status         string `json:"status"`
	Summary        string `json:"summary,omitempty"`
	Duration       string `json:"duration,omitempty"`
	PatchAvailable bool   `json:"patch_available,omitempty"`
	PatchURI       string `json:"patch_uri,omitempty"`
	DiffStats      string `json:"diff_stats,omitempty"`
}

type taskNotificationBridge struct {
	server     *server.MCPServer
	subscriber taskevents.Subscriber
	notifier   *desktopNotifier

	mu       sync.Mutex
	sessions map[string]struct{}
	pending  []taskEventNotification
}

func newTaskNotificationBridge(s *server.MCPServer, subscriber taskevents.Subscriber, notifier *desktopNotifier) *taskNotificationBridge {
	if s == nil || subscriber == nil {
		return nil
	}
	return &taskNotificationBridge{
		server:     s,
		subscriber: subscriber,
		notifier:   notifier,
		sessions:   make(map[string]struct{}),
	}
}

func (b *taskNotificationBridge) run(ctx context.Context) {
	if b == nil {
		return
	}

	for {
		select {
		case <-ctx.Done():
			return
		case evt, ok := <-b.subscriber.Events():
			if !ok {
				return
			}
			notification, ok := taskNotificationFromEvent(evt)
			if !ok {
				continue
			}
			if err := b.notifyDesktop(ctx, notification); err != nil {
				slog.Debug("desktop notification failed", "task_id", notification.TaskID, "error", err)
			}
			b.dispatch(notification)
		}
	}
}

func (b *taskNotificationBridge) notifyDesktop(ctx context.Context, notification taskEventNotification) error {
	if b == nil || b.notifier == nil {
		return nil
	}
	return b.notifier.notify(ctx, notification)
}

func (b *taskNotificationBridge) handleSessionInitialized(session server.ClientSession) {
	if b == nil || session == nil || !session.Initialized() {
		return
	}

	b.mu.Lock()
	b.sessions[session.SessionID()] = struct{}{}
	pending := append([]taskEventNotification(nil), b.pending...)
	b.pending = nil
	b.mu.Unlock()

	b.flushPendingToSession(session.SessionID(), pending)
}

func (b *taskNotificationBridge) handleSessionUnregistered(sessionID string) {
	if b == nil || sessionID == "" {
		return
	}

	b.mu.Lock()
	delete(b.sessions, sessionID)
	b.mu.Unlock()
}

func (b *taskNotificationBridge) dispatch(notification taskEventNotification) {
	sessionIDs := b.sessionIDs()
	if len(sessionIDs) == 0 {
		b.requeue(notification)
		return
	}

	delivered := false
	for _, sessionID := range sessionIDs {
		if err := b.sendToSession(sessionID, notification); err == nil {
			delivered = true
		}
	}
	if !delivered {
		b.requeue(notification)
	}
}

func (b *taskNotificationBridge) sessionIDs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()

	ids := make([]string, 0, len(b.sessions))
	for sessionID := range b.sessions {
		ids = append(ids, sessionID)
	}
	return ids
}

func (b *taskNotificationBridge) requeue(notification taskEventNotification) {
	b.mu.Lock()
	b.pending = append(b.pending, notification)
	b.mu.Unlock()
}

func (b *taskNotificationBridge) requeueMany(notifications []taskEventNotification) {
	if len(notifications) == 0 {
		return
	}
	b.mu.Lock()
	b.pending = append(b.pending, notifications...)
	b.mu.Unlock()
}

func (b *taskNotificationBridge) flushPendingToSession(sessionID string, pending []taskEventNotification) {
	for i, notification := range pending {
		if err := b.sendToSession(sessionID, notification); err != nil {
			b.requeueMany(pending[i:])
			return
		}
	}
}

func (b *taskNotificationBridge) sendToSession(sessionID string, notification taskEventNotification) error {
	fields := map[string]any{
		"level":    taskNotificationLevel(notification.Status),
		"logger":   "weft",
		"data":     taskNotificationMessage(notification),
		"task_id":  notification.TaskID,
		"status":   notification.Status,
		"summary":  notification.Summary,
		"duration": notification.Duration,
	}
	if notification.PatchAvailable {
		fields["patch_available"] = true
	}
	if notification.PatchURI != "" {
		fields["patch_uri"] = notification.PatchURI
	}
	if notification.DiffStats != "" {
		fields["diff_stats"] = notification.DiffStats
	}
	return b.server.SendNotificationToSpecificClient(sessionID, taskEventNotificationMethod, fields)
}

func taskNotificationFromEvent(evt taskevents.Event) (taskEventNotification, bool) {
	if evt.TaskID == "" || !isTerminalTaskEvent(evt.Type) {
		return taskEventNotification{}, false
	}

	var payload struct {
		Title          string `json:"title,omitempty"`
		Status         string `json:"status,omitempty"`
		Summary        string `json:"summary,omitempty"`
		Duration       string `json:"duration,omitempty"`
		Reason         string `json:"reason,omitempty"`
		Output         string `json:"output,omitempty"`
		PatchAvailable bool   `json:"patch_available,omitempty"`
		PatchURI       string `json:"patch_uri,omitempty"`
		DiffStats      string `json:"diff_stats,omitempty"`
		PatchStat      string `json:"patch_stat,omitempty"`
	}
	if len(evt.Payload) > 0 {
		if err := json.Unmarshal(evt.Payload, &payload); err != nil {
			return taskEventNotification{}, false
		}
	}

	status := strings.TrimSpace(payload.Status)
	if status == "" {
		status = taskStatusFromEventType(evt.Type)
	}

	summary := strings.TrimSpace(payload.Summary)
	if summary == "" {
		switch {
		case strings.TrimSpace(payload.Reason) != "":
			summary = strings.TrimSpace(payload.Reason)
		case strings.TrimSpace(payload.Output) != "":
			summary = strings.TrimSpace(payload.Output)
		}
	}

	diffStats := strings.TrimSpace(payload.DiffStats)
	if diffStats == "" {
		diffStats = strings.TrimSpace(payload.PatchStat)
	}
	patchURI := strings.TrimSpace(payload.PatchURI)
	patchAvailable := payload.PatchAvailable || patchURI != "" || diffStats != ""

	return taskEventNotification{
		TaskID:         evt.TaskID,
		Title:          strings.TrimSpace(payload.Title),
		Status:         status,
		Summary:        summary,
		Duration:       strings.TrimSpace(payload.Duration),
		PatchAvailable: patchAvailable,
		PatchURI:       patchURI,
		DiffStats:      diffStats,
	}, true
}

func taskStatusFromEventType(eventType string) string {
	switch eventType {
	case taskevents.TaskEventCompleted:
		return "completed"
	case taskevents.TaskEventFailed:
		return "failed"
	case taskevents.TaskEventEscalated:
		return "escalated"
	default:
		return eventType
	}
}

func taskNotificationLevel(status string) string {
	switch status {
	case "failed":
		return "error"
	case "escalated":
		return "warning"
	default:
		return "info"
	}
}

func taskNotificationMessage(notification taskEventNotification) string {
	parts := []string{fmt.Sprintf("Task %s %s", notification.TaskID, notification.Status)}
	if notification.Duration != "" {
		parts[0] += fmt.Sprintf(" in %s", notification.Duration)
	}
	if notification.Summary != "" {
		parts = append(parts, notification.Summary)
	}
	if notification.PatchAvailable {
		parts = append(parts, "patch_available: true")
	}
	if notification.DiffStats != "" {
		parts = append(parts, fmt.Sprintf("diff_stats: %s", notification.DiffStats))
	}
	return strings.Join(parts, ": ")
}
