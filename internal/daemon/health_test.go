package daemon

import (
	"encoding/json"
	"sync"
	"testing"
	"time"
)

func TestDaemonHealth_NewHealth(t *testing.T) {
	h := NewHealth()
	if h == nil {
		t.Fatal("NewHealth returned nil")
	}
	status := h.Status()
	if status.State != StateStarting {
		t.Errorf("initial state = %q, want %q", status.State, StateStarting)
	}
	if status.ActiveSessions != 0 {
		t.Errorf("initial active sessions = %d, want 0", status.ActiveSessions)
	}
	if status.FrontierSize != 0 {
		t.Errorf("initial frontier size = %d, want 0", status.FrontierSize)
	}
	if status.LastDispatchAt != nil {
		t.Error("initial last dispatch should be nil")
	}
	if status.StartedAt.IsZero() {
		t.Error("started_at should be set")
	}
}

func TestDaemonHealth_SetState(t *testing.T) {
	h := NewHealth()
	for _, s := range []State{StateRunning, StateStopping, StateStopped} {
		h.SetState(s)
		if got := h.Status().State; got != s {
			t.Errorf("after SetState(%q), got %q", s, got)
		}
	}
}

func TestDaemonHealth_SetActiveSessions(t *testing.T) {
	h := NewHealth()
	h.SetActiveSessions(5)
	if got := h.Status().ActiveSessions; got != 5 {
		t.Errorf("active sessions = %d, want 5", got)
	}
	h.SetActiveSessions(0)
	if got := h.Status().ActiveSessions; got != 0 {
		t.Errorf("active sessions = %d, want 0", got)
	}
}

func TestDaemonHealth_SetFrontierSize(t *testing.T) {
	h := NewHealth()
	h.SetFrontierSize(42)
	if got := h.Status().FrontierSize; got != 42 {
		t.Errorf("frontier size = %d, want 42", got)
	}
}

func TestDaemonHealth_RecordDispatch(t *testing.T) {
	h := NewHealth()
	before := time.Now()
	h.RecordDispatch()
	after := time.Now()

	ts := h.Status().LastDispatchAt
	if ts == nil {
		t.Fatal("last dispatch should not be nil after RecordDispatch")
	}
	if ts.Before(before) || ts.After(after) {
		t.Errorf("last dispatch %v not in [%v, %v]", *ts, before, after)
	}
}

func TestDaemonHealth_Uptime(t *testing.T) {
	h := NewHealth()
	status := h.Status()
	if status.Uptime == "" {
		t.Error("uptime should not be empty")
	}
}

func TestDaemonHealth_StatusJSON(t *testing.T) {
	h := NewHealth()
	h.SetState(StateRunning)
	h.SetActiveSessions(3)
	h.SetFrontierSize(10)
	h.RecordDispatch()

	status := h.Status()
	data, err := json.Marshal(status)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}

	var decoded HealthStatus
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}

	if decoded.State != StateRunning {
		t.Errorf("decoded state = %q, want %q", decoded.State, StateRunning)
	}
	if decoded.ActiveSessions != 3 {
		t.Errorf("decoded active sessions = %d, want 3", decoded.ActiveSessions)
	}
	if decoded.FrontierSize != 10 {
		t.Errorf("decoded frontier size = %d, want 10", decoded.FrontierSize)
	}
	if decoded.LastDispatchAt == nil {
		t.Error("decoded last dispatch should not be nil")
	}
}

func TestDaemonHealth_StatusJSON_OmitsZeroDispatch(t *testing.T) {
	h := NewHealth()
	status := h.Status()
	data, err := json.Marshal(status)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}

	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if _, ok := raw["last_dispatch_at"]; ok {
		t.Error("zero last_dispatch_at should be omitted from JSON")
	}
}

func TestDaemonHealth_ConcurrentAccess(t *testing.T) {
	h := NewHealth()
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(4)
		go func(n int) {
			defer wg.Done()
			h.SetActiveSessions(n)
		}(i)
		go func(n int) {
			defer wg.Done()
			h.SetFrontierSize(n)
		}(i)
		go func() {
			defer wg.Done()
			h.RecordDispatch()
		}()
		go func() {
			defer wg.Done()
			_ = h.Status()
		}()
	}
	wg.Wait()
	// No race detector failures = pass.
}
