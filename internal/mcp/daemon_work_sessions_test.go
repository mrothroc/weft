package mcp

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeBeginner is a record/replay WorkSessionBeginner for unit tests.
// Concurrency-safe so tests that run dispatchOnce on a goroutine can
// observe begin/end calls without races.
type fakeBeginner struct {
	beginCalls atomic.Int32
	endCalls   atomic.Int32
	lastBegin  atomic.Pointer[WorkSessionBegin]
	lastEnd    atomic.Value // string
	lastEndID  atomic.Value // string
	idPrefix   string
	beginErr   error
	endErr     error
	nextID     atomic.Int64
}

func (f *fakeBeginner) BeginWorkSession(_ context.Context, p WorkSessionBegin) (*WorkSessionRecord, error) {
	f.beginCalls.Add(1)
	pCopy := p
	f.lastBegin.Store(&pCopy)
	if f.beginErr != nil {
		return nil, f.beginErr
	}
	prefix := f.idPrefix
	if prefix == "" {
		prefix = "sess"
	}
	n := f.nextID.Add(1)
	id := prefix + "-" + formatInt(n)
	return &WorkSessionRecord{ID: id}, nil
}

func (f *fakeBeginner) EndWorkSession(_ context.Context, id string, status string) error {
	f.endCalls.Add(1)
	f.lastEnd.Store(status)
	f.lastEndID.Store(id)
	if f.endErr != nil {
		return f.endErr
	}
	return nil
}

func formatInt(n int64) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func TestBeginSessionIfAvailable_NilBeginnerNoOp(t *testing.T) {
	sess, err := beginSessionIfAvailable(context.Background(), nil, WorkSessionBegin{
		AgentID:         WorkSessionAgentEnqueue,
		TaskID:          "t-1",
		ExecutionSource: WorkSessionSourceEnqueue,
	})
	if err != nil {
		t.Fatalf("nil beginner should not error: %v", err)
	}
	if sess != nil {
		t.Fatalf("nil beginner should return nil session, got %+v", sess)
	}
}

func TestBeginSessionIfAvailable_RealBeginnerReturnsSession(t *testing.T) {
	fb := &fakeBeginner{}
	sess, err := beginSessionIfAvailable(context.Background(), fb, WorkSessionBegin{
		AgentID:         WorkSessionAgentEnqueue,
		TaskID:          "task",
		ExecutionSource: WorkSessionSourceEnqueue,
		RepoRoot:        "/tmp/repo",
	})
	if err != nil {
		t.Fatalf("BeginSessionIfAvailable: %v", err)
	}
	if sess == nil {
		t.Fatal("expected non-nil session")
	}
	if sess.ID == "" {
		t.Error("expected non-empty session ID")
	}
	if fb.beginCalls.Load() != 1 {
		t.Errorf("BeginCalls = %d, want 1", fb.beginCalls.Load())
	}
	last := fb.lastBegin.Load()
	if last == nil {
		t.Fatal("BeginWorkSession input was not recorded")
		return
	}
	if last.AgentID != WorkSessionAgentEnqueue {
		t.Errorf("AgentID = %q, want %q", last.AgentID, WorkSessionAgentEnqueue)
	}
	if last.RepoRoot != "/tmp/repo" {
		t.Errorf("RepoRoot lost in passthrough, got %+v", last)
	}
}

func TestBeginSessionIfAvailable_PropagatesError(t *testing.T) {
	want := errors.New("storage offline")
	fb := &fakeBeginner{beginErr: want}
	sess, err := beginSessionIfAvailable(context.Background(), fb, WorkSessionBegin{
		AgentID:         WorkSessionAgentEnqueue,
		TaskID:          "t-1",
		ExecutionSource: WorkSessionSourceEnqueue,
	})
	if err == nil {
		t.Fatal("expected error from underlying beginner")
	}
	if !errors.Is(err, want) {
		t.Errorf("error chain does not wrap underlying: %v", err)
	}
	if sess != nil {
		t.Errorf("expected nil session on error, got %+v", sess)
	}
}

func TestEndSessionIfAvailable_NilSafe(t *testing.T) {
	// No beginner: no-op.
	endSessionIfAvailable(context.Background(), nil, "anything", WorkSessionStatusEnded)
	// Empty session id: no-op even with a beginner.
	fb := &fakeBeginner{}
	endSessionIfAvailable(context.Background(), fb, "", WorkSessionStatusEnded)
	if fb.endCalls.Load() != 0 {
		t.Errorf("EndCalls = %d, want 0 (empty id should skip)", fb.endCalls.Load())
	}
}

func TestEndSessionIfAvailable_CallsBackend(t *testing.T) {
	fb := &fakeBeginner{}
	endSessionIfAvailable(context.Background(), fb, "sess-42", WorkSessionStatusAbandoned)
	if fb.endCalls.Load() != 1 {
		t.Fatalf("EndCalls = %d, want 1", fb.endCalls.Load())
	}
	if got := fb.lastEndID.Load(); got != "sess-42" {
		t.Errorf("lastEndID = %v, want sess-42", got)
	}
	if last, _ := fb.lastEnd.Load().(string); last != WorkSessionStatusAbandoned {
		t.Errorf("Status lost in passthrough, got %+v", last)
	}
}

func TestEndSessionIfAvailable_SwallowsBackendError(t *testing.T) {
	// End-time failures should be logged, not returned — the work outcome
	// must not be masked by an end-of-session bookkeeping failure.
	fb := &fakeBeginner{endErr: errors.New("write failed")}
	endSessionIfAvailable(context.Background(), fb, "sess-x", WorkSessionStatusEnded)
	if fb.endCalls.Load() != 1 {
		t.Errorf("EndCalls = %d, want 1 (call still happens)", fb.endCalls.Load())
	}
}

func TestFormatDispatchBlocked_NoPrimers_UsesReason(t *testing.T) {
	got := formatDispatchBlocked(PrerequisiteResult{
		MayBegin: false,
		Reason:   "primer not yet attached",
	})
	if !strings.Contains(got, "dispatch blocked") {
		t.Errorf("missing 'dispatch blocked' prefix in %q", got)
	}
	if !strings.Contains(got, "primer not yet attached") {
		t.Errorf("missing reason in %q", got)
	}
}

func TestFormatDispatchBlocked_NoPrimers_NoReason_UsesDefault(t *testing.T) {
	got := formatDispatchBlocked(PrerequisiteResult{MayBegin: false})
	if !strings.Contains(got, "dispatch blocked") {
		t.Errorf("missing prefix in %q", got)
	}
	if !strings.Contains(got, "prerequisite policy rejected dispatch") {
		t.Errorf("missing default reason in %q", got)
	}
}

func TestFormatDispatchBlocked_SortsPrimersDeterministically(t *testing.T) {
	// Two calls with the same input in different orders must produce the
	// same output — the sort makes snapshot-style tests stable.
	a := PrerequisiteResult{
		MayBegin: false,
		Reason:   "needs primers",
		RequiredPrimers: []PrimerRef{
			{Type: "spec", State: "approved"},
			{Type: "design", State: "approved"},
		},
	}
	b := PrerequisiteResult{
		MayBegin: false,
		Reason:   "needs primers",
		RequiredPrimers: []PrimerRef{
			{Type: "design", State: "approved"},
			{Type: "spec", State: "approved"},
		},
	}
	if formatDispatchBlocked(a) != formatDispatchBlocked(b) {
		t.Errorf("output is order-sensitive:\n a = %q\n b = %q",
			formatDispatchBlocked(a), formatDispatchBlocked(b))
	}
}

func TestFormatDispatchBlocked_RendersAllPrimers(t *testing.T) {
	got := formatDispatchBlocked(PrerequisiteResult{
		MayBegin: false,
		Reason:   "two artifacts required",
		RequiredPrimers: []PrimerRef{
			{Type: "design", State: "approved"},
			{Type: "spec", State: "ratified"},
		},
	})
	if !strings.Contains(got, "type=design state=approved") {
		t.Errorf("missing first primer in %q", got)
	}
	if !strings.Contains(got, "type=spec state=ratified") {
		t.Errorf("missing second primer in %q", got)
	}
	if !strings.Contains(got, "two artifacts required") {
		t.Errorf("missing reason in %q", got)
	}
}

func TestFormatDispatchBlocked_OpaqueTypeAndState(t *testing.T) {
	// Trick-test: rename "design" to "lab_notebook" and "approved" to
	// "signed_off". The rendering must reflect the new names verbatim
	// without any string-equality branch in core.
	got := formatDispatchBlocked(PrerequisiteResult{
		MayBegin: false,
		Reason:   "lab notebook needs sign-off",
		RequiredPrimers: []PrimerRef{
			{Type: "lab_notebook", State: "signed_off"},
		},
	})
	if !strings.Contains(got, "type=lab_notebook state=signed_off") {
		t.Errorf("trick test failed — Type/State should pass through opaquely, got %q", got)
	}
}

func TestNewDaemonToolWithDeps_WiresWorkSessionBeginnerAndPrerequisitePolicy(t *testing.T) {
	tool := &DaemonTool{}
	if tool.provenance.workSessionBeginner != nil {
		t.Errorf("default workSessionBeginner should be nil, got %T", tool.provenance.workSessionBeginner)
	}
	if tool.provenance.prerequisitePolicy != nil {
		t.Errorf("default prerequisitePolicy should be nil, got %T", tool.provenance.prerequisitePolicy)
	}
	fb := &fakeBeginner{}
	called := false
	tool = NewDaemonToolWithDeps(nil, DaemonToolDeps{
		WorkSessionBeginner: fb,
		PrerequisitePolicy: func(_ context.Context, _ DispatchTask, _ bool) (PrerequisiteResult, error) {
			called = true
			return PrerequisiteResult{MayBegin: true}, nil
		},
	})
	if tool.provenance.workSessionBeginner != fb {
		t.Error("NewDaemonToolWithDeps did not stash the beginner")
	}
	if tool.provenance.prerequisitePolicy == nil {
		t.Fatal("NewDaemonToolWithDeps did not stash the policy")
	}
	if _, err := tool.provenance.prerequisitePolicy(context.Background(), DispatchTask{ID: "task-1"}, false); err != nil {
		t.Fatalf("invoking stashed policy failed: %v", err)
	}
	if !called {
		t.Error("policy closure was not invoked through the stashed pointer")
	}
}
