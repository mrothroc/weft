package taskevents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Event is a terminal task lifecycle event delivered to passive observers.
type Event struct {
	TaskID    string          `json:"task_id"`
	Type      string          `json:"type"`
	Timestamp *time.Time      `json:"timestamp,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// Task lifecycle event Type values. These are the canonical wire strings
// for the Event.Type field, sourced from the C2 service or the local worker
// IPC bridge. They live here — the package that owns the Event type — so the
// constants and the struct they describe share one owner.
const (
	TaskEventQueued    = "task.queued"
	TaskEventLeased    = "task.leased"
	TaskEventCancelled = "task.cancelled"
	TaskEventCompleted = "task.completed"
	TaskEventFailed    = "task.failed"
	TaskEventEscalated = "task.escalated"
)

// Subscriber registers interest in task lifecycle events.
type Subscriber interface {
	Subscribe(taskID string)
	Events() <-chan Event
}

// Publisher emits task lifecycle events to passive observers.
type Publisher interface {
	Publish(context.Context, Event) error
}

const socketDirName = "weft-task-events"

// secureDiscoveryDir returns the per-machine task-event discovery directory,
// creating it owner-only (0700) if absent, and fails closed when the existing
// directory is untrustworthy. Because the directory lives under the shared,
// world-writable os.TempDir(), a hostile local user could otherwise pre-create
// it (or plant .addr files in it) to either receive copies of every published
// task event — each event is dialed to ALL discovered endpoints — or redirect
// publishes. The checks here are the spoofing mitigation:
//
//   - The path must be a real directory, not a symlink (an attacker could point
//     a symlink at a directory they control). os.Lstat does not follow links.
//   - It must not be group- or world-accessible (perm bits 0077 must be clear),
//     so another user cannot enumerate or write .addr files.
//   - On Unix it must be owned by the current uid (see ownedByCurrentUser).
//
// Endpoint-level loopback validation and per-task-ID subscription filtering
// remain as defense in depth on top of this.
func secureDiscoveryDir() (string, error) {
	dir := filepath.Join(os.TempDir(), socketDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create task event discovery dir: %w", err)
	}
	// MkdirAll leaves an existing directory's mode untouched, so re-assert the
	// owner-only mode in case it pre-existed with looser permissions.
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("secure task event discovery dir: %w", err)
	}

	info, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("stat task event discovery dir: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("task event discovery dir %q is a symlink; refusing to use it", dir)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("task event discovery path %q is not a directory", dir)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("task event discovery dir %q has insecure permissions %#o (must be group/other inaccessible)", dir, perm)
	}
	if err := ownedByCurrentUser(info); err != nil {
		return "", fmt.Errorf("task event discovery dir %q: %w", dir, err)
	}
	return dir, nil
}

// SocketSubscriber listens for local task lifecycle events on a TCP socket
// bound to 127.0.0.1. Its ephemeral endpoint address is advertised via a
// per-project discovery file under os.TempDir(). It is project-scoped so only
// workers from the same project root can publish into the MCP session.
type SocketSubscriber struct {
	projectKey string
	path       string
	listener   net.Listener

	mu         sync.RWMutex
	subscribed map[string]struct{}
	events     chan Event
	closeOnce  sync.Once
	done       chan struct{}

	beforeSend func() // Test barrier; set before run starts.
}

// NewSocketSubscriber creates a local IPC subscriber for the given project root.
func NewSocketSubscriber(projectRoot string) (*SocketSubscriber, error) {
	projectKey := projectRootKey(projectRoot)
	if projectKey == "" {
		return nil, fmt.Errorf("task event subscriber requires a project root")
	}

	dir, err := secureDiscoveryDir()
	if err != nil {
		return nil, err
	}

	path := filepath.Join(dir, fmt.Sprintf("%s-%d.addr", projectKey, os.Getpid()))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for task events: %w", err)
	}
	if err := os.WriteFile(path, []byte(listener.Addr().String()), 0o644); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("write task event endpoint: %w", err)
	}

	s := &SocketSubscriber{
		projectKey: projectKey,
		path:       path,
		listener:   listener,
		subscribed: make(map[string]struct{}),
		events:     make(chan Event, 32),
		done:       make(chan struct{}),
	}
	go s.run()
	return s, nil
}

func (s *SocketSubscriber) Subscribe(taskID string) {
	if s == nil || taskID == "" {
		return
	}
	s.mu.Lock()
	s.subscribed[taskID] = struct{}{}
	s.mu.Unlock()
}

func (s *SocketSubscriber) Events() <-chan Event {
	if s == nil {
		return nil
	}
	return s.events
}

func (s *SocketSubscriber) Close() error {
	if s == nil {
		return nil
	}

	var closeErr error
	s.closeOnce.Do(func() {
		closeErr = s.listener.Close()
		<-s.done
		_ = os.Remove(s.path)
	})
	return closeErr
}

func (s *SocketSubscriber) run() {
	defer close(s.done)
	defer close(s.events)

	// Accept is the only producer of handlers, so no Add can race the join.
	var handlers sync.WaitGroup
	var connMu sync.Mutex
	connections := make(map[net.Conn]struct{})
	defer func() {
		// Stop reads before joining: a peer need not send EOF for Close to finish.
		connMu.Lock()
		for conn := range connections {
			_ = conn.Close()
		}
		connMu.Unlock()
		handlers.Wait()
	}()

	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		connMu.Lock()
		connections[conn] = struct{}{}
		connMu.Unlock()
		handlers.Add(1)
		go func() {
			defer handlers.Done()
			defer func() {
				connMu.Lock()
				delete(connections, conn)
				connMu.Unlock()
			}()
			s.handleConn(conn)
		}()
	}
}

func (s *SocketSubscriber) isSubscribed(taskID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.subscribed[taskID]
	return ok
}

func (s *SocketSubscriber) handleConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()

	body, err := io.ReadAll(io.LimitReader(conn, 64*1024))
	if err != nil {
		return
	}

	var evt Event
	if err := json.Unmarshal(body, &evt); err != nil {
		return
	}
	if evt.TaskID == "" || !s.isSubscribed(evt.TaskID) {
		return
	}

	if s.beforeSend != nil {
		s.beforeSend()
	}
	select {
	case s.events <- evt:
	default:
	}
}

// SocketPublisher publishes task lifecycle events to every active subscriber
// for the same project root.
type SocketPublisher struct {
	projectKey string
}

// NewSocketPublisher creates a publisher for the given project root.
func NewSocketPublisher(projectRoot string) *SocketPublisher {
	return &SocketPublisher{projectKey: projectRootKey(projectRoot)}
}

func validateLoopbackAddr(addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("invalid task event endpoint %q: %w", addr, err)
	}
	if host == "" {
		return "", fmt.Errorf("invalid task event endpoint %q: empty host", addr)
	}
	if portText == "" {
		return "", fmt.Errorf("invalid task event endpoint %q: empty port", addr)
	}
	for _, r := range portText {
		if r < '0' || r > '9' {
			return "", fmt.Errorf("invalid task event endpoint %q: non-numeric port %q", addr, portText)
		}
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("invalid task event endpoint %q: port out of range %q", addr, portText)
	}

	if host == "localhost" {
		return net.JoinHostPort(host, strconv.Itoa(port)), nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return "", fmt.Errorf("invalid task event endpoint %q: host %q is not a loopback IP or localhost", addr, host)
	}
	if !ip.IsLoopback() {
		return "", fmt.Errorf("invalid task event endpoint %q: host %q is not loopback", addr, host)
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func (p *SocketPublisher) Publish(_ context.Context, evt Event) error {
	if p == nil || p.projectKey == "" || evt.TaskID == "" || evt.Type == "" {
		return nil
	}

	payload, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("marshal task event: %w", err)
	}

	dir, err := secureDiscoveryDir()
	if err != nil {
		// A discovery dir that fails the ownership/permission check is
		// untrusted — refuse to read advertised endpoints out of it rather
		// than dial whatever a spoofing local user planted there.
		return fmt.Errorf("discover task event endpoints: %w", err)
	}
	paths, err := filepath.Glob(filepath.Join(dir, p.projectKey+"-*.addr"))
	if err != nil {
		return fmt.Errorf("discover task event endpoints: %w", err)
	}

	var firstErr error
	for _, path := range paths {
		addr, err := os.ReadFile(path)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		endpoint, err := validateLoopbackAddr(string(addr))
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("validate task event endpoint %s: %w", path, err)
			}
			continue
		}
		conn, err := net.DialTimeout("tcp", endpoint, 500*time.Millisecond)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			if errors.Is(err, syscall.ECONNREFUSED) {
				// Refused loopback dials prove the advertised listener is gone;
				// subscribers hold their listener for life. Windows may use a
				// different errno, so this best-effort cleanup can no-op there.
				_ = os.Remove(path)
			}
			continue
		}
		if _, err := conn.Write(payload); err != nil && firstErr == nil {
			firstErr = err
		}
		_ = conn.Close()
	}
	return firstErr
}

// projectRootKey returns an 8-byte (64-bit) truncated SHA-256 digest of the
// cleaned absolute project root. A same-machine accidental collision would
// require on the order of 2^32 active project roots; the input is a
// non-adversarial local path, and collision impact is bounded by per-task-ID
// subscription filtering plus loopback validation.
func projectRootKey(projectRoot string) string {
	if projectRoot == "" {
		return ""
	}
	abs, err := filepath.Abs(projectRoot)
	if err == nil {
		projectRoot = abs
	}
	sum := sha256.Sum256([]byte(filepath.Clean(projectRoot)))
	return hex.EncodeToString(sum[:8])
}
