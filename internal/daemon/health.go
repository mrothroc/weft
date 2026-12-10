package daemon

import (
	"fmt"
	"sync"
	"time"
)

// State represents the lifecycle state of the daemon.
type State string

const (
	StateStarting State = "starting"
	StateRunning  State = "running"
	StateStopping State = "stopping"
	StateStopped  State = "stopped"
)

// HealthStatus is a point-in-time snapshot of daemon health, suitable for
// JSON serialization and display in CLI status commands.
type HealthStatus struct {
	State          State      `json:"state"`
	ActiveSessions int        `json:"active_sessions"`
	FrontierSize   int        `json:"frontier_size"`
	LastDispatchAt *time.Time `json:"last_dispatch_at,omitempty"`
	StartedAt      time.Time  `json:"started_at"`
	Uptime         string     `json:"uptime"`
}

// Health tracks daemon runtime health with thread-safe accessors.
// It is updated by the daemon's dispatch loop and session manager,
// and read by CLI status commands or monitoring endpoints.
type Health struct {
	mu             sync.RWMutex
	state          State
	activeSessions int
	frontierSize   int
	lastDispatchAt time.Time
	startedAt      time.Time
}

// NewHealth creates a Health tracker with state set to StateStarting
// and the start time recorded as now.
func NewHealth() *Health {
	return &Health{
		state:     StateStarting,
		startedAt: time.Now(),
	}
}

// SetState updates the daemon lifecycle state.
func (h *Health) SetState(s State) {
	h.mu.Lock()
	h.state = s
	h.mu.Unlock()
}

// SetActiveSessions updates the count of currently active sessions.
func (h *Health) SetActiveSessions(n int) {
	h.mu.Lock()
	h.activeSessions = n
	h.mu.Unlock()
}

// SetFrontierSize updates the number of tasks in the dispatch frontier.
func (h *Health) SetFrontierSize(n int) {
	h.mu.Lock()
	h.frontierSize = n
	h.mu.Unlock()
}

// RecordDispatch records the current time as the last dispatch timestamp.
func (h *Health) RecordDispatch() {
	h.mu.Lock()
	h.lastDispatchAt = time.Now()
	h.mu.Unlock()
}

// Status returns a point-in-time snapshot of the daemon's health.
func (h *Health) Status() HealthStatus {
	h.mu.RLock()
	defer h.mu.RUnlock()
	status := HealthStatus{
		State:          h.state,
		ActiveSessions: h.activeSessions,
		FrontierSize:   h.frontierSize,
		StartedAt:      h.startedAt,
		Uptime:         formatDuration(time.Since(h.startedAt)),
	}
	if !h.lastDispatchAt.IsZero() {
		t := h.lastDispatchAt
		status.LastDispatchAt = &t
	}
	return status
}

// formatDuration produces a human-readable duration string like "2h15m3s".
func formatDuration(d time.Duration) string {
	d = d.Round(time.Second)
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh%dm%ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}
