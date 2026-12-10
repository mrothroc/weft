// Tests for the SDLC ProvenanceReporter.
//
// Table-driven coverage of every documented primer_status mapping:
//
//   - no_active_session: zero active sessions
//   - ok: 1 active session whose prerequisite policy allows work
//   - missing: 1 active session whose prerequisite policy refuses work
//   - dirty_baseline: 1 active session with non-empty DirtyTreeHash
//     (overrides primer status)
//   - repoRoot filter: 2 active sessions in different repos, filter
//     returns only matching one
//
// PolicyOwner returns the plugin name "weft-local".

package service_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/internal/provenance"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/memory"
)

// stubTaskGetter returns a fixed task per ID; missing IDs return
// model.ErrNotFound so the reporter can render the "task not found" row.
type stubTaskGetter struct {
	tasks map[string]*model.Task
}

func (s *stubTaskGetter) GetTask(_ context.Context, id string) (*model.Task, error) {
	t, ok := s.tasks[id]
	if !ok {
		return nil, model.ErrNotFound
	}
	return t, nil
}

type errPrerequisitePolicy struct {
	err error
}

func (p errPrerequisitePolicy) CheckPrerequisites(context.Context, *model.Task, bool) (pluginservice.PrerequisiteResult, error) {
	return pluginservice.PrerequisiteResult{}, p.err
}

func newReporter(t *testing.T, sessions *memory.WorkSessionStore, getter *stubTaskGetter) provenance.ProvenanceReporter {
	t.Helper()
	prereq := pluginservice.NewSDLCPrerequisitePolicy()
	return pluginservice.NewSDLCProvenanceReporter(sessions, prereq, getter)
}

func TestSDLCProvenanceReporter_PolicyOwner(t *testing.T) {
	rep := newReporter(t, memory.NewWorkSessionStore(), &stubTaskGetter{tasks: map[string]*model.Task{}})
	if got := rep.PolicyOwner(); got != "weft-local" {
		t.Errorf("PolicyOwner = %q, want weft-local", got)
	}
}

func TestSDLCProvenanceReporter_NoActiveSessions(t *testing.T) {
	rep := newReporter(t, memory.NewWorkSessionStore(), &stubTaskGetter{tasks: map[string]*model.Task{}})

	rows, err := rep.ActiveProvenance(context.Background(), "/repo")
	if err != nil {
		t.Fatalf("ActiveProvenance: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows length = %d, want 1 synthetic no_active_session row", len(rows))
	}
	if rows[0].PrimerStatus != provenance.PrimerStatusNoActiveSession {
		t.Errorf("PrimerStatus = %q, want %q", rows[0].PrimerStatus, provenance.PrimerStatusNoActiveSession)
	}
	if rows[0].PolicyOwner != "weft-local" {
		t.Errorf("PolicyOwner row = %q, want weft-local", rows[0].PolicyOwner)
	}
}

func TestSDLCProvenanceReporter_OK_TodoTask_NoPrimer(t *testing.T) {
	sessions := memory.NewWorkSessionStore()
	tasks := &stubTaskGetter{tasks: map[string]*model.Task{
		"task-todo": {ID: "task-todo", Status: model.TaskStatusTodo},
	}}
	_, err := sessions.BeginWorkSession(context.Background(), model.BeginWorkSession{
		AgentID:  "agent-1",
		TaskID:   "task-todo",
		RepoRoot: "/repo",
	})
	if err != nil {
		t.Fatalf("BeginWorkSession: %v", err)
	}
	rep := newReporter(t, sessions, tasks)

	rows, err := rep.ActiveProvenance(context.Background(), "/repo")
	if err != nil {
		t.Fatalf("ActiveProvenance: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows length = %d, want 1", len(rows))
	}
	if rows[0].PrimerStatus != provenance.PrimerStatusOK {
		t.Errorf("PrimerStatus = %q, want %q", rows[0].PrimerStatus, provenance.PrimerStatusOK)
	}
	if rows[0].TaskID != "task-todo" {
		t.Errorf("TaskID = %q", rows[0].TaskID)
	}
	if rows[0].NextAction != "" {
		t.Errorf("NextAction for ok = %q, want empty", rows[0].NextAction)
	}
}

func TestSDLCProvenanceReporter_Missing_NeedsDesign_NoPrimer(t *testing.T) {
	sessions := memory.NewWorkSessionStore()
	tasks := &stubTaskGetter{tasks: map[string]*model.Task{
		"task-nd": {ID: "task-nd", Status: model.TaskStatusNeedsDesign},
	}}
	_, err := sessions.BeginWorkSession(context.Background(), model.BeginWorkSession{
		AgentID:  "agent-1",
		TaskID:   "task-nd",
		RepoRoot: "/repo",
	})
	if err != nil {
		t.Fatalf("BeginWorkSession: %v", err)
	}
	rep := newReporter(t, sessions, tasks)

	rows, err := rep.ActiveProvenance(context.Background(), "/repo")
	if err != nil {
		t.Fatalf("ActiveProvenance: %v", err)
	}
	if rows[0].PrimerStatus != provenance.PrimerStatusMissing {
		t.Errorf("PrimerStatus = %q, want %q", rows[0].PrimerStatus, provenance.PrimerStatusMissing)
	}
	if rows[0].NextAction == "" {
		t.Errorf("NextAction empty for missing primer")
	}
	if rows[0].PrimerStatusDetail == "" {
		t.Errorf("PrimerStatusDetail empty for missing primer")
	}
}

func TestSDLCProvenanceReporter_DirtyBaseline_Overrides(t *testing.T) {
	sessions := memory.NewWorkSessionStore()
	tasks := &stubTaskGetter{tasks: map[string]*model.Task{
		"task-d": {ID: "task-d", Status: model.TaskStatusTodo},
	}}
	_, err := sessions.BeginWorkSession(context.Background(), model.BeginWorkSession{
		AgentID:       "agent-1",
		TaskID:        "task-d",
		RepoRoot:      "/repo",
		DirtyTreeHash: "abc123",
	})
	if err != nil {
		t.Fatalf("BeginWorkSession: %v", err)
	}
	rep := newReporter(t, sessions, tasks)

	rows, err := rep.ActiveProvenance(context.Background(), "/repo")
	if err != nil {
		t.Fatalf("ActiveProvenance: %v", err)
	}
	// Dirty baseline overrides any other primer status.
	if rows[0].PrimerStatus != provenance.PrimerStatusDirtyBaseline {
		t.Errorf("PrimerStatus = %q, want %q (dirty_baseline overrides)", rows[0].PrimerStatus, provenance.PrimerStatusDirtyBaseline)
	}
	if rows[0].NextAction == "" {
		t.Errorf("NextAction empty for dirty_baseline")
	}
}

func TestSDLCProvenanceReporter_RepoRootFilter(t *testing.T) {
	sessions := memory.NewWorkSessionStore()
	tasks := &stubTaskGetter{tasks: map[string]*model.Task{
		"task-a": {ID: "task-a", Status: model.TaskStatusTodo},
		"task-b": {ID: "task-b", Status: model.TaskStatusTodo},
	}}
	_, err := sessions.BeginWorkSession(context.Background(), model.BeginWorkSession{
		AgentID: "agent-1", TaskID: "task-a", RepoRoot: "/repo-a",
	})
	if err != nil {
		t.Fatalf("BeginWorkSession: %v", err)
	}
	_, err = sessions.BeginWorkSession(context.Background(), model.BeginWorkSession{
		AgentID: "agent-2", TaskID: "task-b", RepoRoot: "/repo-b",
	})
	if err != nil {
		t.Fatalf("BeginWorkSession: %v", err)
	}
	rep := newReporter(t, sessions, tasks)

	// Filter by /repo-a -> only task-a session returned.
	rows, err := rep.ActiveProvenance(context.Background(), "/repo-a")
	if err != nil {
		t.Fatalf("ActiveProvenance: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("filter /repo-a rows = %d, want 1", len(rows))
	}
	if rows[0].TaskID != "task-a" {
		t.Errorf("filtered row TaskID = %q, want task-a", rows[0].TaskID)
	}

	// Empty filter returns both.
	rows, err = rep.ActiveProvenance(context.Background(), "")
	if err != nil {
		t.Fatalf("ActiveProvenance unfiltered: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("unfiltered rows = %d, want 2", len(rows))
	}
}

// TestSDLCProvenanceReporter_Pagination_OverHundredActiveSessions proves
// ActiveProvenance returns one row per active session even when more than
// the (former hard-coded) Limit:100 sessions match. The reporter now pages
// through ListWorkSessions until exhaustion; a host with >100 concurrent
// active sessions must not have its provenance status silently truncated.
func TestSDLCProvenanceReporter_Pagination_OverHundredActiveSessions(t *testing.T) {
	const total = 250 // spans 3 pages at provenanceSessionPageSize=100 (100 + 100 + 50)
	sessions := memory.NewWorkSessionStore()
	taskMap := make(map[string]*model.Task, total)
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("task-%03d", i)
		taskMap[id] = &model.Task{ID: id, Status: model.TaskStatusTodo}
		_, err := sessions.BeginWorkSession(context.Background(), model.BeginWorkSession{
			AgentID:  fmt.Sprintf("agent-%03d", i),
			TaskID:   id,
			RepoRoot: "/repo",
		})
		if err != nil {
			t.Fatalf("BeginWorkSession %d: %v", i, err)
		}
	}
	rep := newReporter(t, sessions, &stubTaskGetter{tasks: taskMap})

	rows, err := rep.ActiveProvenance(context.Background(), "/repo")
	if err != nil {
		t.Fatalf("ActiveProvenance: %v", err)
	}
	if len(rows) != total {
		t.Fatalf("rows length = %d, want %d (pagination must not truncate at 100)", len(rows), total)
	}
	// Every distinct task must be represented exactly once.
	seen := make(map[string]int, total)
	for _, row := range rows {
		seen[row.TaskID]++
		if row.PrimerStatus != provenance.PrimerStatusOK {
			t.Errorf("row %s PrimerStatus = %q, want ok", row.TaskID, row.PrimerStatus)
		}
	}
	if len(seen) != total {
		t.Fatalf("distinct task rows = %d, want %d", len(seen), total)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("task %s appeared %d times, want exactly 1 (no duplicate paging)", id, n)
		}
	}
}

func TestSDLCProvenanceReporter_PolicyError_ReturnsUnknown(t *testing.T) {
	sessions := memory.NewWorkSessionStore()
	tasks := &stubTaskGetter{tasks: map[string]*model.Task{
		"task-policy-error": {ID: "task-policy-error", Status: model.TaskStatusTodo},
	}}
	_, err := sessions.BeginWorkSession(context.Background(), model.BeginWorkSession{
		AgentID:  "agent-1",
		TaskID:   "task-policy-error",
		RepoRoot: "/repo",
	})
	if err != nil {
		t.Fatalf("BeginWorkSession: %v", err)
	}
	rep := pluginservice.NewSDLCProvenanceReporter(
		sessions,
		errPrerequisitePolicy{err: errors.New("policy boom")},
		tasks,
	)

	rows, err := rep.ActiveProvenance(context.Background(), "/repo")
	if err != nil {
		t.Fatalf("ActiveProvenance: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows length = %d, want 1", len(rows))
	}
	if rows[0].PrimerStatus != provenance.PrimerStatusUnknown {
		t.Errorf("PrimerStatus = %q, want %q", rows[0].PrimerStatus, provenance.PrimerStatusUnknown)
	}
	if rows[0].NextAction == "" {
		t.Errorf("NextAction empty for unknown primer status")
	}
}

func TestSDLCProvenanceReporter_TaskNotFound_StillRenders(t *testing.T) {
	sessions := memory.NewWorkSessionStore()
	// No tasks registered in the getter — simulates a session referencing
	// a deleted task ID. Reporter should not crash; row should surface
	// the missing-task hint.
	tasks := &stubTaskGetter{tasks: map[string]*model.Task{}}
	_, err := sessions.BeginWorkSession(context.Background(), model.BeginWorkSession{
		AgentID: "agent-1", TaskID: "ghost-task", RepoRoot: "/repo",
	})
	if err != nil {
		t.Fatalf("BeginWorkSession: %v", err)
	}
	rep := newReporter(t, sessions, tasks)

	rows, err := rep.ActiveProvenance(context.Background(), "/repo")
	if err != nil {
		t.Fatalf("ActiveProvenance: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows length = %d, want 1", len(rows))
	}
	if rows[0].TaskID != "ghost-task" {
		t.Errorf("TaskID = %q", rows[0].TaskID)
	}
	// Without task data we cannot run the policy; the reporter
	// surfaces the row but flags via the detail string. PrimerStatus
	// is unknown because the policy could not evaluate the session.
	if rows[0].PrimerStatus != provenance.PrimerStatusUnknown {
		t.Errorf("PrimerStatus = %q, want %q", rows[0].PrimerStatus, provenance.PrimerStatusUnknown)
	}
	if rows[0].PolicyOwner != "weft-local" {
		t.Errorf("PolicyOwner = %q", rows[0].PolicyOwner)
	}
}
