package taskevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestValidateLoopbackAddr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		addr    string
		wantErr bool
	}{
		{name: "ipv4 loopback", addr: "127.0.0.1:8080"},
		{name: "ipv6 loopback", addr: "[::1]:9999"},
		{name: "localhost", addr: "localhost:6060"},
		{name: "ipv4 loopback range", addr: "127.8.7.6:1"},
		{name: "trailing whitespace", addr: "127.0.0.1:8080\n"},
		{name: "private address", addr: "10.0.0.5:80", wantErr: true},
		{name: "public address", addr: "203.0.113.9:443", wantErr: true},
		{name: "hostname", addr: "example.com:80", wantErr: true},
		{name: "mapped non loopback", addr: "[::ffff:10.0.0.1]:80", wantErr: true},
		{name: "missing port", addr: "127.0.0.1", wantErr: true},
		{name: "empty", addr: "", wantErr: true},
		{name: "empty host", addr: ":8080", wantErr: true},
		{name: "named port", addr: "127.0.0.1:http", wantErr: true},
		{name: "zero port", addr: "127.0.0.1:0", wantErr: true},
		{name: "port too high", addr: "127.0.0.1:70000", wantErr: true},
		{name: "garbage", addr: "not-an-address", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := validateLoopbackAddr(tt.addr)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("validateLoopbackAddr(%q) = %q, want error", tt.addr, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("validateLoopbackAddr(%q): %v", tt.addr, err)
			}
			if got == "" {
				t.Fatalf("validateLoopbackAddr(%q) returned empty address", tt.addr)
			}
		})
	}
}

func TestPublishRejectsNonLoopbackDiscoveryFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(os.TempDir(), socketDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.addr", projectRootKey(root), os.Getpid()))
	t.Cleanup(func() { _ = os.Remove(path) })
	if err := os.WriteFile(path, []byte("203.0.113.9:443"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	start := time.Now()
	err := NewSocketPublisher(root).Publish(context.Background(), Event{
		TaskID: "task-123",
		Type:   TaskEventCompleted,
	})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Publish returned nil error for non-loopback discovery address")
	}
	if !strings.Contains(err.Error(), "not loopback") {
		t.Fatalf("Publish error = %q, want non-loopback address error", err.Error())
	}
	if elapsed >= 400*time.Millisecond {
		t.Fatalf("Publish took %s, want rejection before dial timeout", elapsed)
	}
}

func TestPublishRemovesStaleDiscoveryFile(t *testing.T) {
	root := t.TempDir()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("listener creation blocked in sandbox: %v", err)
		}
		t.Fatalf("Listen: %v", err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("Close listener: %v", err)
	}

	dir := filepath.Join(os.TempDir(), socketDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.addr", projectRootKey(root), os.Getpid()))
	t.Cleanup(func() { _ = os.Remove(path) })
	if err := os.WriteFile(path, []byte(addr), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	err = NewSocketPublisher(root).Publish(context.Background(), Event{
		TaskID: "task-123",
		Type:   TaskEventCompleted,
	})
	if err == nil {
		t.Fatal("Publish returned nil error for stale discovery file")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Skipf("refused dial used unexpected error; got %v", err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("stale discovery file still exists; Stat err = %v, want not exist", statErr)
	}
}

func TestPublishKeepsInvalidDiscoveryFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(os.TempDir(), socketDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.addr", projectRootKey(root), os.Getpid()))
	t.Cleanup(func() { _ = os.Remove(path) })
	if err := os.WriteFile(path, []byte("203.0.113.9:443"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	err := NewSocketPublisher(root).Publish(context.Background(), Event{
		TaskID: "task-123",
		Type:   TaskEventCompleted,
	})
	if err == nil {
		t.Fatal("Publish returned nil error for non-loopback discovery address")
	}
	if !strings.Contains(err.Error(), "not loopback") {
		t.Fatalf("Publish error = %q, want non-loopback address error", err.Error())
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("invalid discovery file was removed; Stat err = %v", statErr)
	}
}

func TestSocketSubscriberReceivesPublishedEvent(t *testing.T) {
	root := t.TempDir()

	subscriber, err := NewSocketSubscriber(root)
	if err != nil {
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("listener creation blocked in sandbox: %v", err)
		}
		t.Fatalf("NewSocketSubscriber: %v", err)
	}
	defer func() { _ = subscriber.Close() }()
	subscriber.Subscribe("task-123")

	publisher := NewSocketPublisher(root)
	now := time.Now().UTC()
	payload, err := json.Marshal(map[string]any{
		"status":  "completed",
		"summary": "done",
	})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	if err := publisher.Publish(context.Background(), Event{
		TaskID:    "task-123",
		Type:      "task.completed",
		Timestamp: &now,
		Payload:   payload,
	}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case evt := <-subscriber.Events():
		if evt.TaskID != "task-123" {
			t.Fatalf("TaskID = %q, want %q", evt.TaskID, "task-123")
		}
		if evt.Type != "task.completed" {
			t.Fatalf("Type = %q, want %q", evt.Type, "task.completed")
		}
		var got map[string]any
		if err := json.Unmarshal(evt.Payload, &got); err != nil {
			t.Fatalf("Unmarshal payload: %v", err)
		}
		if got["status"] != "completed" {
			t.Fatalf("status = %v, want completed", got["status"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for task event")
	}
}

// TestSecureDiscoveryDir_TightensPermissions verifies a pre-existing discovery
// dir with loose (group/other-accessible) permissions is re-tightened to 0700,
// closing the window where another local user could read or plant .addr files
// (CL5 R4 item 10).
func TestSecureDiscoveryDir_TightensPermissions(t *testing.T) {
	dir := filepath.Join(os.TempDir(), socketDirName)
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o777); err != nil {
		t.Fatalf("seed loose dir: %v", err)
	}
	// MkdirAll may be subject to umask; force the loose mode explicitly.
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatalf("chmod loose dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	got, err := secureDiscoveryDir()
	if err != nil {
		t.Fatalf("secureDiscoveryDir: %v", err)
	}
	if got != dir {
		t.Fatalf("dir = %q, want %q", got, dir)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("dir perm = %#o, want group/other bits cleared", perm)
	}
}

// TestSecureDiscoveryDir_RejectsSymlink verifies the discovery path is refused
// when it is a symlink — an attacker could point it at a directory they control
// (CL5 R4 item 10).
func TestSecureDiscoveryDir_RejectsSymlink(t *testing.T) {
	dir := filepath.Join(os.TempDir(), socketDirName)
	_ = os.RemoveAll(dir)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	target := t.TempDir()
	if err := os.Symlink(target, dir); err != nil {
		t.Skipf("cannot create symlink in this environment: %v", err)
	}

	_, err := secureDiscoveryDir()
	if err == nil {
		t.Fatal("expected secureDiscoveryDir to reject a symlinked discovery dir")
	}
	if !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("error = %v, want it to mention symlink", err)
	}
}

// Close must join a handler paused just before delivery, even when nobody
// consumes Events. Timers bound failed assertions; channels order the delivery.
func TestSocketSubscriberCloseDuringDelivery(t *testing.T) {
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("full=%t", full), func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			reached := make(chan struct{})
			release := make(chan struct{})
			s := &SocketSubscriber{
				listener:   listener,
				subscribed: map[string]struct{}{"task-close": {}},
				events:     make(chan Event, 1),
				done:       make(chan struct{}),
				beforeSend: func() { close(reached); <-release },
			}
			if full {
				s.events <- Event{TaskID: "buffered"}
			}
			go s.run()
			var releaseOnce sync.Once
			releaseHandler := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(func() { releaseHandler(); _ = s.Close() })
			conn, err := net.Dial("tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			if err := json.NewEncoder(conn).Encode(Event{TaskID: "task-close", Type: TaskEventCompleted}); err != nil {
				_ = conn.Close()
				t.Fatal(err)
			}
			_ = conn.Close()
			select {
			case <-reached:
			case <-time.After(5 * time.Second):
				t.Fatal("handler did not reach delivery barrier")
			}

			closed := make(chan error, 1)
			go func() { closed <- s.Close() }()
			select {
			case err := <-closed:
				t.Fatalf("Close returned before handler finished: %v", err)
			case <-time.After(20 * time.Millisecond):
				// A paused handler must keep Close from returning.
			}
			releaseHandler()
			select {
			case err := <-closed:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				// Let a mutated blocking send exit before cleanup joins it.
				<-s.events
				t.Fatal("Close blocked on delivery with no event consumer")
			}
			var events []Event
			for evt := range s.Events() {
				events = append(events, evt)
			}
			wantID := "task-close"
			if full {
				wantID = "buffered"
			}
			if len(events) != 1 || events[0].TaskID != wantID {
				t.Fatalf("events after Close = %+v, want only %s", events, wantID)
			}
		})
	}
}

// readNotifyingListener exposes when an accepted connection enters its read path.
// The notification orders shutdown without depending on scheduling or sleeps.
type readNotifyingListener struct {
	net.Listener
	reading chan struct{}
}

func (l readNotifyingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &readNotifyingConn{Conn: conn, reading: l.reading}, nil
}

type readNotifyingConn struct {
	net.Conn
	reading chan struct{}
	once    sync.Once
}

func (c *readNotifyingConn) Read(p []byte) (int, error) {
	c.once.Do(func() { close(c.reading) })
	return c.Conn.Read(p)
}

func TestSocketSubscriberCloseUnblocksRead(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	reading := make(chan struct{})
	s := &SocketSubscriber{
		listener: readNotifyingListener{Listener: listener, reading: reading},
		events:   make(chan Event, 1),
		done:     make(chan struct{}),
	}
	go s.run()
	t.Cleanup(func() { _ = s.Close() })
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	// Cleanup closes the peer first so a failed assertion cannot strand Close.
	t.Cleanup(func() { _ = conn.Close() })
	select {
	case <-reading:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not enter read path")
	}

	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close blocked on a peer that never writes or closes")
	}
	if evt, ok := <-s.Events(); ok {
		t.Fatalf("unexpected event after idle connection shutdown: %+v", evt)
	}
}
