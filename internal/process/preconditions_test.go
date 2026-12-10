package process

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/apperrors"
)

// --- Neutral test-local types ---
// These replace the weftlocalmodel / storage imports that previously coupled
// internal/process tests to the plugin implementation. All names are
// unexported and test-file–only; they mirror the plugin shapes only to the
// extent the precondition logic actually exercises.

// testStatusTransition is the neutral equivalent of weftlocalmodel.StatusTransition.
type testStatusTransition struct {
	TaskID     string
	FromStatus string
	ToStatus   string
	ChangedAt  time.Time
}

// testReviewRecord is the neutral equivalent of weftlocalmodel.ReviewResult.
type testReviewRecord struct {
	TaskID     string
	ReviewType string // "design", "code", "plan"
	Verdict    string // "approved", "needs_revision"
}

// testRelease is the neutral equivalent of weftlocalmodel.Release.
type testRelease struct {
	ID        string
	ProjectID string
	Status    string
	Labels    []string
}

// testTask is the neutral entity passed to RequestTransition / preconditions.
// It carries ID, Status (for transitionSubjectFrom) and ReleaseID (for the
// release_in_progress precondition, which type-asserts subject.Raw).
type testTask struct {
	ID        string
	Status    string
	ReleaseID string
}

// --- Neutral store interfaces and fakes ---

// testStatusLogStoreIface is the interface the test preconditions expect.
type testStatusLogStoreIface interface {
	ListStatusTransitions(ctx context.Context, taskID string) ([]testStatusTransition, error)
}

// testReviewResultStoreIface is the interface the test preconditions expect.
type testReviewResultStoreIface interface {
	ListReviewResults(ctx context.Context, taskID string) ([]testReviewRecord, error)
}

// testReleaseStoreIface is the interface the test preconditions expect.
type testReleaseStoreIface interface {
	GetRelease(ctx context.Context, id string) (*testRelease, error)
}

// testStores is the test-only equivalent of the weft-local plugin's
// precondition stores bundle. The production preconditions for the SDLC
// process live in plugins/weft-local; the in-package tests here re-implement
// the same shape so that the internal/process registry/orchestrator behaviour
// can be exercised end-to-end without depending on the plugin.
type testStores struct {
	StatusLogStore    testStatusLogStoreIface
	ReviewResultStore testReviewResultStoreIface
	ReleaseStore      testReleaseStoreIface
}

// mockStatusLogStore is a simple in-memory fake for testStatusLogStoreIface.
type mockStatusLogStore struct {
	transitions []testStatusTransition
	err         error
}

func (m *mockStatusLogStore) ListStatusTransitions(_ context.Context, taskID string) ([]testStatusTransition, error) {
	if m.err != nil {
		return nil, m.err
	}
	var out []testStatusTransition
	for _, t := range m.transitions {
		if t.TaskID == taskID {
			out = append(out, t)
		}
	}
	return out, nil
}

// mockReviewResultStore is a simple in-memory fake for testReviewResultStoreIface.
type mockReviewResultStore struct {
	results []testReviewRecord
	err     error
}

func (m *mockReviewResultStore) ListReviewResults(_ context.Context, taskID string) ([]testReviewRecord, error) {
	if m.err != nil {
		return nil, m.err
	}
	var out []testReviewRecord
	for _, r := range m.results {
		if r.TaskID == taskID {
			out = append(out, r)
		}
	}
	return out, nil
}

// mockReleaseStore is a simple in-memory fake for testReleaseStoreIface.
type mockReleaseStore struct {
	release *testRelease
	err     error
}

func (m *mockReleaseStore) GetRelease(_ context.Context, id string) (*testRelease, error) {
	if m.err != nil {
		return nil, m.err
	}
	if m.release == nil {
		return nil, fmt.Errorf("release %s not found", id)
	}
	return m.release, nil
}

// fakeStatusLogStore records whether the task entered the design state.
// It returns either an empty slice (enteredDesign=false) or a slice with
// a single transition to "needs_design" (enteredDesign=true).
type fakeStatusLogStore struct {
	enteredDesign bool
}

func (f *fakeStatusLogStore) ListStatusTransitions(_ context.Context, taskID string) ([]testStatusTransition, error) {
	if !f.enteredDesign {
		return nil, nil
	}
	return []testStatusTransition{
		{TaskID: taskID, ToStatus: "needs_design"},
	}, nil
}

// fakeReviewResultStore returns a pre-canned review verdict.
type fakeReviewResultStore struct {
	hasApproved bool
}

func (f *fakeReviewResultStore) ListReviewResults(_ context.Context, taskID string) ([]testReviewRecord, error) {
	if f.hasApproved {
		return []testReviewRecord{
			{TaskID: taskID, ReviewType: "design", Verdict: "approved"},
		}, nil
	}
	return nil, nil
}

// --- registerSDLCPreconditions wires the test-local SDLC preconditions ---
//
// It mirrors the plugin-owned registration in
// plugins/weft-local/internal/runtimeinit so internal/process tests can keep
// asserting SDLC semantics without importing the plugin.
//
// Lowercase to keep it out of the process package's exported surface; the
// purity lint forbids RegisterSDLCPreconditions as a top-level identifier
// inside core/internal-process production code, but test-file identifiers
// are test-local and do not trigger the rule.
func registerSDLCPreconditions(r *PreconditionRegistry, stores testStores) error {
	if err := r.Register(CommonNamespace, "approved_design_if_required", approvedDesignIfRequiredPrecondition(stores)); err != nil {
		return err
	}
	if err := r.Register(CommonNamespace, "release_in_progress", releaseInProgressPrecondition(stores)); err != nil {
		return err
	}
	return nil
}

// approvedDesignIfRequired is a direct-call helper for tests that want to
// invoke the precondition with a testTask directly (bypassing the Orchestrator).
func approvedDesignIfRequired(ctx context.Context, task *testTask, stores testStores) error {
	return approvedDesignIfRequiredPrecondition(stores)(ctx, testTaskSubject(task))
}

func approvedDesignIfRequiredPrecondition(stores testStores) PreconditionFunc {
	return func(ctx context.Context, subject TransitionSubject) error {
		// Fail-CLOSED on missing StatusLogStore to mirror the
		// production weft-local precondition (approvedDesignIfRequired).
		if stores.StatusLogStore == nil {
			return fmt.Errorf("task %s requires design-history check but status log store is unavailable; design-approval enforcement cannot run: %w",
				subject.ID, apperrors.ErrInvalid)
		}

		transitions, err := stores.StatusLogStore.ListStatusTransitions(ctx, subject.ID)
		if err != nil {
			return fmt.Errorf("checking design history: %w", err)
		}

		enteredDesign := false
		for _, t := range transitions {
			if t.ToStatus == "needs_design" {
				enteredDesign = true
				break
			}
		}
		if !enteredDesign {
			return nil
		}

		if stores.ReviewResultStore == nil {
			return fmt.Errorf("task %s requires approved design but review result store is unavailable: %w",
				subject.ID, apperrors.ErrInvalid)
		}

		results, err := stores.ReviewResultStore.ListReviewResults(ctx, subject.ID)
		if err != nil {
			return fmt.Errorf("checking review results: %w", err)
		}
		for _, r := range results {
			if r.ReviewType == "design" && r.Verdict == "approved" {
				return nil
			}
		}
		return fmt.Errorf("task %s entered the design path but has no approved design review; submit a design and get it approved before proceeding: %w",
			subject.ID, apperrors.ErrInvalid)
	}
}

// releaseInProgress is a direct-call helper for tests.
func releaseInProgress(ctx context.Context, task *testTask, stores testStores) error {
	return releaseInProgressPrecondition(stores)(ctx, testTaskSubject(task))
}

func releaseInProgressPrecondition(stores testStores) PreconditionFunc {
	return func(ctx context.Context, subject TransitionSubject) error {
		task, _ := subject.Raw.(*testTask)
		if task == nil || task.ReleaseID == "" {
			return nil
		}
		if stores.ReleaseStore == nil {
			return fmt.Errorf("task %s is assigned to release %s but release store is unavailable; pass plan_review and flip the release to in_progress before starting implementation work: %w",
				task.ID, task.ReleaseID, apperrors.ErrInvalid)
		}
		release, err := stores.ReleaseStore.GetRelease(ctx, task.ReleaseID)
		if err != nil {
			return fmt.Errorf("checking release %s status for task %s: %w", task.ReleaseID, task.ID, err)
		}
		if release.Status == "in_progress" {
			return nil
		}
		return fmt.Errorf("release %s is still in %q; pass plan_review and flip to in_progress before starting implementation work: %w",
			task.ReleaseID, release.Status, apperrors.ErrInvalid)
	}
}

// testTaskSubject constructs a TransitionSubject from a testTask.
func testTaskSubject(task *testTask) TransitionSubject {
	return TransitionSubject{ID: task.ID, Status: task.Status, Raw: task}
}

// --- Tests ---

func TestPreconditionRegistry_Lookup(t *testing.T) {
	reg := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(reg, testStores{}); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}

	t.Run("known precondition in common namespace", func(t *testing.T) {
		f, err := reg.Lookup("software-engineering", "approved_design_if_required")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if f == nil {
			t.Fatal("expected non-nil function")
		}
	})

	t.Run("release_in_progress registered in common namespace", func(t *testing.T) {
		f, err := reg.Lookup("software-engineering", "release_in_progress")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if f == nil {
			t.Fatal("expected non-nil function")
		}
	})

	t.Run("unknown precondition returns error", func(t *testing.T) {
		_, err := reg.Lookup("software-engineering", "nonexistent")
		if err == nil {
			t.Fatal("expected error for unknown precondition")
		}
	})

	t.Run("process-scoped precondition takes precedence", func(t *testing.T) {
		reg2 := NewPreconditionRegistry()
		called := false
		if err := reg2.Register("my-process", "my-check", func(_ context.Context, _ TransitionSubject) error {
			called = true
			return nil
		}); err != nil {
			t.Fatalf("Register: %v", err)
		}
		if err := reg2.Register(CommonNamespace, "my-check", func(_ context.Context, _ TransitionSubject) error {
			t.Fatal("common namespace should not be called when process namespace has the precondition")
			return nil
		}); err != nil {
			t.Fatalf("Register: %v", err)
		}

		f, err := reg2.Lookup("my-process", "my-check")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		_ = f(context.Background(), TransitionSubject{ID: "task", Status: "todo"})
		if !called {
			t.Fatal("expected process-scoped precondition to be called")
		}
	})

	t.Run("fallback to common namespace", func(t *testing.T) {
		reg2 := NewPreconditionRegistry()
		commonCalled := false
		if err := reg2.Register(CommonNamespace, "shared-check", func(_ context.Context, _ TransitionSubject) error {
			commonCalled = true
			return nil
		}); err != nil {
			t.Fatalf("Register: %v", err)
		}

		f, err := reg2.Lookup("other-process", "shared-check")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		_ = f(context.Background(), TransitionSubject{ID: "task", Status: "todo"})
		if !commonCalled {
			t.Fatal("expected common namespace precondition to be called")
		}
	})

	t.Run("empty registry returns error", func(t *testing.T) {
		reg2 := NewPreconditionRegistry()
		_, err := reg2.Lookup("any-process", "any-check")
		if err == nil {
			t.Fatal("expected error for empty registry lookup")
		}
	})
}

func TestApprovedDesignIfRequired_NeverEnteredDesign(t *testing.T) {
	// Task with no transitions to needs_design should pass.
	task := &testTask{ID: "task-1"}
	stores := testStores{
		StatusLogStore: &mockStatusLogStore{
			transitions: []testStatusTransition{
				{TaskID: "task-1", FromStatus: "todo", ToStatus: "claimed", ChangedAt: time.Now()},
				{TaskID: "task-1", FromStatus: "claimed", ToStatus: "in_progress", ChangedAt: time.Now()},
			},
		},
		ReviewResultStore: &mockReviewResultStore{},
	}

	err := approvedDesignIfRequired(context.Background(), task, stores)
	if err != nil {
		t.Fatalf("expected nil error for task that never entered design, got: %v", err)
	}
}

func TestApprovedDesignIfRequired_EnteredDesignWithApproval(t *testing.T) {
	task := &testTask{ID: "task-2"}
	stores := testStores{
		StatusLogStore: &mockStatusLogStore{
			transitions: []testStatusTransition{
				{TaskID: "task-2", FromStatus: "todo", ToStatus: "claimed", ChangedAt: time.Now()},
				{TaskID: "task-2", FromStatus: "claimed", ToStatus: "needs_design", ChangedAt: time.Now()},
				{TaskID: "task-2", FromStatus: "needs_design", ToStatus: "design_ready", ChangedAt: time.Now()},
			},
		},
		ReviewResultStore: &mockReviewResultStore{
			results: []testReviewRecord{
				{
					TaskID:     "task-2",
					ReviewType: "design",
					Verdict:    "approved",
				},
			},
		},
	}

	err := approvedDesignIfRequired(context.Background(), task, stores)
	if err != nil {
		t.Fatalf("expected nil error for task with approved design, got: %v", err)
	}
}

func TestApprovedDesignIfRequired_EnteredDesignWithoutApproval(t *testing.T) {
	task := &testTask{ID: "task-3"}
	stores := testStores{
		StatusLogStore: &mockStatusLogStore{
			transitions: []testStatusTransition{
				{TaskID: "task-3", FromStatus: "todo", ToStatus: "needs_design", ChangedAt: time.Now()},
			},
		},
		ReviewResultStore: &mockReviewResultStore{
			results: []testReviewRecord{},
		},
	}

	err := approvedDesignIfRequired(context.Background(), task, stores)
	if err == nil {
		t.Fatal("expected error for task that entered design without approval")
	}
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected error to wrap apperrors.ErrInvalid, got: %v", err)
	}
	if got := err.Error(); got == "" {
		t.Error("expected non-empty error message")
	}
}

func TestApprovedDesignIfRequired_EnteredDesignWithNonApprovedReview(t *testing.T) {
	// Task entered design, has a review but it's needs_revision, not approved.
	task := &testTask{ID: "task-4"}
	stores := testStores{
		StatusLogStore: &mockStatusLogStore{
			transitions: []testStatusTransition{
				{TaskID: "task-4", FromStatus: "todo", ToStatus: "needs_design", ChangedAt: time.Now()},
			},
		},
		ReviewResultStore: &mockReviewResultStore{
			results: []testReviewRecord{
				{
					TaskID:     "task-4",
					ReviewType: "design",
					Verdict:    "needs_revision",
				},
			},
		},
	}

	err := approvedDesignIfRequired(context.Background(), task, stores)
	if err == nil {
		t.Fatal("expected error for task with needs_revision review")
	}
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected error to wrap apperrors.ErrInvalid, got: %v", err)
	}
}

func TestApprovedDesignIfRequired_NilStatusLogStore(t *testing.T) {
	// Regression fix: when StatusLogStore is nil, the precondition must
	// fail-CLOSED with a descriptive error wrapping apperrors.ErrInvalid.
	task := &testTask{ID: "task-5"}
	stores := testStores{
		StatusLogStore:    nil,
		ReviewResultStore: &mockReviewResultStore{},
	}

	err := approvedDesignIfRequired(context.Background(), task, stores)
	if err == nil {
		t.Fatal("expected fail-closed error when StatusLogStore is nil, got nil")
	}
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected error to wrap apperrors.ErrInvalid, got: %v", err)
	}
	if got := err.Error(); !strings.Contains(got, "status log store is unavailable") {
		t.Errorf("error %q does not describe the missing-store cause", got)
	}
}

func TestApprovedDesignIfRequired_NilReviewResultStore(t *testing.T) {
	// Task entered design but ReviewResultStore is nil — should fail-CLOSED.
	task := &testTask{ID: "task-6"}
	stores := testStores{
		StatusLogStore: &mockStatusLogStore{
			transitions: []testStatusTransition{
				{TaskID: "task-6", FromStatus: "todo", ToStatus: "needs_design", ChangedAt: time.Now()},
			},
		},
		ReviewResultStore: nil,
	}

	err := approvedDesignIfRequired(context.Background(), task, stores)
	if err == nil {
		t.Fatal("expected error when ReviewResultStore is nil for design-required task")
	}
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Errorf("expected error to wrap apperrors.ErrInvalid, got: %v", err)
	}
	if got := err.Error(); !strings.Contains(got, "review result store is unavailable") {
		t.Errorf("error %q does not describe the missing-store cause", got)
	}
}

func TestApprovedDesignIfRequired_StatusLogStoreError(t *testing.T) {
	task := &testTask{ID: "task-7"}
	stores := testStores{
		StatusLogStore: &mockStatusLogStore{
			err: errors.New("database error"),
		},
		ReviewResultStore: &mockReviewResultStore{},
	}

	err := approvedDesignIfRequired(context.Background(), task, stores)
	if err == nil {
		t.Fatal("expected error when status log store returns error")
	}
}

func TestReleaseInProgress(t *testing.T) {
	t.Run("orphan task passes", func(t *testing.T) {
		task := &testTask{ID: "task-orphan"}
		if err := releaseInProgress(context.Background(), task, testStores{}); err != nil {
			t.Fatalf("expected nil error for orphan task, got: %v", err)
		}
	})

	t.Run("in_progress release passes", func(t *testing.T) {
		task := &testTask{ID: "task-release", ReleaseID: "rel-1"}
		stores := testStores{
			ReleaseStore: &mockReleaseStore{release: &testRelease{ID: "rel-1", Status: "in_progress"}},
		}
		if err := releaseInProgress(context.Background(), task, stores); err != nil {
			t.Fatalf("expected nil error for in_progress release, got: %v", err)
		}
	})

	t.Run("planned release blocks", func(t *testing.T) {
		task := &testTask{ID: "task-release", ReleaseID: "rel-1"}
		stores := testStores{
			ReleaseStore: &mockReleaseStore{release: &testRelease{ID: "rel-1", Status: "planned"}},
		}
		err := releaseInProgress(context.Background(), task, stores)
		if err == nil {
			t.Fatal("expected error for planned release")
		}
		if !errors.Is(err, apperrors.ErrInvalid) {
			t.Errorf("expected error to wrap apperrors.ErrInvalid, got: %v", err)
		}
		if got := err.Error(); !strings.Contains(got, "pass plan_review") || !strings.Contains(got, "in_progress") {
			t.Errorf("error %q does not describe required release transition", got)
		}
	})
}
