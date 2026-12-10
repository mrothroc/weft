package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

// TestAuthorshipContinuity_EndToEnd exercises ADR 0001 through the REAL plugin
// request path (p.HandleRequest), not through service internals, because the
// property being protected is about what an agent can actually do with the
// `tasks` and `designs` tools.
//
// It pins two things that used to be false at once:
//
//  1. CLAIM CONTINUITY — the author's claim survives the whole design path.
//     It used to be cleared by the system partway through `designs store`,
//     leaving the task at ready_for_implementation owned by nobody.
//  2. RECORDED AUTHORSHIP — the approved design carries the author's identity,
//     read back out of the store rather than out of the handler's response.
//
// Together these are what make "the agent that implements is the agent that
// designed" checkable at all: (1) removes the handoff on the common path, and
// (2) supplies the evidence needed when the claim genuinely was released.
func TestAuthorshipContinuity_EndToEnd(t *testing.T) {
	ctx := context.Background()
	store, err := pluginsqlite.New(filepath.Join(t.TempDir(), "authorship.db"), t.TempDir(), false)
	if err != nil {
		t.Fatalf("pluginsqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	proj, err := store.CreateProject(ctx, model.CreateProject{Name: "authorship", Description: "d"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{
		Title:     "design then implement",
		ProjectID: proj.ID,
		Status:    string(model.TaskStatusNeedsDesign),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	p, err := New("", WithStore(store))
	if err != nil {
		t.Fatalf("New plugin: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	const author = "agent-AUTHOR"

	if _, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action": "claim", "task_id": task.ID, "agent_id": author,
	})); err != nil {
		t.Fatalf("claim by author: %v", err)
	}

	// No agent_id on the design store: authorship must be resolved from the
	// task's current claimant. This is the common path — an agent that holds
	// the task while designing should not have to restate who it is.
	if _, err := p.HandleRequest(ctx, "designs", mustMarshal(t, testfixture.DesignInput(map[string]any{"action": "store", "task_id": task.ID}, approvedDesignReviewContent(t)))); err != nil {
		t.Fatalf("designs store: %v", err)
	}
	if _, err := p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{
		"action": "review", "task_id": task.ID,
	})); err != nil {
		t.Fatalf("designs review: %v", err)
	}

	after, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if after.Status != model.TaskStatusDesignReady {
		t.Fatalf("task status = %q, want %q (structural review must preserve it)",
			after.Status, model.TaskStatusDesignReady)
	}

	// (1) Claim continuity.
	if after.ClaimedBy != author {
		rows, _ := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
		for _, r := range rows {
			t.Logf("  history: %-24s -> %-24s by %-16s (%s)", r.FromStatus, r.ToStatus, r.ChangedBy, r.Reason)
		}
		t.Fatalf("ClaimedBy = %q, want %q: the design path released the author's claim, "+
			"leaving the task unowned at %s so any agent may claim work it never designed",
			after.ClaimedBy, author, after.Status)
	}

	// (2) Recorded authorship, read back from the store.
	design, err := store.GetDesignByTaskID(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetDesignByTaskID: %v", err)
	}
	if design.Author != author {
		t.Fatalf("design.Author = %q, want %q resolved from the task claimant", design.Author, author)
	}
	if design.Status != string(model.DesignStatusDraft) {
		t.Fatalf("design.Status = %q, want draft", design.Status)
	}
	attestHandlerDesign(t, p, task.ID)
	approved, err := store.GetTask(ctx, task.ID)
	if err != nil || approved.Status != model.TaskStatusReadyForImplementation || approved.ClaimedBy != author {
		t.Fatalf("attestation lost author continuity: %+v / %v", approved, err)
	}

}

// TestDesignStoreRefusesUnresolvableAuthorship is the population-closure
// behaviour that the fail-open treatment of UNDETERMINED depends on.
//
// UNDETERMINED (an approved design with no recorded author) is ALLOWED, which
// is only defensible while that population is closed and shrinking. If an agent
// could still mint an author-less design, fail-open would be a permanent,
// trivially-reachable bypass: store the design anonymously, get it approved,
// and every subsequent claim is admitted without an authorship check.
//
// So the create boundary refuses rather than storing an empty author, and it
// must say how to proceed — a refusal an agent cannot act on is its own defect.
func TestDesignStoreRefusesUnresolvableAuthorship(t *testing.T) {
	ctx := context.Background()
	store, err := pluginsqlite.New(filepath.Join(t.TempDir(), "noauthor.db"), t.TempDir(), false)
	if err != nil {
		t.Fatalf("pluginsqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	proj, err := store.CreateProject(ctx, model.CreateProject{Name: "noauthor", Description: "d"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	// Unclaimed task: there is no claimant to fall back to.
	task, err := store.CreateTask(ctx, model.CreateTask{
		Title: "unclaimed", ProjectID: proj.ID, Status: string(model.TaskStatusTodo),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	p, err := New("", WithStore(store))
	if err != nil {
		t.Fatalf("New plugin: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	_, err = p.HandleRequest(ctx, "designs", mustMarshal(t, testfixture.DesignInput(map[string]any{"action": "store", "task_id": task.ID}, "<problem_analysis>a</problem_analysis><proposed_solution>b</proposed_solution>"+
		"<implementation_plan>c</implementation_plan>")))
	if err == nil {
		t.Fatal("designs store on an unclaimed task with no agent_id succeeded; " +
			"an author-less design would be permanently UNDETERMINED and, since UNDETERMINED is allowed, " +
			"would be a standing bypass of the authorship check")
	}

	// The refusal must be actionable: both remedies named, and the reason the
	// field exists at all, so an agent can recover without reading the source.
	msg := err.Error()
	for _, want := range []string{
		"pass agent_id explicitly",
		"tasks action=claim task_id=" + strconv.Quote(task.ID) + " agent_id=<agent_id>",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal does not mention %q; an agent cannot act on it\ngot: %s", want, msg)
		}
	}

	// And nothing may have been persisted — a refused create that still wrote a
	// row would leave exactly the author-less design this guard exists to prevent.
	if _, err := store.GetDesignByTaskID(ctx, task.ID); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("expected no design row after a refused create, got err=%v", err)
	}
}

// seedApprovedDesign drives a task through the real design path with `author`
// holding it, and returns the task id sitting at ready_for_implementation with
// an approved, authored design attached.
func seedApprovedDesign(t *testing.T, p *Plugin, store *pluginsqlite.SQLiteStore, projectID, author string) string {
	t.Helper()
	ctx := context.Background()
	task, err := store.CreateTask(ctx, model.CreateTask{
		Title: "design then implement", ProjectID: projectID,
		Status: string(model.TaskStatusNeedsDesign),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action": "claim", "task_id": task.ID, "agent_id": author,
	})); err != nil {
		t.Fatalf("claim by author: %v", err)
	}
	if _, err := p.HandleRequest(ctx, "designs", mustMarshal(t, testfixture.DesignInput(map[string]any{"action": "store", "task_id": task.ID}, approvedDesignReviewContent(t)))); err != nil {
		t.Fatalf("designs store: %v", err)
	}
	attestHandlerDesign(t, p, task.ID)

	// Release the author's claim so the task is re-claimable. This models the
	// legitimate case the predicate exists for: the author is GONE (crashed,
	// timed out, reassigned), so claim continuity cannot help and the
	// authorship question is asked for real.
	if _, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action": "release", "task_id": task.ID, "agent_id": author, "reason": "author went away",
	})); err != nil {
		t.Fatalf("release: %v", err)
	}
	return task.ID
}

// TestClaimAuthorship_EnforcedRefusesAMismatchAndAdmitsTheAuthor is the
// headline behaviour: with enforcement ON, an agent that did not write the
// approved design cannot claim the implementation work, and the agent that did
// still can.
func TestClaimAuthorship_EnforcedRefusesAMismatchAndAdmitsTheAuthor(t *testing.T) {
	ctx := context.Background()
	store, err := pluginsqlite.New(filepath.Join(t.TempDir(), "enforce.db"), t.TempDir(), false)
	if err != nil {
		t.Fatalf("pluginsqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	proj, err := store.CreateProject(ctx, model.CreateProject{Name: "enforce", Description: "d"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	p, err := New("", WithStore(store), WithClaimAuthorshipEnforcement())
	if err != nil {
		t.Fatalf("New plugin: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	const author = "agent-AUTHOR"
	taskID := seedApprovedDesign(t, p, store, proj.ID, author)

	// An agent that never wrote this design must be REFUSED, and the refusal
	// must say why rather than being an opaque "cannot claim".
	_, err = p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action": "claim", "task_id": taskID, "agent_id": "agent-INTERLOPER",
	}))
	if err == nil {
		after, _ := store.GetTask(ctx, taskID)
		t.Fatalf("an agent that did not author the design claimed it successfully (claimed_by=%q); "+
			"this is the design-then-delegate failure the whole mechanism exists to prevent", after.ClaimedBy)
	}
	msg := err.Error()
	for _, want := range []string{author, "agent-INTERLOPER", "context primer"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal does not mention %q; an operator cannot tell what went wrong\ngot: %s", want, msg)
		}
	}

	// And nothing may have been written by the refused claim.
	afterRefusal, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if afterRefusal.ClaimedBy != "" || afterRefusal.Status == model.TaskStatusClaimed {
		t.Fatalf("refused claim still mutated the task: status=%s claimed_by=%q",
			afterRefusal.Status, afterRefusal.ClaimedBy)
	}

	// The author is admitted.
	if _, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action": "claim", "task_id": taskID, "agent_id": author,
	})); err != nil {
		t.Fatalf("the design's own author was refused: %v", err)
	}
	afterAuthor, _ := store.GetTask(ctx, taskID)
	if afterAuthor.ClaimedBy != author {
		t.Fatalf("claimed_by = %q, want %q", afterAuthor.ClaimedBy, author)
	}
}

func TestClaimAuthorship_HandlerMapsWaiverAndSurfacesSummary(t *testing.T) {
	ctx := context.Background()
	store, err := pluginsqlite.New(filepath.Join(t.TempDir(), "waiver.db"), t.TempDir(), false)
	if err != nil {
		t.Fatalf("pluginsqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	proj, err := store.CreateProject(ctx, model.CreateProject{Name: "waiver", Description: "d"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	p, err := New("", WithStore(store), WithClaimAuthorshipEnforcement())
	if err != nil {
		t.Fatalf("New plugin: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	taskID := seedApprovedDesign(t, p, store, proj.ID, "agent-AUTHOR")
	raw, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action":                "claim",
		"task_id":               taskID,
		"agent_id":              "agent-IMPLEMENTER",
		"design_cleared_by":     "release-manager",
		"design_cleared_reason": "author unavailable during incident",
	}))
	if err != nil {
		t.Fatalf("claim with audited handoff: %v", err)
	}
	var response struct {
		ClaimedBy  string `json:"claimed_by"`
		Authorship *struct {
			Outcome string `json:"outcome"`
			Reason  string `json:"reason"`
		} `json:"authorship"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatalf("decode claim response: %v\nraw: %s", err, raw)
	}
	if response.ClaimedBy != "agent-IMPLEMENTER" {
		t.Fatalf("claimed_by=%q, want agent-IMPLEMENTER", response.ClaimedBy)
	}
	if response.Authorship == nil || response.Authorship.Outcome != "WAIVED" {
		t.Fatalf("authorship=%+v, want WAIVED summary\nraw: %s", response.Authorship, raw)
	}
	for _, want := range []string{"release-manager", "author unavailable during incident"} {
		if !strings.Contains(response.Authorship.Reason, want) {
			t.Errorf("authorship reason %q does not contain %q", response.Authorship.Reason, want)
		}
	}

	rows, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: taskID})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("waived claim wrote no status audit row")
	}
	claimReason := rows[len(rows)-1].Reason
	for _, want := range []string{"release-manager", "author unavailable during incident"} {
		if !strings.Contains(claimReason, want) {
			t.Errorf("claim audit reason %q does not contain %q", claimReason, want)
		}
	}
}

// TestClaimAuthorship_ObserveModeIsTheDefaultAndAdmits pins the deliberate
// default. Under the daemon a worker claims under its WORKER identity, so the
// recorded author is a worker id and a different worker picking up the
// implementation is a genuine mismatch. Refusing by default could stall
// daemon-driven burndown, so the default evaluates and reports but admits.
//
// A guarantee that is off by default and documented beats one that is on by
// default and gets disabled in anger.
func TestClaimAuthorship_ObserveModeIsTheDefaultAndAdmits(t *testing.T) {
	ctx := context.Background()
	store, err := pluginsqlite.New(filepath.Join(t.TempDir(), "observe.db"), t.TempDir(), false)
	if err != nil {
		t.Fatalf("pluginsqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	proj, err := store.CreateProject(ctx, model.CreateProject{Name: "observe", Description: "d"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// NOTE: no WithClaimAuthorshipEnforcement — this is the shipped default.
	p, err := New("", WithStore(store))
	if err != nil {
		t.Fatalf("New plugin: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	taskID := seedApprovedDesign(t, p, store, proj.ID, "agent-AUTHOR")

	if _, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action": "claim", "task_id": taskID, "agent_id": "agent-INTERLOPER",
	})); err != nil {
		t.Fatalf("observe mode refused a claim; the default must ADMIT and report, "+
			"or enabling authorship checking silently changes daemon behaviour: %v", err)
	}
	after, _ := store.GetTask(ctx, taskID)
	if after.ClaimedBy != "agent-INTERLOPER" {
		t.Fatalf("claimed_by = %q, want the claim to have been admitted in observe mode", after.ClaimedBy)
	}
}

func attestHandlerDesign(t *testing.T, p *Plugin, taskID string) {
	t.Helper()
	ctx := context.Background()
	raw, err := p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{"action": "review", "task_id": taskID}))
	if err != nil {
		t.Fatal(err)
	}
	var review struct {
		ID string `json:"structural_review_id"`
	}
	if err := json.Unmarshal(raw, &review); err != nil {
		t.Fatal(err)
	}
	if _, err := p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{"action": "attest", "task_id": taskID, "structural_review_id": review.ID, "reviewer_id": "independent-design-reviewer", "reviewer_kind": "agent", "verdict": "APPROVED"})); err != nil {
		t.Fatal(err)
	}
}
