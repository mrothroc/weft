// Tests for Handler.ApplyReviewTransition + supporting interfaces
// introduced when the review-transition shared handler was extracted.
//
// What this proves:
//   - APPROVED with design updater that succeeds: task transitioner fires
//   - APPROVED with design updater that fails: task transitioner does
//     NOT fire (gated by construction). Both modes get this
//     gating ordering because the shared handler owns the sequencing.
//   - NEEDS_REVISION with design updater no-op (current==target): task
//     transitioner still fires (no-op on the design side is not a
//     failure)
//   - decisions without a defined transition (ESCALATE / unknown) do
//     not call either updater
//   - missing DesignReader: handler refuses with ErrInvalid (defensive)
//   - missing DesignStatusUpdater or TaskTransitioner: handler runs the
//     side it has and reports the omitted side cleanly
//
// Mirrors the sharedtasks.TransitionCheck closure precedent and
// the CreateFunc precedent: the gate-coupled side effects live
// in adapter-supplied closures while the shared handler owns the
// sequencing + decision-to-status mapping.

package designs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// ---- in-memory fakes ---------------------------------------------------

// fakeDesignReader satisfies DesignReader for tests. Stores a single
// "current" design per task; absent task returns ErrNotFound.
type fakeDesignReader struct {
	mu        sync.Mutex
	byTask    map[string]*Design
	getErr    error
	callCount int
}

func newFakeDesignReader() *fakeDesignReader {
	return &fakeDesignReader{byTask: map[string]*Design{}}
}

func (r *fakeDesignReader) GetDesignByTaskID(_ context.Context, taskID string) (*Design, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.callCount++
	if r.getErr != nil {
		return nil, r.getErr
	}
	d, ok := r.byTask[taskID]
	if !ok {
		return nil, ErrNotFound
	}
	out := *d
	return &out, nil
}

// fakeDesignStatusUpdater records calls and can be configured to fail.
type fakeDesignStatusUpdater struct {
	mu      sync.Mutex
	calls   []designStatusUpdateCall
	failErr error
}

type designStatusUpdateCall struct {
	TaskID     string
	FromStatus string
	ToStatus   string
	Approver   string
}

func (u *fakeDesignStatusUpdater) UpdateDesignStatus(_ context.Context, taskID, fromStatus, toStatus, approver string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, designStatusUpdateCall{
		TaskID:     taskID,
		FromStatus: fromStatus,
		ToStatus:   toStatus,
		Approver:   approver,
	})
	return u.failErr
}

// fakeTaskTransitioner records the (taskID, decision) calls the handler
// makes after a successful design status update.
type fakeTaskTransitioner struct {
	mu      sync.Mutex
	calls   []taskTransitionCall
	failErr error
}

type taskTransitionCall struct {
	TaskID   string
	Decision string
}

func (t *fakeTaskTransitioner) TransitionTaskAfterReview(_ context.Context, taskID, decision string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls = append(t.calls, taskTransitionCall{TaskID: taskID, Decision: decision})
	return t.failErr
}

type fakeReportingTaskTransitioner struct {
	fakeTaskTransitioner
	reportedCalls []taskTransitionCall
	transition    string
}

func (t *fakeReportingTaskTransitioner) TransitionTaskAfterReviewReporting(_ context.Context, taskID, decision string) (string, error) {
	t.reportedCalls = append(t.reportedCalls, taskTransitionCall{TaskID: taskID, Decision: decision})
	return t.transition, t.failErr
}

func TestApplyReviewTransition_ReportingNoOp(t *testing.T) {
	reader := newFakeDesignReader()
	reader.seedDraftDesign("task-1")
	tt := &fakeReportingTaskTransitioner{}
	h := &Handler{DesignReader: reader, DesignUpdater: &fakeDesignStatusUpdater{}, TaskTransitions: tt}
	res, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{TaskID: "task-1", Decision: "APPROVED"})
	if err != nil {
		t.Fatalf("ApplyReviewTransition: %v", err)
	}
	if res.TaskTransitionApplied {
		t.Fatal("TaskTransitionApplied = true for a deliberate task no-op")
	}
	if !res.TaskTransitionReported || res.TaskTransition != "" {
		t.Errorf("expected an empty task transition report, got %+v", res)
	}
	wantCall := taskTransitionCall{TaskID: "task-1", Decision: "APPROVED"}
	if len(tt.calls) != 0 || len(tt.reportedCalls) != 1 || tt.reportedCalls[0] != wantCall {
		t.Errorf("expected only a reporting call with %+v, got legacy %v and reporting %v", wantCall, tt.calls, tt.reportedCalls)
	}
}

func TestApplyReviewTransition_Reporting(t *testing.T) {
	for _, tc := range []struct {
		name        string
		decision    string
		transition  string
		designError error
		taskError   error
		wantDesign  bool
	}{
		{name: "approved", decision: "APPROVED", transition: "design_ready -> ready_for_implementation", wantDesign: true},
		{name: "design failure", decision: "APPROVED", designError: errors.New("design update failed")},
		{name: "needs revision", decision: "NEEDS_REVISION", transition: "design_ready -> needs_design"},
		{name: "partial path", decision: "APPROVED", transition: "needs_design -> design_ready", taskError: errors.New("second hop failed"), wantDesign: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := newFakeDesignReader()
			reader.seedDraftDesign("task-1")
			du := &fakeDesignStatusUpdater{failErr: tc.designError}
			tt := &fakeReportingTaskTransitioner{transition: tc.transition}
			tt.failErr = tc.taskError
			h := &Handler{DesignReader: reader, DesignUpdater: du, TaskTransitions: tt}

			res, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{TaskID: "task-1", Decision: tc.decision})
			if err != nil {
				t.Fatalf("ApplyReviewTransition: %v", err)
			}
			if res.DesignTransitionApplied != tc.wantDesign || !errors.Is(res.DesignTransitionError, tc.designError) {
				t.Errorf("unexpected design result: %+v", res)
			}
			if tc.decision == "NEEDS_REVISION" && len(du.calls) != 0 {
				t.Errorf("revision called design updater: %v", du.calls)
			}
			wantReport := tc.designError == nil
			if res.TaskTransitionReported != wantReport || res.TaskTransitionApplied != (tc.transition != "") || res.TaskTransition != tc.transition {
				t.Errorf("unexpected task result: %+v", res)
			}
			if len(tt.calls) != 0 || (len(tt.reportedCalls) != 0) != wantReport {
				t.Errorf("unexpected task calls: legacy %v, reporting %v", tt.calls, tt.reportedCalls)
			}
		})
	}
}

// helper: a Handler wired with all three optional review-transition
// dependencies for tests that want the full pipeline.
func newReviewTransitionHandler(reader *fakeDesignReader, du *fakeDesignStatusUpdater, tt *fakeTaskTransitioner) *Handler {
	return &Handler{
		DesignReader:    reader,
		DesignUpdater:   du,
		TaskTransitions: tt,
	}
}

// seedDraftDesign loads a draft design row into the reader fixture.
func (r *fakeDesignReader) seedDraftDesign(taskID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byTask[taskID] = &Design{ID: "d-" + taskID, TaskID: taskID, Status: "draft"}
}

// ============================ happy path: APPROVED ============================

func TestApplyReviewTransition_Approved_DesignSucceedsThenTaskFires(t *testing.T) {
	reader := newFakeDesignReader()
	reader.seedDraftDesign("task-1")
	du := &fakeDesignStatusUpdater{}
	tt := &fakeTaskTransitioner{}
	h := newReviewTransitionHandler(reader, du, tt)

	res, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "APPROVED",
	})
	if err != nil {
		t.Fatalf("ApplyReviewTransition: %v", err)
	}
	if res == nil {
		t.Fatal("result should not be nil")
	}
	if !res.DesignTransitionApplied {
		t.Error("DesignTransitionApplied should be true")
	}
	if !res.TaskTransitionApplied {
		t.Error("TaskTransitionApplied should be true")
	}
	if res.TaskTransitionReported || res.TaskTransition != "" {
		t.Errorf("legacy transitioner should leave reporting fields empty: %+v", res)
	}
	if res.DesignTransition != "draft -> approved" {
		t.Errorf("DesignTransition: got %q, want %q", res.DesignTransition, "draft -> approved")
	}
	if len(du.calls) != 1 {
		t.Fatalf("expected 1 design status update, got %d", len(du.calls))
	}
	if du.calls[0].ToStatus != "approved" {
		t.Errorf("design ToStatus: got %q, want %q", du.calls[0].ToStatus, "approved")
	}
	if du.calls[0].Approver == "" {
		t.Error("APPROVED decision should set an approver")
	}
	if len(tt.calls) != 1 {
		t.Fatalf("expected 1 task transition, got %d", len(tt.calls))
	}
	if tt.calls[0].Decision != "APPROVED" {
		t.Errorf("task transition decision: got %q, want APPROVED", tt.calls[0].Decision)
	}
}

// ============================ design-fails gating ============================

func TestApplyReviewTransition_Approved_DesignFails_TaskDoesNotFire_ClosesSB3(t *testing.T) {
	// THE PRIMARY DIVERGENCE CLOSURE TEST: task must not advance when design update fails.
	//
	// Before the shared handler was introduced, cloud's autoTransitionDesignStatusAfterReview
	// updated the design status and then UNCONDITIONALLY called
	// autoTransitionAfterReview to advance the task. Even when the
	// design status update failed (logged + swallowed), the task still
	// moved to ready_for_implementation. Local gated the task
	// transition behind the design transition succeeding.
	//
	// With the shared handler owning the sequencing, BOTH modes route
	// through this same gated path and the task transition does NOT
	// fire when the design transition fails. Closed by construction:
	// there is no cloud-only ungated path any more.
	reader := newFakeDesignReader()
	reader.seedDraftDesign("task-1")
	du := &fakeDesignStatusUpdater{failErr: errors.New("simulated design store failure")}
	tt := &fakeTaskTransitioner{}
	h := newReviewTransitionHandler(reader, du, tt)

	res, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "APPROVED",
	})
	// The handler reports the design transition failure as a non-fatal
	// outcome (caller logs + continues with the review response); the
	// post-condition we MUST hold is task transitioner not invoked.
	if err != nil {
		t.Fatalf("ApplyReviewTransition should return nil error and report the failure in result; got %v", err)
	}
	if res.DesignTransitionApplied {
		t.Error("DesignTransitionApplied must be false when the updater failed")
	}
	if res.TaskTransitionApplied {
		t.Error("TaskTransitionApplied MUST be false when the design transition failed")
	}
	if res.DesignTransitionError == nil {
		t.Error("DesignTransitionError should surface the simulated failure")
	}
	if len(tt.calls) != 0 {
		t.Errorf("task transitioner MUST NOT be called when design transition fails; saw %v", tt.calls)
	}
}

// ============================ NEEDS_REVISION ============================

func TestApplyReviewTransition_NeedsRevision_NoDesignTransitionButTaskFires(t *testing.T) {
	// NEEDS_REVISION does not change the design status (per the cloud
	// switch at autoTransitionDesignStatusAfterReview: default branch
	// returns "" when decision is not APPROVED/REJECTED/CRITICAL).
	// But the TASK status moves to needs_design. The handler must call
	// the task transitioner WITHOUT calling the design updater.
	reader := newFakeDesignReader()
	reader.seedDraftDesign("task-1")
	du := &fakeDesignStatusUpdater{}
	tt := &fakeTaskTransitioner{}
	h := newReviewTransitionHandler(reader, du, tt)

	res, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "NEEDS_REVISION",
	})
	if err != nil {
		t.Fatalf("ApplyReviewTransition: %v", err)
	}
	if res.DesignTransitionApplied {
		t.Error("DesignTransitionApplied should be false for NEEDS_REVISION")
	}
	if !res.TaskTransitionApplied {
		t.Error("TaskTransitionApplied should be true for NEEDS_REVISION")
	}
	if len(du.calls) != 0 {
		t.Errorf("design updater should not be called for NEEDS_REVISION; saw %v", du.calls)
	}
	if len(tt.calls) != 1 {
		t.Fatalf("expected 1 task transition, got %d", len(tt.calls))
	}
}

// ============================ REJECTED ============================

func TestApplyReviewTransition_Rejected_DesignTransitionsButNoTaskTransition(t *testing.T) {
	// REJECTED / CRITICAL_ISSUES update the design status to rejected
	// but do NOT advance the task (the cloud switch returns "" for the
	// task transition default branch when decision is REJECTED).
	reader := newFakeDesignReader()
	reader.seedDraftDesign("task-1")
	du := &fakeDesignStatusUpdater{}
	tt := &fakeTaskTransitioner{}
	h := newReviewTransitionHandler(reader, du, tt)

	res, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "REJECTED",
	})
	if err != nil {
		t.Fatalf("ApplyReviewTransition: %v", err)
	}
	if !res.DesignTransitionApplied {
		t.Error("DesignTransitionApplied should be true for REJECTED")
	}
	if res.TaskTransitionApplied {
		t.Error("TaskTransitionApplied should be false for REJECTED")
	}
	if len(du.calls) != 1 {
		t.Fatalf("expected 1 design status update, got %d", len(du.calls))
	}
	if du.calls[0].ToStatus != "rejected" {
		t.Errorf("design ToStatus: got %q, want %q", du.calls[0].ToStatus, "rejected")
	}
	if len(tt.calls) != 0 {
		t.Errorf("task transitioner MUST NOT be called for REJECTED; saw %v", tt.calls)
	}
}

func TestApplyReviewTransition_CriticalIssues_TreatedAsRejected(t *testing.T) {
	reader := newFakeDesignReader()
	reader.seedDraftDesign("task-1")
	du := &fakeDesignStatusUpdater{}
	tt := &fakeTaskTransitioner{}
	h := newReviewTransitionHandler(reader, du, tt)

	_, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "CRITICAL_ISSUES",
	})
	if err != nil {
		t.Fatalf("ApplyReviewTransition: %v", err)
	}
	if len(du.calls) != 1 || du.calls[0].ToStatus != "rejected" {
		t.Errorf("CRITICAL_ISSUES should map to design rejected; saw %v", du.calls)
	}
}

// ============================ no-op decisions ============================

func TestApplyReviewTransition_Escalate_NoUpdatesAtAll(t *testing.T) {
	reader := newFakeDesignReader()
	reader.seedDraftDesign("task-1")
	du := &fakeDesignStatusUpdater{}
	tt := &fakeTaskTransitioner{}
	h := newReviewTransitionHandler(reader, du, tt)

	res, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "ESCALATE",
	})
	if err != nil {
		t.Fatalf("ApplyReviewTransition: %v", err)
	}
	if res.DesignTransitionApplied || res.TaskTransitionApplied {
		t.Errorf("ESCALATE should not apply any transition; result=%+v", res)
	}
	if len(du.calls) != 0 || len(tt.calls) != 0 {
		t.Errorf("ESCALATE should not call any updater; design=%v task=%v", du.calls, tt.calls)
	}
}

func TestApplyReviewTransition_UnknownDecision_NoUpdatesAtAll(t *testing.T) {
	reader := newFakeDesignReader()
	reader.seedDraftDesign("task-1")
	du := &fakeDesignStatusUpdater{}
	tt := &fakeTaskTransitioner{}
	h := newReviewTransitionHandler(reader, du, tt)

	_, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "WHATEVER",
	})
	if err != nil {
		t.Fatalf("ApplyReviewTransition: %v", err)
	}
	if len(du.calls) != 0 || len(tt.calls) != 0 {
		t.Errorf("unknown decision should be a no-op; design=%v task=%v", du.calls, tt.calls)
	}
}

func TestApplyReviewTransition_LowercaseDecision_NormalizedAndApplied(t *testing.T) {
	// The decision string the AI returns is case-insensitive — both
	// adapters today ToUpper before switching. The shared handler
	// preserves that invariant so callers do not have to pre-normalize.
	reader := newFakeDesignReader()
	reader.seedDraftDesign("task-1")
	du := &fakeDesignStatusUpdater{}
	tt := &fakeTaskTransitioner{}
	h := newReviewTransitionHandler(reader, du, tt)

	res, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "approved",
	})
	if err != nil {
		t.Fatalf("ApplyReviewTransition: %v", err)
	}
	if !res.DesignTransitionApplied || !res.TaskTransitionApplied {
		t.Errorf("lowercase 'approved' should be normalized; result=%+v", res)
	}
}

// ============================ skipping logic ============================

func TestApplyReviewTransition_SameStatusSkipsDesignUpdater(t *testing.T) {
	// When the current design status equals the target status, the
	// design updater should NOT be called
	// (mirrors the cloud-side same-status early-return behavior where if fromStatus == targetStatus the update is skipped).
	// The task transitioner still runs because the design is already where it
	// needs to be.
	reader := newFakeDesignReader()
	reader.mu.Lock()
	reader.byTask["task-1"] = &Design{ID: "d-task-1", TaskID: "task-1", Status: "approved"}
	reader.mu.Unlock()
	du := &fakeDesignStatusUpdater{}
	tt := &fakeTaskTransitioner{}
	h := newReviewTransitionHandler(reader, du, tt)

	res, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "APPROVED",
	})
	if err != nil {
		t.Fatalf("ApplyReviewTransition: %v", err)
	}
	if res.DesignTransitionApplied {
		t.Error("design update should be skipped when already at target status")
	}
	if !res.TaskTransitionApplied {
		t.Error("task transition should still fire when design is already at target status")
	}
	if len(du.calls) != 0 {
		t.Errorf("design updater should not be called for no-op transition; saw %v", du.calls)
	}
	if len(tt.calls) != 1 {
		t.Fatalf("expected 1 task transition, got %d", len(tt.calls))
	}
}

// ============================ optional dependencies ============================

func TestApplyReviewTransition_MissingDesignReader_Refused(t *testing.T) {
	h := &Handler{
		DesignUpdater:   &fakeDesignStatusUpdater{},
		TaskTransitions: &fakeTaskTransitioner{},
	}
	_, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "APPROVED",
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for missing DesignReader, got %v", err)
	}
}

func TestApplyReviewTransition_MissingTaskID_Refused(t *testing.T) {
	reader := newFakeDesignReader()
	h := newReviewTransitionHandler(reader, &fakeDesignStatusUpdater{}, &fakeTaskTransitioner{})
	_, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		Decision: "APPROVED",
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty TaskID, got %v", err)
	}
}

func TestApplyReviewTransition_MissingDecision_Refused(t *testing.T) {
	reader := newFakeDesignReader()
	h := newReviewTransitionHandler(reader, &fakeDesignStatusUpdater{}, &fakeTaskTransitioner{})
	_, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID: "task-1",
	})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty Decision, got %v", err)
	}
}

func TestApplyReviewTransition_NilDesignUpdater_SkippedNotErrored(t *testing.T) {
	// Adapter that doesn't wire a design status updater should still be
	// able to invoke ApplyReviewTransition — the design side is simply
	// reported as not applied and the task side proceeds (or is
	// skipped if there's no transitioner either). Missing optional
	// collaborators degrade gracefully rather than panicking.
	reader := newFakeDesignReader()
	reader.seedDraftDesign("task-1")
	tt := &fakeTaskTransitioner{}
	h := &Handler{DesignReader: reader, TaskTransitions: tt}

	res, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "APPROVED",
	})
	if err != nil {
		t.Fatalf("ApplyReviewTransition: %v", err)
	}
	if res.DesignTransitionApplied {
		t.Error("DesignTransitionApplied should be false without an updater wired")
	}
	if !res.TaskTransitionApplied {
		t.Error("TaskTransitionApplied should fire when design updater is not wired (no failure to block on)")
	}
	if len(tt.calls) != 1 {
		t.Fatalf("expected 1 task transition, got %d", len(tt.calls))
	}
}

func TestApplyReviewTransition_NilTaskTransitioner_DesignOnly(t *testing.T) {
	reader := newFakeDesignReader()
	reader.seedDraftDesign("task-1")
	du := &fakeDesignStatusUpdater{}
	h := &Handler{DesignReader: reader, DesignUpdater: du}

	res, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "APPROVED",
	})
	if err != nil {
		t.Fatalf("ApplyReviewTransition: %v", err)
	}
	if !res.DesignTransitionApplied {
		t.Error("DesignTransitionApplied should be true")
	}
	if res.TaskTransitionApplied {
		t.Error("TaskTransitionApplied should be false without a transitioner wired")
	}
	if len(du.calls) != 1 {
		t.Fatalf("expected 1 design status update, got %d", len(du.calls))
	}
}

// ============================ design not found ============================

func TestApplyReviewTransition_DesignNotFound_DesignSkippedTaskStillFires(t *testing.T) {
	// When the design doesn't exist (rare but possible — review fired
	// without a stored design), there's no fromStatus to gate on. The
	// design updater is skipped (nothing to update) but the task
	// transition still runs because the review decision is independent
	// of design row existence.
	// Matches cloud-side behavior where a missing design read is logged and returns empty rather than blocking the task transition.
	reader := newFakeDesignReader() // no seed
	du := &fakeDesignStatusUpdater{}
	tt := &fakeTaskTransitioner{}
	h := newReviewTransitionHandler(reader, du, tt)

	res, err := h.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
		TaskID:   "task-1",
		Decision: "APPROVED",
	})
	if err != nil {
		t.Fatalf("ApplyReviewTransition: %v", err)
	}
	if res.DesignTransitionApplied {
		t.Error("design update should not apply when design is missing")
	}
	if !res.TaskTransitionApplied {
		t.Error("task transition should fire even when design row is missing")
	}
}

// ============================ cross-mode equivalence ============================

func TestApplyReviewTransition_CrossModeEquivalence_TwoAdaptersSameSequence(t *testing.T) {
	// The literal-truth equivalence test: two adapters with the same
	// design-updater behavior produce the same sequence of side
	// effects, in the same order. This is the cross-mode behavioral
	// guarantee the shared handler exists to provide.
	for _, tc := range []struct {
		name        string
		designFails bool
		decision    string
		wantDesign  bool
		wantTask    bool
	}{
		{"approved success", false, "APPROVED", true, true},
		{"approved failure design-gate", true, "APPROVED", false, false},
		{"needs revision", false, "NEEDS_REVISION", false, true},
		{"rejected", false, "REJECTED", true, false},
		{"escalate", false, "ESCALATE", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Mode A
			readerA := newFakeDesignReader()
			readerA.seedDraftDesign("task-1")
			duA := &fakeDesignStatusUpdater{}
			if tc.designFails {
				duA.failErr = fmt.Errorf("mode A failure")
			}
			ttA := &fakeTaskTransitioner{}
			hA := newReviewTransitionHandler(readerA, duA, ttA)

			// Mode B
			readerB := newFakeDesignReader()
			readerB.seedDraftDesign("task-1")
			duB := &fakeDesignStatusUpdater{}
			if tc.designFails {
				duB.failErr = fmt.Errorf("mode B failure")
			}
			ttB := &fakeTaskTransitioner{}
			hB := newReviewTransitionHandler(readerB, duB, ttB)

			resA, errA := hA.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
				TaskID:   "task-1",
				Decision: tc.decision,
			})
			resB, errB := hB.ApplyReviewTransition(context.Background(), ApplyReviewTransitionParams{
				TaskID:   "task-1",
				Decision: tc.decision,
			})
			if (errA == nil) != (errB == nil) {
				t.Fatalf("error-presence diverges: A=%v B=%v", errA, errB)
			}
			if resA.DesignTransitionApplied != tc.wantDesign || resB.DesignTransitionApplied != tc.wantDesign {
				t.Errorf("DesignTransitionApplied diverge: A=%v B=%v want=%v", resA.DesignTransitionApplied, resB.DesignTransitionApplied, tc.wantDesign)
			}
			if resA.TaskTransitionApplied != tc.wantTask || resB.TaskTransitionApplied != tc.wantTask {
				t.Errorf("TaskTransitionApplied diverge: A=%v B=%v want=%v", resA.TaskTransitionApplied, resB.TaskTransitionApplied, tc.wantTask)
			}
			if len(duA.calls) != len(duB.calls) {
				t.Errorf("design updater call counts diverge: A=%d B=%d", len(duA.calls), len(duB.calls))
			}
			if len(ttA.calls) != len(ttB.calls) {
				t.Errorf("task transitioner call counts diverge: A=%d B=%d", len(ttA.calls), len(ttB.calls))
			}
		})
	}
}

// ============================ AssembleSections tech-debt closures ============================

// stripperReplacesText is a stripper that ALWAYS returns Stripped=false
// but writes a different Cleaned string. Used to verify task 6652's
// fix: AssembleSections must adopt res.Cleaned regardless of
// res.Stripped (the stripper is the authority on the cleaned text).
type stripperReplacesText struct{}

func (stripperReplacesText) Strip(input string) FramingResult {
	return FramingResult{Cleaned: "REPLACED:" + input, Stripped: false}
}

func TestAssembleSections_AdoptsCleanedEvenWhenStrippedFalse_ClosesTechDebt6652(t *testing.T) {
	// Before this fix, AssembleSections only adopted res.Cleaned when
	// res.Stripped was true. That broke any stripper that wants to
	// perform normalization (case folding, whitespace collapsing) but
	// signal "I didn't strip anything sensitive" via Stripped=false.
	// The fix: the stripper is the authority on the "clean" text;
	// AssembleSections must use res.Cleaned unconditionally.
	sections := map[string]string{
		"problem_analysis":    "p",
		"proposed_solution":   "s",
		"implementation_plan": "i",
		"technical_decisions": "t",
		"testing_strategy":    "ts",
		"risk_assessment":     "r",
	}
	got := AssembleSections(sections, stripperReplacesText{})
	for _, section := range CanonicalSections() {
		marker := "REPLACED:" + sections[section]
		if !strings.Contains(got, marker) {
			t.Errorf("section %s: AssembleSections did not adopt stripper Cleaned output (expected %q in envelope): %s",
				section, marker, got)
		}
	}
}

func TestAssembleSections_NilStripper_PermittedAndDocumented_ClosesTechDebt6378(t *testing.T) {
	// task 6378: handler.go AssembleSections doc said "stripper MUST be
	// non-nil" but the implementation already handled nil safely. The
	// doc was sync'd to reflect that nil is equivalent to NoopStripper.
	// This test pins the contract: passing nil produces the same
	// envelope as passing NoopStripper.
	sections := map[string]string{
		"problem_analysis": "p", "proposed_solution": "s", "implementation_plan": "i",
		"technical_decisions": "t", "testing_strategy": "ts", "risk_assessment": "r",
	}
	withNil := AssembleSections(sections, nil)
	withNoop := AssembleSections(sections, NoopStripper{})
	if withNil != withNoop {
		t.Errorf("nil stripper should behave like NoopStripper\n nil:  %q\n noop: %q", withNil, withNoop)
	}
}
