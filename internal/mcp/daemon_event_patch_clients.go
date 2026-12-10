package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"wefthq.dev/weft/internal/taskevents"
)

// maxPatchSize is the maximum patch download size (10 MB). The same cap the
// former direct-HTTP downloader enforced; the daemon component must not return
// an unbounded artifact.
const maxPatchSize = 10 << 20

// ---------------------------------------------------------------------------
// Patch download (protocol-backed)
// ---------------------------------------------------------------------------

// patchDownloadParams is the wire request for the daemon `patch_download`
// method. The plugin owns the signed-URL exchange and object-store fetch; the
// host only supplies the task id.
type patchDownloadParams struct {
	TaskID string `json:"task_id"`
}

// patchDownloadResult is the wire result for the daemon `patch_download`
// method. PatchContent is base64-encoded because the JSON transport cannot
// carry raw binary. Available=false means the task produced no patch artifact.
type patchDownloadResult struct {
	Available    bool   `json:"available"`
	PatchContent []byte `json:"patch_content,omitempty"`
	StatSummary  string `json:"stat_summary,omitempty"`
	PatchURI     string `json:"patch_uri,omitempty"`
	ObjectPath   string `json:"object_path,omitempty"`
}

// ProtocolPatchDownloader implements PatchDownloader by routing through the
// daemon component (host -> stdio -> plugin -> object store) instead of holding
// a direct C2/BFF HTTP client in core. The plugin performs the signed-URL
// exchange and the binary fetch; the host receives the (bounded) patch bytes.
type ProtocolPatchDownloader struct {
	invoke DaemonInvoke
}

// NewProtocolPatchDownloader creates a PatchDownloader backed by the daemon
// component.
func NewProtocolPatchDownloader(invoke DaemonInvoke) *ProtocolPatchDownloader {
	return &ProtocolPatchDownloader{invoke: invoke}
}

// Download retrieves the patch artifact for the given task over the daemon
// component. It returns (nil, nil) when no patch exists (Available=false or
// empty content), matching the prior HTTP 404 semantics so callers treat a
// no-change task as a non-error.
func (d *ProtocolPatchDownloader) Download(ctx context.Context, taskID string) (*PatchDownloadResult, error) {
	if d == nil || d.invoke == nil {
		return nil, fmt.Errorf("patch download unavailable: no daemon component configured")
	}
	params, err := json.Marshal(patchDownloadParams{TaskID: taskID})
	if err != nil {
		return nil, fmt.Errorf("patch download: marshal request: %w", err)
	}
	raw, err := d.invoke(ctx, daemonMethodPatchDownload, params)
	if err != nil {
		return nil, fmt.Errorf("daemon patch download: %w", err)
	}
	var result patchDownloadResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("patch download: decode result: %w", err)
	}
	if !result.Available || len(result.PatchContent) == 0 {
		return nil, nil
	}
	if len(result.PatchContent) > maxPatchSize {
		return nil, fmt.Errorf("patch exceeds maximum size (%d MB)", maxPatchSize>>20)
	}
	statSummary := result.StatSummary
	if statSummary == "" {
		// Preserve the `git apply --stat` preview the HTTP downloader produced
		// when the plugin did not supply one.
		statSummary = gitApplyStat(ctx, result.PatchContent)
	}
	return &PatchDownloadResult{
		PatchContent: result.PatchContent,
		StatSummary:  statSummary,
		PatchURI:     result.PatchURI,
		ObjectPath:   result.ObjectPath,
	}, nil
}

// gitApplyStat runs `git apply --stat` on the patch content and returns the
// output. Returns empty string if git is not available or the command fails.
func gitApplyStat(ctx context.Context, patchContent []byte) string {
	cmd := exec.CommandContext(ctx, "git", "apply", "--stat", "--summary", "-")
	cmd.Stdin = bytes.NewReader(patchContent)

	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ---------------------------------------------------------------------------
// Event streaming (protocol-backed)
// ---------------------------------------------------------------------------

// eventPollParams is the wire request for the daemon `event_poll` method.
type eventPollParams struct {
	TaskIDs []string `json:"task_ids"`
	Cursor  string   `json:"cursor,omitempty"`
}

// eventPollResult is the wire result for the daemon `event_poll` method.
type eventPollResult struct {
	Events []taskevents.Event `json:"events"`
	Cursor string             `json:"cursor,omitempty"`
}

// ProtocolEventSubscriber implements taskevents.Subscriber by polling the
// daemon component's `event_poll` method instead of issuing direct C2 HTTP
// requests. It mirrors the lazy poll-loop / cursor / terminal-unsubscribe
// behavior of the former HTTPEventSubscriber, but core no longer holds a C2
// client or parses tenant claims — auth + tenant scoping happen plugin-side.
type ProtocolEventSubscriber struct {
	invoke       DaemonInvoke
	pollInterval time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	startOnce sync.Once
	closeOnce sync.Once

	mu          sync.RWMutex
	subscribed  map[string]struct{}
	lastCursor  string
	events      chan taskevents.Event
	pollTrigger chan struct{}
}

// NewProtocolEventSubscriber creates a daemon-component-backed task lifecycle
// subscriber. The poll goroutine starts lazily on the first Subscribe call.
func NewProtocolEventSubscriber(invoke DaemonInvoke) *ProtocolEventSubscriber {
	ctx, cancel := context.WithCancel(context.Background())
	return &ProtocolEventSubscriber{
		invoke:       invoke,
		pollInterval: defaultEventPollInterval,
		ctx:          ctx,
		cancel:       cancel,
		subscribed:   make(map[string]struct{}),
		events:       make(chan taskevents.Event, 32),
		pollTrigger:  make(chan struct{}, 1),
	}
}

func (s *ProtocolEventSubscriber) ensureStarted() {
	s.startOnce.Do(func() {
		s.wg.Add(1)
		go s.run()
	})
}

// Subscribe registers interest in a task's lifecycle events.
func (s *ProtocolEventSubscriber) Subscribe(taskID string) {
	if s == nil || taskID == "" {
		return
	}
	s.ensureStarted()

	s.mu.Lock()
	if _, exists := s.subscribed[taskID]; exists {
		s.mu.Unlock()
		return
	}
	s.subscribed[taskID] = struct{}{}
	s.mu.Unlock()

	select {
	case s.pollTrigger <- struct{}{}:
	default:
	}
}

// Events returns the shared lifecycle event channel. It does not start the
// poll goroutine; Subscribe does (so struct-literal/test callers don't launch
// a loop with a nil invoker).
func (s *ProtocolEventSubscriber) Events() <-chan taskevents.Event {
	if s == nil {
		return nil
	}
	return s.events
}

// Close stops polling and closes the event channel after the worker exits.
func (s *ProtocolEventSubscriber) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.cancel()
	})
	s.wg.Wait()
	return nil
}

func (s *ProtocolEventSubscriber) run() {
	defer s.wg.Done()
	defer close(s.events)

	ticker := time.NewTicker(s.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.pollTrigger:
		case <-ticker.C:
		}

		if len(s.subscriptionIDs()) == 0 {
			continue
		}
		if err := s.pollOnce(s.ctx); err != nil && s.ctx.Err() == nil {
			// Errors are tolerated and retried on the next tick — a transient
			// plugin/daemon error must not starve the (composite) local
			// event stream.
			continue
		}
	}
}

func (s *ProtocolEventSubscriber) pollOnce(ctx context.Context) error {
	if s.invoke == nil {
		return fmt.Errorf("event subscriber: no daemon component configured")
	}

	s.mu.RLock()
	cursor := s.lastCursor
	s.mu.RUnlock()

	params, err := json.Marshal(eventPollParams{TaskIDs: s.subscriptionIDs(), Cursor: cursor})
	if err != nil {
		return fmt.Errorf("event subscriber: marshal request: %w", err)
	}
	raw, err := s.invoke(ctx, daemonMethodEventPoll, params)
	if err != nil {
		return fmt.Errorf("event subscriber: %w", err)
	}
	var result eventPollResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return fmt.Errorf("event subscriber: decode result: %w", err)
	}

	for _, evt := range result.Events {
		if evt.TaskID == "" {
			continue
		}
		s.events <- evt
		if isTerminalLifecycleEvent(evt) {
			s.unsubscribeTerminal(evt.TaskID)
		}
	}

	if result.Cursor != "" {
		s.mu.Lock()
		s.lastCursor = result.Cursor
		s.mu.Unlock()
	}
	return nil
}

func (s *ProtocolEventSubscriber) subscriptionIDs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	ids := make([]string, 0, len(s.subscribed))
	for taskID := range s.subscribed {
		ids = append(ids, taskID)
	}
	slices.Sort(ids)
	return ids
}

func (s *ProtocolEventSubscriber) unsubscribeTerminal(taskID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.subscribed, taskID)
}
