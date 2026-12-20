package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/plugin"
)

// Short durations keep the probe tests fast; the production constants are
// unchanged and only the injectable probeStorageReadinessWithin seam sees these.
const (
	timeoutTestTimeout = 150 * time.Millisecond
	timeoutTestGrace   = 300 * time.Millisecond
)

// timeoutFakeTransport models the stdio race: the plugin's own deadline is the
// carried wire deadline (falling back to the context deadline), and the host
// context may outlive it. In "never answers" mode it blocks until the host
// context is done; in lateError mode it answers 20 ms after the plugin deadline.
type timeoutFakeTransport struct {
	lateError bool

	sawDeadline    time.Time
	sawDeadlineSet bool
	requests       []*plugin.Request
}

func (f *timeoutFakeTransport) pluginDeadline(ctx context.Context) time.Time {
	if wire, ok := plugin.WireDeadline(ctx); ok {
		return wire
	}
	deadline, _ := ctx.Deadline()
	return deadline
}

func (f *timeoutFakeTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	f.requests = append(f.requests, req)
	pluginDeadline := f.pluginDeadline(ctx)
	f.sawDeadline, f.sawDeadlineSet = pluginDeadline, true

	if !f.lateError {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	answer := time.NewTimer(time.Until(pluginDeadline.Add(20 * time.Millisecond)))
	defer answer.Stop()
	select {
	case <-answer.C:
		return &plugin.Response{
			Type: plugin.TypeResponse,
			Error: &plugin.ProtocolError{
				Code:    plugin.ProtocolCodeInternal,
				Message: "storage readiness check failed: initializing BEGIN IMMEDIATE: database is locked",
			},
			RequestID: req.RequestID,
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (f *timeoutFakeTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (f *timeoutFakeTransport) Close() error { return nil }

// aliveProcessFake adds a live process report on top of the race fake.
type aliveProcessFake struct{ *timeoutFakeTransport }

func (aliveProcessFake) ProcessStatus() plugin.ProcessStatus {
	return plugin.ProcessStatus{PID: 4242, Alive: true, Known: true}
}

// exitedProcessFake adds an exited process report on top of the race fake.
type exitedProcessFake struct{ *timeoutFakeTransport }

func (exitedProcessFake) ProcessStatus() plugin.ProcessStatus {
	return plugin.ProcessStatus{PID: 4242, Alive: false, Known: true}
}

// newTimeoutStorageRouter builds a router whose sole active storage provider is
// the given transport. It mirrors newStorageRouter for fakes that are not the
// shared fakeStorageTransport type.
func newTimeoutStorageRouter(t plugin.Transport) *plugin.ComponentRouter {
	manifest := &plugin.Manifest{Name: "fake-storage", Transport: "stdio"}
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("fake-storage", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{
			Manifest: manifest,
			Source:   plugin.SourceUser,
		},
		Transport:   t,
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"storage": true},
	})
	return plugin.NewComponentRouter(pm)
}

func parseUnansweredElapsed(t *testing.T, msg string) time.Duration {
	t.Helper()
	const marker = "was unanswered after "
	i := strings.Index(msg, marker)
	if i < 0 {
		t.Fatalf("message %q has no elapsed marker", msg)
	}
	rest := msg[i+len(marker):]
	j := strings.IndexAny(rest, " (")
	if j < 0 {
		j = len(rest)
	}
	d, err := time.ParseDuration(rest[:j])
	if err != nil {
		t.Fatalf("parse elapsed from %q: %v", msg, err)
	}
	return d
}

func TestStorageReadinessTimeoutNamesOutstandingPing(t *testing.T) {
	t.Run("reported live process", func(t *testing.T) {
		fake := &timeoutFakeTransport{}
		router := newTimeoutStorageRouter(aliveProcessFake{fake})
		start := time.Now()
		err := probeStorageReadinessWithin(router, timeoutTestTimeout, timeoutTestGrace)
		returned := time.Since(start)
		if err == nil {
			t.Fatal("probe returned nil for a never-answering plugin; want a timeout error")
		}
		msg := err.Error()
		if !strings.HasPrefix(msg, "no storage backend available: ") {
			t.Fatalf("error %q does not start with the no-storage guard", msg)
		}
		if !strings.Contains(msg, `storage readiness ping to plugin "fake-storage" was unanswered after`) {
			t.Fatalf("error %q does not name the unanswered ping", msg)
		}
		if !strings.Contains(msg, "pid 4242") || !strings.Contains(msg, "process alive") {
			t.Fatalf("error %q does not report the live process", msg)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error %q does not wrap context.DeadlineExceeded", msg)
		}
		if elapsed := parseUnansweredElapsed(t, msg); elapsed < timeoutTestTimeout {
			t.Fatalf("reported elapsed %s is below the timeout %s", elapsed, timeoutTestTimeout)
		}
		if returned > timeoutTestTimeout+timeoutTestGrace+2*time.Second {
			t.Fatalf("probe took %s; want at most timeout+grace+2s", returned)
		}
	})

	t.Run("process state unknown", func(t *testing.T) {
		fake := &timeoutFakeTransport{}
		err := probeStorageReadinessWithin(newTimeoutStorageRouter(fake), timeoutTestTimeout, timeoutTestGrace)
		if err == nil {
			t.Fatal("probe returned nil for a never-answering plugin; want a timeout error")
		}
		msg := err.Error()
		if !strings.Contains(msg, "process state unknown") {
			t.Fatalf("error %q does not report an unknown process state", msg)
		}
		if strings.Contains(msg, "pid ") {
			t.Fatalf("error %q reports a pid for an unknown process", msg)
		}
	})

	t.Run("exited process", func(t *testing.T) {
		fake := &timeoutFakeTransport{}
		err := probeStorageReadinessWithin(newTimeoutStorageRouter(exitedProcessFake{fake}), timeoutTestTimeout, timeoutTestGrace)
		if err == nil {
			t.Fatal("probe returned nil for a never-answering plugin; want a timeout error")
		}
		if msg := err.Error(); !strings.Contains(msg, "process exited") {
			t.Fatalf("error %q does not report an exited process", msg)
		}
	})
}

func TestStorageReadinessTimeoutPrefersLateTypedError(t *testing.T) {
	fake := &timeoutFakeTransport{lateError: true}
	router := newTimeoutStorageRouter(fake)
	start := time.Now()
	err := probeStorageReadinessWithin(router, timeoutTestTimeout, timeoutTestGrace)
	if err == nil {
		t.Fatal("probe returned nil for a late typed error; want the provider error")
	}
	provider := &plugin.ProtocolError{
		Code:    plugin.ProtocolCodeInternal,
		Message: "storage readiness check failed: initializing BEGIN IMMEDIATE: database is locked",
	}
	want := "no storage backend available: " + provider.Error()
	if err.Error() != want {
		t.Fatalf("probe error = %q; want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), "unanswered") {
		t.Fatalf("probe error %q reports an unanswered ping; want the provider error", err.Error())
	}
	if !fake.sawDeadlineSet {
		t.Fatal("fake transport never saw a deadline")
	}
	got := fake.sawDeadline.Sub(start)
	if got < timeoutTestTimeout-100*time.Millisecond || got > timeoutTestTimeout+100*time.Millisecond {
		t.Fatalf("plugin deadline was %s after start; want about %s", got, timeoutTestTimeout)
	}
}
