package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
	coreplugin "wefthq.dev/weft/core/plugin"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

type schedulerWarningCapture struct {
	mu      sync.Mutex
	ready   chan struct{}
	records []slog.Record
}

func (*schedulerWarningCapture) Enabled(context.Context, slog.Level) bool { return true }
func (h *schedulerWarningCapture) Handle(_ context.Context, r slog.Record) error {
	if r.Message != "scheduler pass retained pending recovery" {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r.Clone())
	if len(h.records) == 1 {
		close(h.ready)
	}
	return nil
}
func (h *schedulerWarningCapture) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *schedulerWarningCapture) WithGroup(string) slog.Handler      { return h }

func TestSchedulerProducer_RecoveryProviderWarnings(t *testing.T) {
	for _, failure := range []struct {
		name  string
		cause error
		level slog.Level
	}{
		{"typed_crash", &coreplugin.ProtocolError{Code: coreplugin.ProtocolCodePluginCrashed, Message: "fixture unavailable"}, slog.LevelWarn},
		{"wrapped_crash", fmt.Errorf("bridge: %w", &coreplugin.ProtocolError{Code: coreplugin.ProtocolCodePluginCrashed, Message: "fixture unavailable"}), slog.LevelWarn},
		{"eof", io.EOF, slog.LevelError},
		{"ordinary_error", errors.New("fixture storage unavailable"), slog.LevelError},
		{"message_only", errors.New("PLUGIN_CRASHED: plugin process exited unexpectedly"), slog.LevelError},
		{"different_code", &coreplugin.ProtocolError{Code: coreplugin.ProtocolCodeInternal, Message: "plugin process exited unexpectedly"}, slog.LevelError},
	} {
		t.Run(failure.name, func(t *testing.T) {
			for _, phase := range []string{"discovery", "lease", "cleanup"} {
				t.Run(phase, func(t *testing.T) {
					f := newRedispatchFixture(t)
					task := f.createTask(t, "provider exit retains recovery")
					h := newSchedulerHostFixture(t, f)
					target := daemonproto.MethodSchedulerDispatchReconcile
					if phase == "lease" {
						target = daemonproto.MethodSchedulerLease
					}
					if phase == "cleanup" {
						target = daemonproto.MethodSchedulerNack
						h.deps.ConfigSource = func() (dispatch.ConfigSnapshot, error) {
							return dispatch.ConfigSnapshot{}, errors.New("preparation refused")
						}
					}
					h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
						if method == target {
							return nil, failure.cause
						}
						r, e := h.registry.HandleRequest(ctx, "provider-exit", "daemon", method, raw)
						return r, schedulerResponseEvidence(e)
					}, func() []string { return []string{"engine"} })
					h.deps.Enqueuer = h.queue
					capture := &schedulerWarningCapture{ready: make(chan struct{})}
					previous := slog.Default()
					slog.SetDefault(slog.New(capture))
					defer slog.SetDefault(previous)
					ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
					done := make(chan error, 1)
					producer := h.producer(t)
					go func() { done <- producer.Run(ctx) }()
					select {
					case <-capture.ready:
					case <-ctx.Done():
						cancel()
						<-done
						t.Fatal("provider exit was not surfaced as a recovery warning")
					}
					cancel()
					if e := <-done; e != nil {
						t.Fatal(e)
					}
					expected, e := h.backend(t).SchedulerDispatchContract(t.Context())
					if e != nil {
						t.Fatal(e)
					}
					retained, e := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
					if e != nil {
						t.Fatal(e)
					}
					capture.mu.Lock()
					if len(capture.records) != 1 {
						t.Errorf("provider failure busy-looped warnings: %d", len(capture.records))
					}
					for _, r := range capture.records {
						var cause error
						fields := map[string]string{}
						r.Attrs(func(a slog.Attr) bool {
							if a.Key == "error" {
								cause, _ = a.Value.Any().(error)
							} else {
								fields[a.Key] = a.Value.String()
							}
							return true
						})
						if r.Level != failure.level || !errors.Is(cause, dispatch.ErrSchedulerRecoveryPending) {
							t.Errorf("warning lost typed retained recovery: level=%v cause=%v", r.Level, cause)
						}
						if fields["method"] != target || fields["repo_root"] != h.root || fields["provider_namespace"] != expected.ProviderNamespace {
							t.Errorf("diagnostic lost exact operation scope: %+v", fields)
						}
						if phase != "discovery" && (len(retained) != 1 || fields["reservation_id"] != retained[0].Request.ReservationID || fields["admission_key"] != retained[0].Key || fields["run_id"] != retained[0].RunID) {
							t.Errorf("diagnostic lost exact reservation: %+v", fields)
						}
					}
					capture.mu.Unlock()
					want := 1
					if phase == "discovery" {
						want = 0
					}
					if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != want {
						t.Fatalf("provider exit lost/counts phantom ownership: %d want=%d %v", n, want, e)
					}
					var queued int
					if e := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&queued); e != nil || queued != 0 {
						t.Fatalf("provider exit started worker work: %d %v", queued, e)
					}
					cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
					if e := cold.producer(t).Pass(t.Context()); e != nil {
						t.Fatal(e)
					}
					if e := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&queued); e != nil || queued != 1 {
						t.Fatalf("healthy cold recovery failed to publish once: %d %v", queued, e)
					}
				})
			}
		})
	}
}
