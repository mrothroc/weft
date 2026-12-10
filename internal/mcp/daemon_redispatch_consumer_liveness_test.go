package mcp_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

// These tests pin the dispatch-consumer liveness GUARD: a redispatch reopens a
// task onto the task queue, which only a worker daemon drains — so when no
// worker is draining the project's queue, redispatch must be REFUSED up front
// with the task left untouched, naming the missing consumer. A scheduler-only
// daemon cannot drain the queue, so the old behavior (report success, strand
// the task in_progress) is the defect under test.
//
// The policy is deliberately fail-closed: a nil client and a read error both
// REFUSE, because "cannot tell whether anything is draining" is not the same as
// "something is draining".

// consumerTestProjectRoot is the project the harness's daemon tool serves.
const consumerTestProjectRoot = "isolated-consumer-project"

func newRedispatchHarness(t *testing.T, liveness consumerliveness.Client) *redispatchHarness {
	t.Helper()
	return newRedispatchHarnessWithRoot(t, liveness, consumerTestProjectRoot)
}

func newRedispatchHarnessWithRoot(t *testing.T, liveness consumerliveness.Client, projectRoot string) *redispatchHarness {
	t.Helper()
	return newRedispatchHarnessWithPolicy(t, liveness, projectRoot, consumerliveness.Policy{})
}

// newRedispatchHarnessWithPolicy is the harness with an injected staleness
// policy, so a test can flip live -> stale without waiting for the 10m default.
func newRedispatchHarnessWithPolicy(t *testing.T, liveness consumerliveness.Client, projectRoot string, policy consumerliveness.Policy) *redispatchHarness {
	t.Helper()
	if projectRoot == consumerTestProjectRoot {
		projectRoot = t.TempDir()
	}
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
	// The lifecycle must resolve a workflow process name: the liveness guard is
	// the refusal under test, and a harness that fails earlier (no workflow to
	// resume) would make the guard's removal undetectable.
	lifecycle := &recordingRedispatchLifecycle{mockLifecycle: mockLifecycle{processName: "simple-pipeline"}}
	submit := &recordingEnqueuer{}
	deps := mcp.DispatchDeps{Hydrator: &mockHydrator{}, Lifecycle: lifecycle}
	escProvider := &workflowEscalationProvider{escalation: &escalation.Escalation{
		ID: "resume-escalation", TaskID: consumerTestTaskID, ExecutorName: "test-exec",
		Metadata: map[string]string{},
	}}
	// The beginner is a counting double: a REFUSED redispatch must not open (or
	// abandon) a work-session row, and that is observable as a call count.
	beginner := &countingWorkSessionBeginner{}
	tool := newReceiptDaemonTool(reg, mcp.DaemonToolDeps{
		Enqueuer: submit, LocalEnqueuer: submit, DispatchDeps: &deps,
		ProcessResolver: mustResolver(t), EscalationProvider: escProvider,
		ConsumerLiveness:       liveness,
		ProjectRoot:            projectRoot,
		ConsumerLivenessPolicy: policy,
		WorkSessionBeginner:    beginner,
		WorkflowStartStateResolver: &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
			StartState: "pending", Source: "initial", ProcessName: "simple-pipeline",
		}},
	})
	return &redispatchHarness{root: projectRoot, t: t, tool: tool, lifecycle: lifecycle, submit: submit, beginner: beginner}
}

// consumerTestTaskID is the task the harness's escalation fixture refers to.
const consumerTestTaskID = "task-liveness"

// alwaysLiveConsumer is the "a worker IS draining this project" double. Tests
// whose subject is something other than the liveness guard wire it so the guard
// passes and the test exercises its own concern; the guard's own refusal
// behavior is pinned by the tests in this file.
type alwaysLiveConsumer struct{}

func (alwaysLiveConsumer) LastConsumerPulse(_ context.Context, projectRoot string) (daemonproto.WorkerLivenessResult, error) {
	now := time.Now()
	return daemonproto.WorkerLivenessResult{ProjectRoot: projectRoot, LastSeen: &now, Found: true}, nil
}

// ProviderName names the daemon provider this double stands in for. The refusal
// text is required to name the provider, so a double must be able to supply one.
func (alwaysLiveConsumer) ProviderName() string { return "test-provider" }

// LiveTestConsumer returns the always-present consumer double.
func LiveTestConsumer() consumerliveness.Client { return alwaysLiveConsumer{} }

// LiveTestProjectRoot is the project root a daemon tool wired with
// LiveTestConsumer serves. Production always plumbs one, and redispatch refuses
// without it, so fixtures that redispatch must set both.
func LiveTestProjectRoot(t *testing.T) string { t.Helper(); return t.TempDir() }

// redispatchHarness bundles the tool under test and the doubles the liveness
// assertions read. The lifecycle and enqueuer are RECORDING doubles, so a
// refusal that leaks past the guard is observable as a nonzero call count
// rather than as a silent state change.
type redispatchHarness struct {
	root      string
	t         *testing.T
	tool      *mcp.DaemonTool
	lifecycle *recordingRedispatchLifecycle
	submit    *recordingEnqueuer
	beginner  *countingWorkSessionBeginner
}

// countingWorkSessionBeginner records work-session begin/end calls. It is the
// instrument for "a refused redispatch records no session": before the fix
// handleRedispatch opened a fresh session BEFORE the liveness guard ran, so
// every refusal produced one Begin and one End(abandoned).
type countingWorkSessionBeginner struct {
	mu          sync.Mutex
	beginCalls  int
	endCalls    int
	endStatuses []string
}

func (b *countingWorkSessionBeginner) BeginWorkSession(_ context.Context, _ mcp.WorkSessionBegin) (*mcp.WorkSessionRecord, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.beginCalls++
	return &mcp.WorkSessionRecord{ID: "ws-redispatch"}, nil
}

func (b *countingWorkSessionBeginner) EndWorkSession(_ context.Context, _ string, status string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.endCalls++
	b.endStatuses = append(b.endStatuses, status)
	return nil
}

func (b *countingWorkSessionBeginner) begins() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.beginCalls
}

func (b *countingWorkSessionBeginner) ends() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.endCalls
}

// abandoned counts session ends that were recorded as abandoned — the audit
// artifact a refused redispatch must not leave behind.
func (b *countingWorkSessionBeginner) abandoned() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, s := range b.endStatuses {
		if s == "abandoned" {
			n++
		}
	}
	return n
}

// assertNoSessionOpened asserts a refusal opened no work session and left no
// abandoned row behind. Every refusal cause must satisfy this: the guard runs
// before the session begins, so a refusal is not an anticipated-but-aborted
// dispatch, it is a dispatch that never started.
func assertNoSessionOpened(t *testing.T, h *redispatchHarness) {
	t.Helper()
	if n := h.beginner.begins(); n != 0 {
		t.Errorf("BeginWorkSession calls = %d, want 0: a refused redispatch must not open a session row", n)
	}
	if n := h.beginner.ends(); n != 0 {
		t.Errorf("EndWorkSession calls = %d, want 0", n)
	}
	if n := h.beginner.abandoned(); n != 0 {
		t.Errorf("abandoned session rows = %d, want 0", n)
	}
}

// recordingRedispatchLifecycle records how many times the task was reopened, so
// the guard tests can assert a refusal touched no state.
type recordingRedispatchLifecycle struct {
	mockLifecycle
	reopenCalls int
}

func (l *recordingRedispatchLifecycle) ReopenForRedispatch(ctx context.Context, taskID, reason, claimant string) error {
	l.reopenCalls++
	return nil
}

// recordingEnqueuer counts submissions; the connection to the live-consumer
// guard is that a refused redispatch must never reach the queue.
type recordingEnqueuer struct {
	guardedExternalFixture
	calls int
}

func (e *recordingEnqueuer) SubmitTask(ctx context.Context, req mcp.EnqueueRequest) error {
	e.calls++
	return nil
}

func (h *redispatchHarness) callRedispatch() *gomcp.CallToolResult {
	h.t.Helper()
	return callDaemonTool(h.t, h.tool, map[string]any{
		"action": "redispatch", "task_id": consumerTestTaskID, "model": "gpt-5",
	})
}

// fakeConsumerLiveness is a TaskConsumerLiveness test double.
type fakeConsumerLiveness struct {
	found    bool
	lastSeen time.Time
	workerID string
	err      error
	provider string
	calls    int
	askedFor string
}

func (f *fakeConsumerLiveness) ProviderName() string {
	if f.provider == "" {
		return "test-provider"
	}
	return f.provider
}

func (f *fakeConsumerLiveness) LastConsumerPulse(ctx context.Context, projectRoot string) (daemonproto.WorkerLivenessResult, error) {
	f.calls++
	f.askedFor = projectRoot
	if f.err != nil {
		return daemonproto.WorkerLivenessResult{}, f.err
	}
	if !f.found {
		return daemonproto.WorkerLivenessResult{ProjectRoot: projectRoot}, nil
	}
	seen := f.lastSeen
	return daemonproto.WorkerLivenessResult{ProjectRoot: projectRoot, WorkerID: f.workerID, LastSeen: &seen, Found: true}, nil
}

// TestRedispatchRefused_NoLiveConsumer asserts the no-pulse case: refused, the
// message names the missing consumer, and the task is left completely untouched
// (no reopen, no submit) — the refusal happens BEFORE any state change.
func TestRedispatchRefused_NoLiveConsumer(t *testing.T) {
	liveness := &fakeConsumerLiveness{found: false}
	h := newRedispatchHarness(t, liveness)

	res := h.callRedispatch()
	if !res.IsError {
		t.Fatalf("redispatch with no live consumer returned success; want a refusal")
	}
	msg := daemonResultText(t, res)
	if liveness.askedFor != h.root {
		t.Errorf("liveness was asked about project %q, want the daemon's project %q", liveness.askedFor, h.root)
	}
	if !strings.Contains(msg, "for project "+h.root+" ") {
		t.Errorf("refusal message = %q, want it to name the project %q", msg, h.root)
	}
	if !strings.Contains(msg, "no worker daemon is draining the task queue") {
		t.Errorf("refusal message = %q, want it to name the missing consumer", msg)
	}
	if !strings.Contains(msg, "never") {
		t.Errorf("refusal message = %q, want it to say the consumer was never seen", msg)
	}
	if !strings.Contains(msg, "test-provider") {
		t.Errorf("refusal message = %q, want it to name the daemon provider", msg)
	}
	if h.lifecycle.reopenCalls != 0 {
		t.Errorf("ReopenForRedispatch calls = %d, want 0 (a refusal must not touch task state)", h.lifecycle.reopenCalls)
	}
	if h.submit.calls != 0 {
		t.Errorf("SubmitTask calls = %d, want 0", h.submit.calls)
	}
	assertNoSessionOpened(t, h)
}

// TestRedispatchRefused_StaleConsumer asserts a pulse older than the staleness
// threshold is refused, with the age named.
func TestRedispatchRefused_StaleConsumer(t *testing.T) {
	h := newRedispatchHarness(t, &fakeConsumerLiveness{
		found:    true,
		lastSeen: time.Now().Add(-30 * time.Minute),
	})

	res := h.callRedispatch()
	if !res.IsError {
		t.Fatalf("redispatch with a stale consumer returned success; want a refusal")
	}
	msg := daemonResultText(t, res)
	if !strings.Contains(msg, "no worker daemon is draining the task queue") {
		t.Errorf("refusal message = %q, want it to name the missing consumer", msg)
	}
	if !strings.Contains(msg, "ago") {
		t.Errorf("refusal message = %q, want it to report the pulse age", msg)
	}
	if !strings.Contains(msg, "test-provider") {
		t.Errorf("refusal message = %q, want it to name the daemon provider", msg)
	}
	if h.lifecycle.reopenCalls != 0 || h.submit.calls != 0 {
		t.Errorf("reopen=%d submit=%d, want 0 and 0", h.lifecycle.reopenCalls, h.submit.calls)
	}
	assertNoSessionOpened(t, h)
}

// TestRedispatchAllowed_FreshConsumer asserts a fresh pulse lets redispatch
// proceed through the normal path. This is the session POSITIVE CONTROL: the
// accepted path DOES open exactly one session and must not immediately abandon
// it (the session stays active across the new dispatch).
func TestRedispatchAllowed_FreshConsumer(t *testing.T) {
	h := newRedispatchHarness(t, &fakeConsumerLiveness{
		found:    true,
		lastSeen: time.Now().Add(-time.Minute),
	})

	res := h.callRedispatch()
	if res.IsError {
		t.Fatalf("redispatch with a fresh consumer was refused: %s", daemonResultText(t, res))
	}
	if h.lifecycle.reopenCalls != 1 {
		t.Errorf("ReopenForRedispatch calls = %d, want 1", h.lifecycle.reopenCalls)
	}
	if h.submit.calls != 1 {
		t.Errorf("SubmitTask calls = %d, want 1", h.submit.calls)
	}
	if n := h.beginner.begins(); n != 1 {
		t.Errorf("BeginWorkSession calls = %d, want exactly 1 on an accepted redispatch", n)
	}
	if n := h.beginner.abandoned(); n != 0 {
		t.Errorf("abandoned session rows = %d, want 0: an accepted redispatch leaves its session active", n)
	}
}

// TestRedispatchRefused_LivenessReadErrors asserts a read failure REFUSES and
// says liveness was unavailable rather than "no consumer" (the cause matters to
// an operator: one is fixable by starting a worker, the other is a bug).
func TestRedispatchRefused_LivenessReadErrors(t *testing.T) {
	h := newRedispatchHarness(t, &fakeConsumerLiveness{err: errors.New("dial tcp: connection refused")})

	res := h.callRedispatch()
	if !res.IsError {
		t.Fatalf("redispatch with a liveness read error returned success; want a refusal")
	}
	msg := daemonResultText(t, res)
	if !strings.Contains(msg, "no worker daemon is draining the task queue") {
		t.Errorf("refusal message = %q, want it to name the missing consumer", msg)
	}
	if !strings.Contains(msg, "liveness unavailable") {
		t.Errorf("refusal message = %q, want it to report liveness as unavailable", msg)
	}
	if !strings.Contains(msg, "test-provider") {
		t.Errorf("refusal message = %q, want it to name the daemon provider", msg)
	}
	if !strings.Contains(msg, "dial tcp: connection refused") {
		t.Errorf("refusal message = %q, want it to carry the underlying error", msg)
	}
	if h.lifecycle.reopenCalls != 0 || h.submit.calls != 0 {
		t.Errorf("reopen=%d submit=%d, want 0 and 0", h.lifecycle.reopenCalls, h.submit.calls)
	}
	assertNoSessionOpened(t, h)
}

// TestRedispatchRefused_ProviderLacksMethod covers the cloud case today: the
// active daemon provider does not serve worker_liveness at all, so its transport
// answers METHOD_NOT_SUPPORTED. There is no capability exemption — a provider
// that cannot answer the read REFUSES every redispatch — and the reason must
// name the provider AND carry the error, so an operator can tell "your provider
// does not support this" apart from "your worker is stopped".
func TestRedispatchRefused_ProviderLacksMethod(t *testing.T) {
	h := newRedispatchHarness(t, &fakeConsumerLiveness{
		provider: "cloud-sdlc",
		err:      errors.New("METHOD_NOT_SUPPORTED: no handler for component=daemon method=worker_liveness"),
	})

	res := h.callRedispatch()
	if !res.IsError {
		t.Fatalf("redispatch under a provider that lacks worker_liveness returned success; want a refusal")
	}
	msg := daemonResultText(t, res)
	if !strings.Contains(msg, "no worker daemon is draining the task queue") {
		t.Errorf("refusal message = %q, want it to name the missing consumer", msg)
	}
	if !strings.Contains(msg, "cloud-sdlc") {
		t.Errorf("refusal message = %q, want it to name the daemon provider", msg)
	}
	if !strings.Contains(msg, "METHOD_NOT_SUPPORTED") {
		t.Errorf("refusal message = %q, want it to carry the error", msg)
	}
	// Starting a worker cannot fix a provider that cannot answer, so the remedy
	// must point at the provider, not at `weft worker start`.
	if strings.Contains(msg, "weft worker start") || !strings.Contains(msg, "must answer worker_liveness") {
		t.Errorf("refusal message = %q, want the provider-must-answer remedy, not the start-a-worker one", msg)
	}
	if h.lifecycle.reopenCalls != 0 || h.submit.calls != 0 {
		t.Errorf("reopen=%d submit=%d, want 0 and 0", h.lifecycle.reopenCalls, h.submit.calls)
	}
	assertNoSessionOpened(t, h)
}

// TestRedispatchRefused_NoClientWired asserts an unwired client REFUSES: the
// fail-closed policy treats "cannot ask" as "no consumer".
func TestRedispatchRefused_NoClientWired(t *testing.T) {
	h := newRedispatchHarness(t, nil)

	res := h.callRedispatch()
	if !res.IsError {
		t.Fatalf("redispatch with no liveness client returned success; want a refusal")
	}
	msg := daemonResultText(t, res)
	if !strings.Contains(msg, "no worker daemon is draining the task queue") {
		t.Errorf("refusal message = %q, want it to name the missing consumer", msg)
	}
	if !strings.Contains(msg, "no liveness client configured") {
		t.Errorf("refusal message = %q, want it to name the missing client", msg)
	}
	if !strings.Contains(msg, "none configured") {
		t.Errorf("refusal message = %q, want it to say no daemon provider is configured", msg)
	}
	if h.lifecycle.reopenCalls != 0 || h.submit.calls != 0 {
		t.Errorf("reopen=%d submit=%d, want 0 and 0", h.lifecycle.reopenCalls, h.submit.calls)
	}
	assertNoSessionOpened(t, h)
}

// TestConsumerPulseStalenessBoundary pins the threshold exactly, on the pure
// predicate so the assertion is deterministic rather than racing the wall
// clock. The bias is conservative: a pulse exactly at the threshold still
// counts as present, and only strictly older is stale.
func TestConsumerPulseStalenessBoundary(t *testing.T) {
	base := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

	if consumerliveness.PulseIsStale(base.Add(-consumerliveness.DefaultStaleAfter), base) {
		t.Errorf("a pulse exactly at the threshold is stale; want present (conservative bias)")
	}
	if !consumerliveness.PulseIsStale(base.Add(-consumerliveness.DefaultStaleAfter-time.Nanosecond), base) {
		t.Errorf("a pulse one nanosecond past the threshold is not stale; want stale")
	}
	if consumerliveness.PulseIsStale(base, base) {
		t.Errorf("a fresh pulse is stale")
	}
}

// TestRedispatchConsumerWellInsideWindowIsAllowed is the harness-level
// counterpart: a pulse well inside the window is accepted.
func TestRedispatchConsumerWellInsideWindowIsAllowed(t *testing.T) {
	h := newRedispatchHarness(t, &fakeConsumerLiveness{
		found:    true,
		lastSeen: time.Now().Add(-consumerliveness.DefaultStaleAfter / 2),
	})
	if res := h.callRedispatch(); res.IsError {
		t.Errorf("a pulse well inside the window was refused: %s", daemonResultText(t, res))
	}
}

// TestRedispatchRefused_NoProjectRoot asserts that a daemon tool with no project
// root refuses redispatch up front and says so, instead of asking the provider
// about an empty project (which it cannot answer) and printing an empty name.
func TestRedispatchRefused_NoProjectRoot(t *testing.T) {
	liveness := &fakeConsumerLiveness{found: true, lastSeen: time.Now()}
	h := newRedispatchHarnessWithRoot(t, liveness, "")

	res := h.callRedispatch()
	if !res.IsError {
		t.Fatalf("redispatch with no project root returned success; want a refusal")
	}
	msg := daemonResultText(t, res)
	if !strings.Contains(msg, "no project root configured") {
		t.Errorf("refusal message = %q, want it to say no project root is configured", msg)
	}
	if strings.Contains(msg, "for project  ") {
		t.Errorf("refusal message = %q prints an empty project name", msg)
	}
	if liveness.calls != 0 {
		t.Errorf("liveness was asked %d time(s) with no project root; want 0", liveness.calls)
	}
	if h.lifecycle.reopenCalls != 0 || h.submit.calls != 0 {
		t.Errorf("reopen=%d submit=%d, want 0 and 0", h.lifecycle.reopenCalls, h.submit.calls)
	}
	assertNoSessionOpened(t, h)
}

// TestRedispatchConsumerHonorsInjectedPolicy pins AC2 on the GATE: the staleness
// threshold and the clock are injectable, so a pulse that is old by the
// production 10m default is still ADMITTED under a longer injected window, and a
// pulse that is fresh by the default is REFUSED under a shorter one. The clock is
// pinned too, so the verdict is deterministic rather than racing the wall clock.
func TestRedispatchConsumerHonorsInjectedPolicy(t *testing.T) {
	base := time.Date(2026, 10, 2, 20, 58, 5, 0, time.UTC)

	t.Run("longer window admits an otherwise-stale pulse", func(t *testing.T) {
		// 30m old: stale under the 10m default, live under a 1h injected window.
		h := newRedispatchHarnessWithPolicy(t,
			&fakeConsumerLiveness{found: true, lastSeen: base.Add(-30 * time.Minute)},
			consumerTestProjectRoot,
			consumerliveness.Policy{StaleAfter: time.Hour, Now: func() time.Time { return base }},
		)
		if res := h.callRedispatch(); res.IsError {
			t.Errorf("a pulse 30m old was refused under a 1h injected window: %s", daemonResultText(t, res))
		}
	})

	t.Run("shorter window refuses an otherwise-live pulse", func(t *testing.T) {
		// 1s old: live under the 10m default, stale under a 500ms injected window.
		h := newRedispatchHarnessWithPolicy(t,
			&fakeConsumerLiveness{found: true, lastSeen: base.Add(-time.Second)},
			consumerTestProjectRoot,
			consumerliveness.Policy{StaleAfter: 500 * time.Millisecond, Now: func() time.Time { return base }},
		)
		res := h.callRedispatch()
		if !res.IsError {
			t.Fatalf("a pulse 1s old was admitted under a 500ms injected window; want a refusal")
		}
		if !strings.Contains(daemonResultText(t, res), "no worker daemon is draining") {
			t.Errorf("refusal message = %q, want the stale-consumer refusal", daemonResultText(t, res))
		}
	})
}

// TestConsumerLivenessPolicyZeroValueIsProduction pins that the zero policy
// decomposes exactly the existing exported constant and predicate, so the
// injectable policy adds no second threshold value.
func TestConsumerLivenessPolicyZeroValueIsProduction(t *testing.T) {
	var policy consumerliveness.Policy
	if got := policy.EffectiveStaleAfter(); got != consumerliveness.DefaultStaleAfter {
		t.Errorf("zero policy EffectiveStaleAfter = %v, want DispatchConsumerStaleAfter %v", got, consumerliveness.DefaultStaleAfter)
	}
	base := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	atThreshold := consumerliveness.Policy{StaleAfter: consumerliveness.DefaultStaleAfter, Now: func() time.Time { return base }}
	if atThreshold.IsStale(base.Add(-consumerliveness.DefaultStaleAfter)) {
		t.Errorf("a pulse exactly at the threshold is stale under the policy; want present (strict >)")
	}
	if !atThreshold.IsStale(base.Add(-consumerliveness.DefaultStaleAfter - time.Nanosecond)) {
		t.Errorf("a pulse one nanosecond past the threshold is not stale under the policy; want stale")
	}
}
