package batchupdate_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/service/batchupdate"
)

// fakeDeps wires plain in-memory fakes for the runner's collaborators.
type fakeDeps struct {
	tasks         []batchupdate.Task
	listErr       error
	allowedTarget map[string]bool
	transitions   map[string]map[string]bool // from -> to -> allowed
	priorities    map[string]bool

	transitionCalls []transitionCall
	lifecycleCalls  []lifecycleCall
	dataCalls       []dataCall
	dataCount       int
	dataErr         error
}

type transitionCall struct {
	taskID string
	from   string
	to     string
}

type lifecycleCall struct {
	taskID    string
	oldStatus string
	newStatus string
	effect    batchupdate.LifecycleEffect
}

type dataCall struct {
	filter batchupdate.Filter
	update batchupdate.Update
}

func (f *fakeDeps) ListBatchTasks(_ context.Context, _ batchupdate.Filter) ([]batchupdate.Task, error) {
	return f.tasks, f.listErr
}

func (f *fakeDeps) IsValidTargetStatus(_ context.Context, _ batchupdate.Filter, status string) bool {
	if len(f.allowedTarget) == 0 {
		return true
	}
	return f.allowedTarget[status]
}

func (f *fakeDeps) CheckTransition(_ context.Context, task batchupdate.Task, toStatus string) error {
	f.transitionCalls = append(f.transitionCalls, transitionCall{taskID: task.ID, from: task.Status, to: toStatus})
	if f.transitions == nil {
		return nil
	}
	if allowed, ok := f.transitions[task.Status][toStatus]; ok && allowed {
		return nil
	}
	return errors.New("transition rejected by fake")
}

func (f *fakeDeps) ApplyStatusTransition(
	_ context.Context,
	taskID string,
	oldStatus string,
	newStatus string,
	_ batchupdate.UpdatedAtMarker,
	effect batchupdate.LifecycleEffect,
) error {
	f.lifecycleCalls = append(f.lifecycleCalls, lifecycleCall{taskID: taskID, oldStatus: oldStatus, newStatus: newStatus, effect: effect})
	return nil
}

func (f *fakeDeps) ApplyDataUpdate(_ context.Context, filter batchupdate.Filter, update batchupdate.Update) (int, error) {
	f.dataCalls = append(f.dataCalls, dataCall{filter: filter, update: update})
	return f.dataCount, f.dataErr
}

func (f *fakeDeps) IsValidPriority(p string) bool {
	if len(f.priorities) == 0 {
		return p == "critical" || p == "high" || p == "medium" || p == "low"
	}
	return f.priorities[p]
}

var errFakeInvalid = errors.New("fake-invalid")

func newDeps(f *fakeDeps) batchupdate.Deps {
	return batchupdate.Deps{
		Lister:            f,
		StatusValidator:   f,
		LifecycleApplier:  f,
		DataApplier:       f,
		PriorityValidator: f,
		InvalidErr:        errFakeInvalid,
		TodoStatus:        "todo",
		NeedsDesignStatus: "needs_design",
		CompletedStatus:   "completed",
	}
}

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }
func f64Ptr(f float64) *float64 {
	return &f
}

func TestRun_RejectsEmptyFilter(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{}
	_, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{}, batchupdate.Update{
		Status: strPtr("todo"),
	}, false)
	if !errors.Is(err, errFakeInvalid) {
		t.Fatalf("expected InvalidErr, got %v", err)
	}
}

func TestRun_RejectsEmptyUpdate(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{}
	_, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{}, false)
	if !errors.Is(err, errFakeInvalid) {
		t.Fatalf("expected InvalidErr, got %v", err)
	}
}

func TestRun_RejectsUnsupportedFields(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{}
	_, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status:            strPtr("todo"),
		UnsupportedFields: []string{"description", "acceptance_criteria"},
	}, false)
	if !errors.Is(err, errFakeInvalid) {
		t.Fatalf("expected InvalidErr, got %v", err)
	}
	if len(f.lifecycleCalls) != 0 {
		t.Fatalf("lifecycle applied despite unsupported fields: %v", f.lifecycleCalls)
	}
}

func TestRun_NeedsDesignTrueNormalizesToStatus(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "t1", ProjectID: "p1", Status: "todo"},
		},
		transitions: map[string]map[string]bool{
			"todo": {"needs_design": true},
		},
	}
	affected, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		NeedsDesign: boolPtr(true),
	}, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if affected != 1 {
		t.Errorf("affected = %d, want 1", affected)
	}
	if len(f.lifecycleCalls) != 1 || f.lifecycleCalls[0].newStatus != "needs_design" {
		t.Fatalf("lifecycle calls = %+v, want one transition to needs_design", f.lifecycleCalls)
	}
}

func TestRun_NeedsDesignConflictsWithStatus(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{}
	_, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status:      strPtr("in_progress"),
		NeedsDesign: boolPtr(true),
	}, false)
	if !errors.Is(err, errFakeInvalid) {
		t.Fatalf("expected InvalidErr, got %v", err)
	}
}

func TestRun_InvalidPriorityRejected(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{}
	_, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Priority: strPtr("bogus"),
	}, false)
	if !errors.Is(err, errFakeInvalid) {
		t.Fatalf("expected InvalidErr, got %v", err)
	}
}

func TestRun_NegativeEstimatedHoursRejected(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{}
	_, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		EstimatedHours: f64Ptr(-1),
	}, false)
	if !errors.Is(err, errFakeInvalid) {
		t.Fatalf("expected InvalidErr, got %v", err)
	}
}

func TestRun_InvalidTargetStatusRejected(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{
		allowedTarget: map[string]bool{"todo": true, "claimed": true},
	}
	_, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status: strPtr("unknown_status"),
	}, false)
	if !errors.Is(err, errFakeInvalid) {
		t.Fatalf("expected InvalidErr, got %v", err)
	}
}

func TestRun_BatchSizeLimitEnforced(t *testing.T) {
	t.Parallel()
	tasks := make([]batchupdate.Task, batchupdate.DefaultMaxBatchSize+1)
	for i := range tasks {
		tasks[i] = batchupdate.Task{ID: fmt.Sprintf("t%d", i), Status: "todo", ProjectID: "p1"}
	}
	f := &fakeDeps{tasks: tasks}
	_, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status: strPtr("claimed"),
	}, false)
	if !errors.Is(err, errFakeInvalid) {
		t.Fatalf("expected InvalidErr, got %v", err)
	}
}

func TestRun_TransitionValidatedPerTask(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "t1", ProjectID: "p1", Status: "todo"},
			{ID: "t2", ProjectID: "p1", Status: "in_progress"},
		},
		transitions: map[string]map[string]bool{
			"todo": {"claimed": true},
			// in_progress -> claimed is not allowed by the fake.
		},
	}
	_, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status: strPtr("claimed"),
	}, false)
	if err == nil {
		t.Fatal("expected transition rejection")
	}
	if len(f.lifecycleCalls) != 0 {
		t.Fatalf("lifecycle applied despite rejected transition: %v", f.lifecycleCalls)
	}
}

func TestRun_ForceSkipsTransitionValidation(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "t1", ProjectID: "p1", Status: "in_progress"},
		},
		transitions: map[string]map[string]bool{
			// no transitions allowed
		},
	}
	affected, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status: strPtr("claimed"),
	}, true)
	if err != nil {
		t.Fatalf("Run with force: %v", err)
	}
	if affected != 1 {
		t.Errorf("affected = %d, want 1", affected)
	}
	if len(f.transitionCalls) != 0 {
		t.Errorf("transition validator called with force=true: %v", f.transitionCalls)
	}
}

func TestRun_SkipsNoOpTransitions(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "t1", ProjectID: "p1", Status: "claimed"},
			{ID: "t2", ProjectID: "p1", Status: "todo"},
		},
		transitions: map[string]map[string]bool{
			"todo": {"claimed": true},
		},
	}
	affected, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status: strPtr("claimed"),
	}, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if affected != 1 {
		t.Errorf("affected = %d, want 1 (one no-op skipped)", affected)
	}
	if len(f.lifecycleCalls) != 1 {
		t.Errorf("lifecycle calls = %d, want 1", len(f.lifecycleCalls))
	}
}

func TestRun_EnteringCompletedEffect(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "t1", ProjectID: "p1", Status: "in_progress"},
		},
		transitions: map[string]map[string]bool{
			"in_progress": {"completed": true},
		},
	}
	_, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status: strPtr("completed"),
	}, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(f.lifecycleCalls) != 1 || !f.lifecycleCalls[0].effect.EnteringCompleted || f.lifecycleCalls[0].effect.LeavingCompleted {
		t.Fatalf("lifecycle effect = %+v, want EnteringCompleted only", f.lifecycleCalls[0].effect)
	}
}

func TestRun_LeavingCompletedEffect(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "t1", ProjectID: "p1", Status: "completed"},
		},
		transitions: map[string]map[string]bool{
			"completed": {"todo": true},
		},
	}
	_, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status: strPtr("todo"),
	}, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(f.lifecycleCalls) != 1 || f.lifecycleCalls[0].effect.EnteringCompleted || !f.lifecycleCalls[0].effect.LeavingCompleted {
		t.Fatalf("lifecycle effect = %+v, want LeavingCompleted only", f.lifecycleCalls[0].effect)
	}
}

func TestRun_DataOnlyUpdateSkipsLifecycle(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{dataCount: 4}
	affected, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Priority: strPtr("high"),
	}, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if affected != 4 {
		t.Errorf("affected = %d, want 4", affected)
	}
	if len(f.lifecycleCalls) != 0 {
		t.Errorf("lifecycle called for data-only update: %v", f.lifecycleCalls)
	}
	if len(f.dataCalls) != 1 {
		t.Errorf("dataCalls = %d, want 1", len(f.dataCalls))
	}
	// NeedsDesign should be cleared on the way to storage (defensive).
	if f.dataCalls[0].update.NeedsDesign != nil {
		t.Errorf("data update has residual NeedsDesign: %v", f.dataCalls[0].update.NeedsDesign)
	}
}

func TestRun_CountReconciliationMaxStatusVsData(t *testing.T) {
	t.Parallel()
	// 3 todo tasks + 2 already-claimed tasks; transitioning all to
	// claimed should result in 3 status transitions (changed=3) and 5
	// data-update rows (storeCount=5). Expected affected = max(3, 5) = 5.
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "a", ProjectID: "p1", Status: "todo"},
			{ID: "b", ProjectID: "p1", Status: "todo"},
			{ID: "c", ProjectID: "p1", Status: "todo"},
			{ID: "d", ProjectID: "p1", Status: "claimed"},
			{ID: "e", ProjectID: "p1", Status: "claimed"},
		},
		transitions: map[string]map[string]bool{
			"todo": {"claimed": true},
		},
		dataCount: 5,
	}
	affected, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status:   strPtr("claimed"),
		Priority: strPtr("high"),
	}, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if affected != 5 {
		t.Errorf("affected = %d, want 5 (max of 3 status + 5 data)", affected)
	}
	if len(f.lifecycleCalls) != 3 {
		t.Errorf("lifecycle calls = %d, want 3", len(f.lifecycleCalls))
	}
	if len(f.dataCalls) != 1 {
		t.Fatalf("dataCalls = %d, want 1", len(f.dataCalls))
	}
	// Status should be stripped from the data-update copy.
	if f.dataCalls[0].update.Status != nil {
		t.Errorf("data update copy still carries Status: %v", *f.dataCalls[0].update.Status)
	}
}

func TestRun_CountReconciliationWhenDataLower(t *testing.T) {
	t.Parallel()
	// changed=3, storeCount=0 (no rows received the data update for
	// whatever reason) — max(3, 0) = 3, the prior behavior.
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "a", ProjectID: "p1", Status: "todo"},
			{ID: "b", ProjectID: "p1", Status: "todo"},
			{ID: "c", ProjectID: "p1", Status: "todo"},
		},
		transitions: map[string]map[string]bool{
			"todo": {"claimed": true},
		},
		dataCount: 0,
	}
	affected, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status:   strPtr("claimed"),
		Priority: strPtr("high"),
	}, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if affected != 3 {
		t.Errorf("affected = %d, want 3", affected)
	}
}

// TestRun_DataUpdateTargetsTransitionedRowIDsNotStaleFilter pins the
// fix introduced for stale-filter data updates: when applyStatusAndData runs both a
// status transition AND a data update, the data update must be scoped
// to the IDs of the rows we just collected (and transitioned), NOT the
// caller's original filter. Otherwise a status-based filter (e.g.
// status=todo, target=in_progress) re-queried at the data step would
// miss every row the transition just moved out of the filter set.
func TestRun_DataUpdateTargetsTransitionedRowIDsNotStaleFilter(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "a", ProjectID: "p1", Status: "todo"},
			{ID: "b", ProjectID: "p1", Status: "todo"},
			{ID: "c", ProjectID: "p1", Status: "todo"},
		},
		transitions: map[string]map[string]bool{
			"todo": {"in_progress": true},
		},
		dataCount: 3,
	}
	originalFilter := batchupdate.Filter{ProjectID: "p1", Status: "todo"}
	_, err := batchupdate.Run(context.Background(), newDeps(f), originalFilter, batchupdate.Update{
		Status:   strPtr("in_progress"),
		Priority: strPtr("high"),
	}, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(f.dataCalls) != 1 {
		t.Fatalf("dataCalls = %d, want 1", len(f.dataCalls))
	}
	got := f.dataCalls[0].filter
	// The data call MUST carry the captured row IDs.
	if len(got.IDs) != 3 {
		t.Fatalf("data filter IDs = %v, want [a b c]", got.IDs)
	}
	idSet := map[string]bool{}
	for _, id := range got.IDs {
		idSet[id] = true
	}
	for _, id := range []string{"a", "b", "c"} {
		if !idSet[id] {
			t.Errorf("data filter IDs missing %q (got %v)", id, got.IDs)
		}
	}
	// The data call MUST NOT re-impose the now-stale Status filter —
	// the captured IDs are sufficient and the stale Status would match
	// zero post-transition rows.
	if got.Status != "" {
		t.Errorf("data filter still carries stale Status = %q; the captured IDs are the authority", got.Status)
	}
}

// TestRun_DataUpdateSkipsWhenAllStatusNoOps covers the edge case where
// every matching row is already at the target status (no transitions
// happen). The data update must still be applied — to all matching
// rows — and the runner should populate the data filter with the
// observed row IDs, not the stale filter, so the behavior is uniform.
func TestRun_DataUpdateSkipsWhenAllStatusNoOps(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "x", ProjectID: "p1", Status: "in_progress"},
			{ID: "y", ProjectID: "p1", Status: "in_progress"},
		},
		transitions: map[string]map[string]bool{
			// Not exercised — every row is already at the target.
		},
		dataCount: 2,
	}
	_, err := batchupdate.Run(context.Background(), newDeps(f), batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status:   strPtr("in_progress"),
		Priority: strPtr("high"),
	}, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(f.lifecycleCalls) != 0 {
		t.Errorf("lifecycle called for no-op status: %v", f.lifecycleCalls)
	}
	if len(f.dataCalls) != 1 {
		t.Fatalf("dataCalls = %d, want 1", len(f.dataCalls))
	}
	if len(f.dataCalls[0].filter.IDs) != 2 {
		t.Errorf("data filter IDs = %v, want [x y]", f.dataCalls[0].filter.IDs)
	}
}

// bulkFakeDeps wraps fakeDeps and adds BulkLifecycleApplier so the
// runner picks the bulk path. The wrapper records each bulk invocation
// for inspection (call count + each patch set) so tests can assert the
// runner reduced N per-task calls to one bulk call.
type bulkFakeDeps struct {
	*fakeDeps
	bulkCalls [][]batchupdate.BulkStatusPatch
	bulkErr   error
}

func (b *bulkFakeDeps) ApplyStatusTransitionsBulk(_ context.Context, patches []batchupdate.BulkStatusPatch) error {
	// Defensive copy so a later mutation by the runner does not race the recorded slice.
	cp := make([]batchupdate.BulkStatusPatch, len(patches))
	copy(cp, patches)
	b.bulkCalls = append(b.bulkCalls, cp)
	if b.bulkErr != nil {
		return b.bulkErr
	}
	// Also record per-task lifecycle calls so downstream count assertions
	// keep working — the bulk path is meant to be a perf optimization,
	// not a correctness change.
	for _, p := range patches {
		b.lifecycleCalls = append(b.lifecycleCalls, lifecycleCall{
			taskID: p.TaskID, oldStatus: p.OldStatus, newStatus: p.NewStatus, effect: p.Effect,
		})
	}
	return nil
}

func newBulkDeps(b *bulkFakeDeps) batchupdate.Deps {
	deps := newDeps(b.fakeDeps)
	deps.LifecycleApplier = b // override with the bulk-capable wrapper
	return deps
}

// TestRun_BulkLifecycleAppliedWhenAvailable pins the N+1 fix:
// when the LifecycleApplier also satisfies BulkLifecycleApplier the
// runner makes ONE bulk call instead of N per-task calls.
func TestRun_BulkLifecycleAppliedWhenAvailable(t *testing.T) {
	t.Parallel()
	tasks := make([]batchupdate.Task, 25)
	for i := range tasks {
		tasks[i] = batchupdate.Task{
			ID: fmt.Sprintf("t%d", i), ProjectID: "p1", Status: "todo",
		}
	}
	f := &fakeDeps{
		tasks: tasks,
		transitions: map[string]map[string]bool{
			"todo": {"claimed": true},
		},
	}
	b := &bulkFakeDeps{fakeDeps: f}
	affected, err := batchupdate.Run(context.Background(), newBulkDeps(b),
		batchupdate.Filter{ProjectID: "p1"},
		batchupdate.Update{Status: strPtr("claimed")}, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if affected != 25 {
		t.Errorf("affected = %d, want 25", affected)
	}
	if len(b.bulkCalls) != 1 {
		t.Fatalf("bulkCalls = %d, want exactly 1 (N+1 not collapsed)", len(b.bulkCalls))
	}
	if got, want := len(b.bulkCalls[0]), 25; got != want {
		t.Errorf("bulkCalls[0] len = %d, want %d", got, want)
	}
}

// TestRun_BulkLifecycleSkipsNoOps confirms the bulk path mirrors the
// per-task path's no-op skipping — tasks already at the target status
// must not appear in the bulk patch slice.
func TestRun_BulkLifecycleSkipsNoOps(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "a", ProjectID: "p1", Status: "todo"},
			{ID: "b", ProjectID: "p1", Status: "claimed"}, // no-op
			{ID: "c", ProjectID: "p1", Status: "todo"},
		},
		transitions: map[string]map[string]bool{
			"todo": {"claimed": true},
		},
	}
	b := &bulkFakeDeps{fakeDeps: f}
	_, err := batchupdate.Run(context.Background(), newBulkDeps(b),
		batchupdate.Filter{ProjectID: "p1"},
		batchupdate.Update{Status: strPtr("claimed")}, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(b.bulkCalls) != 1 {
		t.Fatalf("bulkCalls = %d, want 1", len(b.bulkCalls))
	}
	if got, want := len(b.bulkCalls[0]), 2; got != want {
		t.Errorf("bulkCalls[0] len = %d, want %d (no-op should be skipped)", got, want)
	}
	for _, p := range b.bulkCalls[0] {
		if p.TaskID == "b" {
			t.Errorf("bulk patch unexpectedly includes the no-op task %q", p.TaskID)
		}
	}
}

// TestRun_BulkLifecycleEffectsPropagated confirms the per-row
// LifecycleEffect (EnteringCompleted / LeavingCompleted) is propagated
// into the bulk patches — mixed batches must preserve correct per-row
// claim-clearing / completed_at semantics.
func TestRun_BulkLifecycleEffectsPropagated(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "enter", ProjectID: "p1", Status: "in_progress"},
			{ID: "leave", ProjectID: "p1", Status: "completed"},
			{ID: "regular", ProjectID: "p1", Status: "todo"},
		},
		transitions: map[string]map[string]bool{
			"in_progress": {"completed": true},
			"completed":   {"completed": true},
			"todo":        {"completed": true},
		},
	}
	b := &bulkFakeDeps{fakeDeps: f}
	_, err := batchupdate.Run(context.Background(), newBulkDeps(b),
		batchupdate.Filter{ProjectID: "p1"},
		batchupdate.Update{Status: strPtr("completed")}, false)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(b.bulkCalls) != 1 {
		t.Fatalf("bulkCalls = %d, want 1", len(b.bulkCalls))
	}
	effectsByID := map[string]batchupdate.LifecycleEffect{}
	for _, p := range b.bulkCalls[0] {
		effectsByID[p.TaskID] = p.Effect
	}
	if !effectsByID["enter"].EnteringCompleted || effectsByID["enter"].LeavingCompleted {
		t.Errorf("enter row effect = %+v, want EnteringCompleted only", effectsByID["enter"])
	}
	// "leave" is completed->completed so it should have been skipped as
	// a no-op (current == target). Confirm it does not appear.
	if _, present := effectsByID["leave"]; present {
		t.Errorf("leave row should have been skipped (no-op), got patch %+v", effectsByID["leave"])
	}
	if !effectsByID["regular"].EnteringCompleted {
		t.Errorf("regular (todo->completed) effect = %+v, want EnteringCompleted", effectsByID["regular"])
	}
}

// TestRun_BulkLifecycleErrorReturnsZeroChanged pins the bulk-failure
// contract: when the bulk applier errors the runner reports `changed = 0`
// because the all-or-nothing transaction model means we cannot
// truthfully report partial commits.
func TestRun_BulkLifecycleErrorReturnsZeroChanged(t *testing.T) {
	t.Parallel()
	f := &fakeDeps{
		tasks: []batchupdate.Task{
			{ID: "a", ProjectID: "p1", Status: "todo"},
			{ID: "b", ProjectID: "p1", Status: "todo"},
		},
		transitions: map[string]map[string]bool{
			"todo": {"claimed": true},
		},
	}
	b := &bulkFakeDeps{fakeDeps: f, bulkErr: errors.New("bulk failed")}
	affected, err := batchupdate.Run(context.Background(), newBulkDeps(b),
		batchupdate.Filter{ProjectID: "p1"},
		batchupdate.Update{Status: strPtr("claimed")}, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if affected != 0 {
		t.Errorf("affected = %d, want 0 on bulk failure", affected)
	}
}

// TestRun_ListerReceivesLimit pins the defense-in-depth Limit
// plumbing: when the runner enters the status-change branch it pushes
// MaxBatchSize+1 into the filter sent to TaskLister.ListBatchTasks so
// the adapter can translate it into the storage-layer LIMIT clause
// instead of allocating a potentially huge result slice.
func TestRun_ListerReceivesLimit(t *testing.T) {
	t.Parallel()
	r := &recordingFakeDeps{fakeDeps: &fakeDeps{}}
	deps := newDeps(r.fakeDeps)
	deps.Lister = r // override Lister to the recording wrapper
	deps.MaxBatchSize = 50
	_, _ = batchupdate.Run(context.Background(), deps,
		batchupdate.Filter{ProjectID: "p1"},
		batchupdate.Update{Status: strPtr("todo")}, false)
	if len(r.listCalls) != 1 {
		t.Fatalf("listCalls = %d, want 1", len(r.listCalls))
	}
	if got, want := r.listCalls[0].Limit, 51; got != want {
		t.Errorf("Lister received Limit = %d, want %d (MaxBatchSize+1)", got, want)
	}
}

// recordingFakeDeps captures the Filter the runner passes into
// ListBatchTasks so tests can assert on Limit propagation.
type recordingFakeDeps struct {
	*fakeDeps
	listCalls []batchupdate.Filter
}

func (r *recordingFakeDeps) ListBatchTasks(_ context.Context, f batchupdate.Filter) ([]batchupdate.Task, error) {
	r.listCalls = append(r.listCalls, f)
	return r.tasks, r.listErr
}

func TestRun_RejectsMissingInvalidErr(t *testing.T) {
	t.Parallel()
	deps := batchupdate.Deps{
		Lister:           &fakeDeps{},
		StatusValidator:  &fakeDeps{},
		LifecycleApplier: &fakeDeps{},
		DataApplier:      &fakeDeps{},
	}
	_, err := batchupdate.Run(context.Background(), deps, batchupdate.Filter{ProjectID: "p1"}, batchupdate.Update{
		Status: strPtr("todo"),
	}, false)
	if err == nil {
		t.Fatal("expected error for missing InvalidErr")
	}
}
