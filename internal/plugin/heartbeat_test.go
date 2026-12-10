package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHeartbeat_DefaultInterval(t *testing.T) {
	sender := &countingSender{}
	hd := NewHeartbeatDispatcher(sender, "test-plugin", newHookRecorder(), HeartbeatConfig{
		Interval: 200 * time.Millisecond,
		Timeout:  50 * time.Millisecond,
	})
	t.Cleanup(hd.Stop)
	hd.Start()

	waitForCondition(t, 600*time.Millisecond, func() bool {
		return sender.count() >= 2
	}, "expected at least 2 heartbeat pings")
}

func TestHeartbeat_EnvOverrideInterval(t *testing.T) {
	t.Setenv("WEFT_HEARTBEAT_INTERVAL", "150ms")

	sender := &countingSender{}
	hd := NewHeartbeatDispatcher(sender, "test-plugin", newHookRecorder(), HeartbeatConfig{
		Timeout: 50 * time.Millisecond,
	})
	t.Cleanup(hd.Stop)
	hd.Start()

	waitForCondition(t, 500*time.Millisecond, func() bool {
		return sender.count() >= 2
	}, "expected env interval override to drive at least 2 pings")
}

func TestHeartbeat_SingleMissDoesNotFire(t *testing.T) {
	sender := &failingSender{delay: time.Second}
	hook := newHookRecorder()
	hd := NewHeartbeatDispatcher(sender, "wedged-plugin", hook, HeartbeatConfig{
		Interval:  200 * time.Millisecond,
		Timeout:   150 * time.Millisecond,
		MaxMisses: 3,
	})
	t.Cleanup(hd.Stop)
	hd.Start()

	waitForCondition(t, 700*time.Millisecond, func() bool {
		return sender.completedCount() >= 1
	}, "expected one timed-out heartbeat attempt")
	if hook.called() {
		t.Fatalf("hook fired after a single miss")
	}
}

func TestHeartbeat_MaxMissesFires(t *testing.T) {
	sender := &failingSender{delay: time.Second}
	hook := newHookRecorder()
	hd := NewHeartbeatDispatcher(sender, "wedged-plugin", hook, HeartbeatConfig{
		Interval:  100 * time.Millisecond,
		Timeout:   80 * time.Millisecond,
		MaxMisses: 2,
	})
	t.Cleanup(hd.Stop)
	hd.Start()

	waitForCondition(t, 780*time.Millisecond, hook.called, "expected unhealthy hook after max misses")
	if got := hook.calledWith(); got != "wedged-plugin" {
		t.Fatalf("hook plugin name = %q, want %q", got, "wedged-plugin")
	}
}

func TestHeartbeat_RecoveryResets(t *testing.T) {
	sender := &mixedSender{failFirst: 2}
	hook := newHookRecorder()
	hd := NewHeartbeatDispatcher(sender, "recovering-plugin", hook, HeartbeatConfig{
		Interval:  100 * time.Millisecond,
		Timeout:   80 * time.Millisecond,
		MaxMisses: 3,
	})
	t.Cleanup(hd.Stop)
	hd.Start()

	waitForCondition(t, 700*time.Millisecond, func() bool {
		return sender.count() >= 3 && heartbeatMisses(hd) == 0
	}, "expected success after two misses to reset consecutiveMisses")
	if hook.called() {
		t.Fatalf("hook fired before recovery")
	}
}

func TestHeartbeat_ObservabilityEvent(t *testing.T) {
	handler := &testLogHandler{}
	logger := slog.New(handler)

	successSender := &countingSender{}
	successHD := NewHeartbeatDispatcher(successSender, "success-plugin", newHookRecorder(), HeartbeatConfig{
		Interval: 20 * time.Millisecond,
		Timeout:  10 * time.Millisecond,
		Logger:   logger,
	})
	t.Cleanup(successHD.Stop)
	successHD.Start()

	waitForCondition(t, 500*time.Millisecond, func() bool {
		return handler.hasRecord(func(record slog.Record) bool {
			return strings.Contains(record.Message, "heartbeat") &&
				recordHasString(record, "plugin", "success-plugin") &&
				recordHasAttr(record, "latency_ms") &&
				recordHasBool(record, "missed", false) &&
				recordHasInt(record, "consecutive_miss_count", 0)
		})
	}, "expected successful heartbeat observability event")
	successHD.Stop()

	missSender := &failingSender{delay: time.Second}
	missHD := NewHeartbeatDispatcher(missSender, "miss-plugin", newHookRecorder(), HeartbeatConfig{
		Interval:  20 * time.Millisecond,
		Timeout:   10 * time.Millisecond,
		MaxMisses: 10,
		Logger:    logger,
	})
	t.Cleanup(missHD.Stop)
	missHD.Start()

	waitForCondition(t, 500*time.Millisecond, func() bool {
		return handler.hasRecord(func(record slog.Record) bool {
			return strings.Contains(record.Message, "heartbeat") &&
				recordHasString(record, "plugin", "miss-plugin") &&
				recordHasAttr(record, "latency_ms") &&
				recordHasBool(record, "missed", true)
		})
	}, "expected missed heartbeat observability event")
}

func TestHeartbeat_LatencyGauge(t *testing.T) {
	sender := &countingSender{}
	hd := NewHeartbeatDispatcher(sender, "test-plugin", newHookRecorder(), HeartbeatConfig{
		Interval: 10 * time.Millisecond,
		Timeout:  10 * time.Millisecond,
	})
	t.Cleanup(hd.Stop)
	hd.Start()

	waitForCondition(t, 700*time.Millisecond, func() bool {
		return len(hd.LatencySamples()) >= 10
	}, "expected at least 10 latency samples")

	samples := hd.LatencySamples()
	if len(samples) < 10 {
		t.Fatalf("LatencySamples returned %d samples, want at least 10", len(samples))
	}
	for i, sample := range samples {
		if sample < 0 {
			t.Fatalf("sample %d is negative: %s", i, sample)
		}
	}
}

func TestHeartbeat_IntervalBoundLow(t *testing.T) {
	t.Setenv("WEFT_HEARTBEAT_INTERVAL", "50ms")

	hd := NewHeartbeatDispatcher(&countingSender{}, "test-plugin", newHookRecorder(), HeartbeatConfig{})
	t.Cleanup(hd.Stop)
	if hd.cfg.Interval != 100*time.Millisecond {
		t.Fatalf("cfg.Interval = %s, want 100ms", hd.cfg.Interval)
	}
}

func TestHeartbeat_IntervalBoundHigh(t *testing.T) {
	t.Setenv("WEFT_HEARTBEAT_INTERVAL", "90s")

	hd := NewHeartbeatDispatcher(&countingSender{}, "test-plugin", newHookRecorder(), HeartbeatConfig{})
	t.Cleanup(hd.Stop)
	if hd.cfg.Interval != 60*time.Second {
		t.Fatalf("cfg.Interval = %s, want 60s", hd.cfg.Interval)
	}
}

func TestHeartbeat_IntervalInvalid(t *testing.T) {
	t.Setenv("WEFT_HEARTBEAT_INTERVAL", "not-a-duration")

	hd := NewHeartbeatDispatcher(&countingSender{}, "test-plugin", newHookRecorder(), HeartbeatConfig{
		Interval: 500 * time.Millisecond,
	})
	t.Cleanup(hd.Stop)
	if hd.cfg.Interval != 500*time.Millisecond {
		t.Fatalf("cfg.Interval = %s, want 500ms", hd.cfg.Interval)
	}
}

func TestHeartbeat_MaxMissesDefault(t *testing.T) {
	sender := &failingSender{delay: time.Second}
	hook := newHookRecorder()
	hd := NewHeartbeatDispatcher(sender, "default-misses-plugin", hook, HeartbeatConfig{
		Interval: 50 * time.Millisecond,
		Timeout:  30 * time.Millisecond,
	})
	t.Cleanup(hd.Stop)
	hd.Start()

	waitForCondition(t, time.Second, hook.called, "expected unhealthy hook with default max misses")
	if got := sender.completedCount(); got < 3 {
		t.Fatalf("completed misses = %d, want at least 3", got)
	}
}

func TestHeartbeat_MaxMissesOverride(t *testing.T) {
	t.Setenv("WEFT_HEARTBEAT_MAX_MISSES", "1")

	sender := &failingSender{delay: time.Second}
	hook := newHookRecorder()
	hd := NewHeartbeatDispatcher(sender, "override-misses-plugin", hook, HeartbeatConfig{
		Interval: 50 * time.Millisecond,
		Timeout:  30 * time.Millisecond,
	})
	t.Cleanup(hd.Stop)
	hd.Start()

	waitForCondition(t, 500*time.Millisecond, hook.called, "expected unhealthy hook after one miss")
	if got := sender.completedCount(); got < 1 {
		t.Fatalf("completed misses = %d, want at least 1", got)
	}
}

func TestHeartbeat_MaxMissesMinimum(t *testing.T) {
	t.Setenv("WEFT_HEARTBEAT_MAX_MISSES", "0")

	hd := NewHeartbeatDispatcher(&countingSender{}, "test-plugin", newHookRecorder(), HeartbeatConfig{})
	t.Cleanup(hd.Stop)
	if hd.cfg.MaxMisses != 1 {
		t.Fatalf("cfg.MaxMisses = %d, want 1", hd.cfg.MaxMisses)
	}
}

type countingSender struct {
	calls atomic.Int32
}

func (s *countingSender) Send(_ context.Context, req *Request) (*Response, error) {
	s.calls.Add(1)
	result, _ := json.Marshal(map[string]string{"timestamp": time.Now().UTC().Format(time.RFC3339Nano)})
	return &Response{Type: TypeResponse, Result: result, RequestID: req.RequestID}, nil
}

func (s *countingSender) count() int32 {
	return s.calls.Load()
}

type failingSender struct {
	delay     time.Duration
	err       error
	calls     atomic.Int32
	completed atomic.Int32
}

func (s *failingSender) Send(ctx context.Context, _ *Request) (*Response, error) {
	s.calls.Add(1)
	defer s.completed.Add(1)

	delay := s.delay
	if delay == 0 {
		delay = time.Second
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(delay):
		if s.err != nil {
			return nil, s.err
		}
		return nil, errors.New("simulated timeout")
	}
}

func (s *failingSender) completedCount() int32 {
	return s.completed.Load()
}

type mixedSender struct {
	failFirst int32
	calls     atomic.Int32
}

func (s *mixedSender) Send(_ context.Context, req *Request) (*Response, error) {
	call := s.calls.Add(1)
	if call <= s.failFirst {
		return nil, errors.New("simulated miss")
	}
	result, _ := json.Marshal(map[string]string{"timestamp": time.Now().UTC().Format(time.RFC3339Nano)})
	return &Response{Type: TypeResponse, Result: result, RequestID: req.RequestID}, nil
}

func (s *mixedSender) count() int32 {
	return s.calls.Load()
}

type hookRecorder struct {
	mu    sync.Mutex
	calls int
	name  string
}

func newHookRecorder() *hookRecorder {
	return &hookRecorder{}
}

func (h *hookRecorder) OnPluginUnhealthy(pluginName string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	h.name = pluginName
}

func (h *hookRecorder) called() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls > 0
}

func (h *hookRecorder) calledWith() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.name
}

type testLogHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *testLogHandler) Enabled(context.Context, slog.Level) bool {
	return true
}

func (h *testLogHandler) Handle(_ context.Context, record slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, record.Clone())
	return nil
}

func (h *testLogHandler) WithAttrs([]slog.Attr) slog.Handler {
	return h
}

func (h *testLogHandler) WithGroup(string) slog.Handler {
	return h
}

func (h *testLogHandler) hasRecord(match func(slog.Record) bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, record := range h.records {
		if match(record) {
			return true
		}
	}
	return false
}

func waitForCondition(t *testing.T, timeout time.Duration, condition func() bool, message string) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()

	for {
		if condition() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal(message)
		case <-ticker.C:
		}
	}
}

func heartbeatMisses(hd *HeartbeatDispatcher) int {
	hd.mu.Lock()
	defer hd.mu.Unlock()
	return hd.consecutiveMisses
}

func recordHasAttr(record slog.Record, key string) bool {
	_, ok := recordAttr(record, key)
	return ok
}

func recordHasString(record slog.Record, key, want string) bool {
	value, ok := recordAttr(record, key)
	return ok && value.Kind() == slog.KindString && value.String() == want
}

func recordHasBool(record slog.Record, key string, want bool) bool {
	value, ok := recordAttr(record, key)
	return ok && value.Kind() == slog.KindBool && value.Bool() == want
}

func recordHasInt(record slog.Record, key string, want int64) bool {
	value, ok := recordAttr(record, key)
	return ok && value.Kind() == slog.KindInt64 && value.Int64() == want
}

func recordAttr(record slog.Record, key string) (slog.Value, bool) {
	var out slog.Value
	found := false
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == key {
			out = attr.Value
			found = true
			return false
		}
		return true
	})
	return out, found
}
