//go:build darwin || linux

package adhocorch

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestAOCapstone is the assembled-host capstone for the ad hoc orchestration
// release. Each named subtest observes one acceptance item at a user-visible
// boundary: a typed dispatch line, an exit code, a CLI JSON envelope, a row in
// the host's own stores, or a git ref. No assertion reads a log line.
func TestAOCapstone(t *testing.T) {
	aoAttribute(t, aoResolveBinary(t))

	// Subtests (1)-(4) and (8) share ONE happy-path dispatch, created lazily
	// against the PARENT test so its fixtures outlive the individual subtests
	// (t.TempDir cleans up at the scope that created it). Each subtest asserts
	// its own item from that run independently.
	parent := t
	var shared *aoHappyRun
	happy := func(t *testing.T) *aoHappyRun {
		t.Helper()
		if shared == nil {
			f := newAOFixture(parent, aoOptions{})
			shared = &aoHappyRun{fixture: f, result: f.dispatch(parent)}
			parent.Logf("shared happy-path dispatch: exit=%d\nstdout:\n%s\nstderr:\n%s",
				shared.result.code, shared.result.out, aoExcerpt(shared.result.stderr))
		}
		return shared
	}

	t.Run("1_design_review_implement_engines_reach_completed", func(t *testing.T) {
		run := happy(t)
		aoAssertTerminal(t, run.result, "completed")
		if status := run.fixture.taskStatus(t); status != "verified" {
			t.Errorf("process success status=%q want verified", status)
		}

		witnesses := run.fixture.witnesses(t)
		design, review, implement := aoStages(t, witnesses)

		if design.Engine != "codex" {
			t.Errorf("design engine=%q want codex", design.Engine)
		}
		if got := design.argValue("-m", 1); got != "ao-design-model" {
			t.Errorf("design model=%q want ao-design-model (argv=%v)", got, design.Argv)
		}
		if !aoArgvContains(design.Argv, `model_reasoning_effort="high"`) {
			t.Errorf("design effort is not high: argv=%v", design.Argv)
		}

		if review.Engine != "pi" {
			t.Errorf("review engine=%q want pi, a different engine from the design stage", review.Engine)
		}
		if got := review.argValue("--model", 1); got != "ao-review-model" {
			t.Errorf("review model=%q want ao-review-model (argv=%v)", got, review.Argv)
		}

		if implement.Engine != "codex" {
			t.Errorf("implement engine=%q want codex, the design engine", implement.Engine)
		}
		if got := implement.argValue("-m", 1); got != "ao-design-model" {
			t.Errorf("implement model=%q want ao-design-model", got)
		}
		if !aoArgvContains(implement.Argv, `model_reasoning_effort="medium"`) {
			t.Errorf("implement effort is not medium: argv=%v", implement.Argv)
		}

		// The same three settings are what the host recorded per stage, and every
		// stage ran in the run's own provisioned workspace.
		visits := aoVisits(t, run.fixture.runState(t, ""))
		for stage, want := range map[string]string{"needs_design": "codex", "design_ready": "pi", "implement_design": "codex"} {
			visit, ok := visits[stage]
			if !ok {
				t.Fatalf("run state has no visit for stage %q; visits=%v", stage, visits)
			}
			if visit.SelectedEngine != want {
				t.Errorf("stage %q selected engine=%q want %q", stage, visit.SelectedEngine, want)
			}
		}
		aoWorkspaceRoot(t, run.fixture, witnesses)
	})

	t.Run("2_design_stored_through_hook_by_executing_agent", func(t *testing.T) {
		run := happy(t)
		design, _, _ := aoStages(t, run.fixture.witnesses(t))
		state := run.fixture.runState(t, "")

		stored := run.fixture.object(t, "designs", "get_by_task", "--task-id", run.fixture.task)
		author := e2eutil.StringField(t, stored, "author")
		if author != state.AuthorRef {
			t.Errorf("stored design author=%q, the executing agent (run author_ref) is %q", author, state.AuthorRef)
		}
		content := e2eutil.StringField(t, stored, "content")
		for _, section := range aoSections() {
			if !strings.Contains(content, section) {
				t.Errorf("stored design content is missing section %q", section)
			}
		}

		// The design prompt names the declared artifact paths and never instructs
		// the engine to call the design CLI: the runner owns storage and review.
		if !strings.Contains(design.Prompt, ".weft/artifacts/problem_analysis.md") {
			t.Errorf("design prompt does not name the declared artifact paths: %s", aoExcerpt(design.Prompt))
		}
		for _, forbidden := range []string{"weft designs", "designs action=store", "designs --action=store"} {
			if strings.Contains(design.Prompt, forbidden) {
				t.Errorf("design prompt tells the engine to store the design itself (%q): %s", forbidden, aoExcerpt(design.Prompt))
			}
		}
	})

	t.Run("3_attestation_reviewer_independent_and_before_implement", func(t *testing.T) {
		run := happy(t)
		state := run.fixture.runState(t, "")

		attestation := aoAttestation(t, run.fixture)
		reviewer := e2eutil.StringField(t, attestation, "reviewer_id")
		designAuthor := e2eutil.StringField(t, attestation, "design_author")
		claimant := e2eutil.StringField(t, attestation, "task_claimant")
		if reviewer == "" {
			t.Fatalf("attestation carries no reviewer id: keys=%v", aoKeys(attestation))
		}
		if reviewer == designAuthor {
			t.Errorf("reviewer %q is the design author", reviewer)
		}
		if reviewer == claimant {
			t.Errorf("reviewer %q is the task claimant", reviewer)
		}
		if got := e2eutil.StringField(t, attestation, "reviewer_kind"); got != "agent" {
			t.Errorf("reviewer_kind=%q want agent", got)
		}
		if got := e2eutil.StringField(t, attestation, "verdict"); got != "APPROVED" {
			t.Errorf("verdict=%q want APPROVED", got)
		}
		if designAuthor != state.AuthorRef {
			t.Errorf("attested design author=%q, run author_ref=%q", designAuthor, state.AuthorRef)
		}

		// The reviewer recorded by the plugin is the principal the host issued for
		// the independent stage: the two stores agree.
		reviewVisit, ok := aoVisits(t, state)["design_ready"]
		if !ok {
			t.Fatalf("run state has no design_ready visit")
		}
		if reviewVisit.ActorRef != reviewer {
			t.Errorf("run state review principal=%q, attestation reviewer=%q", reviewVisit.ActorRef, reviewer)
		}
		if reviewVisit.IndependentOf != "needs_design" {
			t.Errorf("review visit independent_of=%q want needs_design", reviewVisit.IndependentOf)
		}

		// Approval strictly precedes the implement stage on the wire.
		approval := aoStateIndex(t, run.result.out, "design_resume")
		implement := aoStateIndex(t, run.result.out, "implement_design")
		if approval < 0 || implement < 0 {
			t.Fatalf("wire is missing the design_resume (%d) or implement_design (%d) state entry:\n%s",
				approval, implement, aoExcerpt(run.result.out))
		}
		if approval > implement {
			t.Errorf("design_resume entered at %d, after implement_design at %d: review did not precede implementation", approval, implement)
		}
	})

	t.Run("4_implement_resumes_design_session_not_reviewer", func(t *testing.T) {
		run := happy(t)
		design, review, implement := aoStages(t, run.fixture.witnesses(t))
		state := run.fixture.runState(t, "")

		session := design.Session
		if session == "" {
			t.Fatalf("design invocation recorded no session id: %v", design)
		}
		recorded, ok := state.Sessions["needs_design"]
		if !ok {
			t.Fatalf("run state recorded no design affinity session: %v", state.Sessions)
		}
		if recorded.SessionID != session {
			t.Errorf("recorded design session=%q, engine emitted %q", recorded.SessionID, session)
		}
		if recorded.Model != "ao-design-model" {
			t.Errorf("recorded design session model=%q want ao-design-model", recorded.Model)
		}
		if recorded.Engine != "codex" {
			t.Errorf("recorded design session engine=%q want codex", recorded.Engine)
		}

		if !implement.resumed() {
			t.Errorf("implement stage did not resume a session: argv=%v", implement.Argv)
		}
		if got := implement.argValue("resume", 1); got != session {
			t.Errorf("implement resumed %q, the design session is %q (argv=%v)", got, session, implement.Argv)
		}
		if got := implement.argValue("-m", 1); got != "ao-design-model" {
			t.Errorf("implement re-passed model=%q want ao-design-model", got)
		}
		if !aoArgvContains(implement.Argv, `model_reasoning_effort="medium"`) {
			t.Errorf("implement re-passed no medium effort: argv=%v", implement.Argv)
		}

		if review.Session != "" {
			for _, arg := range implement.Argv {
				if strings.Contains(arg, review.Session) {
					t.Errorf("implement argv carries the REVIEWER session %q: argv=%v", review.Session, implement.Argv)
				}
			}
		}
	})

	t.Run("5_every_bound_gate_runs_and_a_refusal_is_gate_refused", func(t *testing.T) {
		run := happy(t)
		roster := aoGateRoster(t, run.result.out)
		for _, name := range []string{"verification", "acceptance_check"} {
			if !aoStringsContain(roster, name) {
				t.Errorf("gate roster %v omits the bound gate %q", roster, name)
			}
		}
		aoAssertGateEvaluated(t, run.result.out, "verification", "implement_design->verified")
		aoAssertGateRows(t, run.fixture, map[string]string{
			"verification":     "passed",
			"acceptance_check": "not_applicable",
		})
		acceptance := aoFind(aoParse(run.result.out), "gate", "acceptance_check")
		if len(acceptance) != 1 || acceptance[0].get("edge") != "implement_design->verified" ||
			acceptance[0].get("audit") != "confirmed" || acceptance[0].get("evaluation_attempt") != "1" ||
			acceptance[0].get("outcome") != "not_applicable" || acceptance[0].get("policy") != "continue" ||
			!strings.HasPrefix(acceptance[0].get("gate_reason"), "AC not evaluated.") {
			t.Fatalf("want one acknowledged path-free acceptance skip, got %v", acceptance)
		}
		if got := aoGateRowEvaluatedPass(t, run.fixture, "acceptance_check"); got != "absent" {
			t.Fatalf("path-free acceptance persisted evaluated_pass=%s, want absent", got)
		}

		refused := newAOFixture(t, aoOptions{process: aoRefusalYAML(), title: "ao refusal fixture"})
		result := refused.dispatch(t)
		aoAssertTerminal(t, result, "gate_refused")
		aoAssertNoValidatedResult(t, result.out, "a refused run")
		planted := aoFind(aoParse(result.out), "gate", "fixture_ao_unroutable")
		if len(planted) != 1 {
			t.Fatalf("expected one record for the planted gate, got %d:\n%s", len(planted), aoExcerpt(result.out))
		}
		if got := planted[0].get("outcome"); got != "unavailable" {
			t.Errorf("planted gate outcome=%q want unavailable", got)
		}
		if got := planted[0].get("policy"); got != "fail" {
			t.Errorf("planted gate policy=%q want fail", got)
		}
	})

	t.Run("evaluated_design_refusal", aoEvaluatedDesignRefusal)

	t.Run("6_stage_range_stops_on_arrival", func(t *testing.T) {
		const entry, end = "needs_design", "ready_for_implementation"
		f := newAOFixture(t, aoOptions{title: "ao stage-range fixture"})
		result := f.dispatch(t, "--stage-range", entry+".."+end)
		aoAssertTerminal(t, result, "range_completed")

		acks := aoStateAcks(t, result.out)
		if len(acks) == 0 {
			t.Fatalf("range run reported no workflow state entries:\n%s", aoExcerpt(result.out))
		}
		if got := acks[len(acks)-1].get("state"); got != end {
			t.Errorf("last entered state=%q want %q:\n%s", got, end, aoExcerpt(result.out))
		}
		for _, beyond := range []string{"design_claimed", "implement_design", "verified"} {
			if aoStateIndex(t, result.out, beyond) >= 0 {
				t.Errorf("range run entered %q, which is outside the requested range", beyond)
			}
		}
		// Arrival at the end still delivers the work the corridor produced: the
		// design artifacts and the review verdict are committed on the lease
		// branch, so the run's captured result is a validated one.
		arrival := aoResultLine(t, result.out)
		if got := arrival.get("result"); got != "validated" {
			t.Errorf("stage-range result=%q want validated: %s", got, arrival.raw)
		}
		if arrival.get("head") == "" {
			t.Errorf("stage-range result carries no head: %s", arrival.raw)
		}
		if got := f.taskStatus(t); got != end {
			t.Errorf("task status after the range run=%q want %q", got, end)
		}

		// The end state's work is excluded; the stages inside the range ran.
		var codex, review int
		for _, w := range f.witnesses(t) {
			switch w.Engine {
			case "codex":
				codex++
			case "pi":
				review++
			}
		}
		if codex != 1 {
			t.Errorf("range run executed %d codex stages, want only the design stage", codex)
		}
		if review != 1 {
			t.Errorf("range run executed %d review stages, want 1", review)
		}
	})

	t.Run("7_host_owned_lease_acquired_renewed_released", func(t *testing.T) {
		// One stage is held in flight just past a renewal cadence, so the lease's
		// own expiry advance is observable without inflating the run.
		const hold = 13 * time.Second
		f := newAOFixture(t, aoOptions{title: "ao lease fixture", stageDelay: hold})
		var result aoResult
		aoDiagnoseOnFailure(t, f, &result)
		if live := aoLiveGrants(t, f); len(live) != 0 {
			t.Fatalf("the lease store already holds live grants before dispatch: %v", live)
		}

		pending := f.start(t, 150*time.Second, f.dispatchArgs()...)
		expiries := f.observeExpiries(t, pending, 60*time.Second)
		result = pending.result(t)
		aoAssertTerminal(t, result, "completed")

		if len(expiries) < 2 {
			t.Fatalf("the lease expiry never advanced while a stage was in flight: observed %v", expiries)
		}
		grants := f.grants(t)
		if len(grants) != 1 {
			t.Fatalf("expected exactly one grant for the run, got %d: %v", len(grants), grants)
		}
		grant := grants[0]
		if !adhoclease.GrantReleased(grant.State) {
			t.Errorf("the grant is still live after a terminal outcome: state=%q", grant.State)
		}
		if !grant.TerminalOperationID.Valid || grant.TerminalOperationID.String == "" {
			t.Fatalf("the released grant recorded no terminal operation: %+v", grant)
		}
		if grant.SourceRoot != f.root {
			t.Errorf("grant source root=%q want the dispatched project %q", grant.SourceRoot, f.root)
		}
		if got := grant.TaskRef.String; got != f.task {
			t.Errorf("grant task ref=%q want %q", got, f.task)
		}
		terminal := f.operation(t, grant.TerminalOperationID.String)
		if terminal.State != "confirmed" {
			t.Errorf("the grant's terminal operation is %q, want confirmed", terminal.State)
		}
		if terminal.Kind != "complete" {
			t.Errorf("the completed run's terminal operation kind=%q want complete", terminal.Kind)
		}

		// The failure path releases the lease too.
		refused := newAOFixture(t, aoOptions{process: aoRefusalYAML(), title: "ao refusal lease fixture"})
		aoAssertTerminal(t, refused.dispatch(t), "gate_refused")
		if live := aoLiveGrants(t, refused); len(live) != 0 {
			t.Errorf("a gate refusal left live grants: %v", live)
		}
		refusedGrants := refused.grants(t)
		if len(refusedGrants) != 1 {
			t.Fatalf("expected exactly one grant for the refused run, got %d: %v", len(refusedGrants), refusedGrants)
		}
		refusedGrant := refusedGrants[0]
		if !refusedGrant.TerminalOperationID.Valid || refusedGrant.TerminalOperationID.String == "" {
			t.Fatalf("the refused grant recorded no terminal operation: %+v", refusedGrant)
		}
		refusedTerminal := refused.operation(t, refusedGrant.TerminalOperationID.String)
		if refusedTerminal.State != "confirmed" {
			t.Errorf("the refused grant's terminal operation is %q, want confirmed", refusedTerminal.State)
		}
		if refusedTerminal.Kind != "fail" {
			t.Errorf("the refused run's terminal operation kind=%q want fail", refusedTerminal.Kind)
		}
	})

	t.Run("8_result_branch_retained_and_nothing_pushed", func(t *testing.T) {
		run := happy(t)
		line := aoResultLine(t, run.result.out)
		if got := line.get("result"); got != "validated" {
			t.Errorf("result status=%q want validated: %s", got, line.raw)
		}
		ref, base, head := line.get("ref"), line.get("base"), line.get("head")
		for _, field := range []struct{ name, value string }{{"ref", ref}, {"base", base}, {"head", head}} {
			if field.value == "" {
				t.Fatalf("result line omitted %s: %s", field.name, line.raw)
			}
		}
		if head == base {
			t.Fatalf("the run delivered no commit: base=%s head=%s", base, head)
		}
		if got := aoGitOK(t, run.fixture.root, "rev-parse", ref); got != head {
			t.Errorf("retained branch %s is %s, the printed head is %s", ref, got, head)
		}
		commits := strings.Fields(aoGitOK(t, run.fixture.root, "log", "--format=%H", base+".."+head))
		if len(commits) < 2 {
			t.Errorf("base..head holds %d commit(s); want the run's work commits: %v", len(commits), commits)
		}
		subjects := aoGitOK(t, run.fixture.root, "log", "--format=%s", base+".."+head)
		for _, want := range []string{"ao design artifacts", "ao implement result"} {
			if !strings.Contains(subjects, want) {
				t.Errorf("the retained branch lost the %q commit: %q", want, subjects)
			}
		}

		if remote := aoGitOK(t, run.fixture.root, "for-each-ref", "refs/remotes"); remote != "" {
			t.Errorf("the source repo has remote-tracking refs, so something was pushed:\n%s", remote)
		}
		if pushed := aoGitOK(t, run.fixture.remote, "for-each-ref"); pushed != "" {
			t.Errorf("the configured remote received refs:\n%s", pushed)
		}
	})

	t.Run("9_large_listing_over_cli_and_mcp", func(t *testing.T) {
		const (
			taskCount        = 20
			descriptionBytes = 64 << 10
			threshold        = 1 << 20
		)

		f := newAOFixture(t, aoOptions{title: "ao listing fixture"})
		// The listing tasks live in their own project so the item count is exact:
		// the fixture's own task belongs to the fixture project.
		project := e2eutil.StringField(t, f.object(t, "projects", "create", "--name", "ao listing project"), "id")
		description := aoListingDescription(descriptionBytes)
		design := aoDesignBody(descriptionBytes)
		ids := make([]string, 0, taskCount)
		for i := 0; i < taskCount; i++ {
			ids = append(ids, f.newTask(t, project, fmt.Sprintf("ao-listing-%02d", i), description))
		}

		// The same fixture tasks carry a stored design: the large listing carries
		// the task rows and none of their design bodies.
		session := e2eutil.StartMCPWithBinary(t, f.binary, f.db, f.root, f.env...)
		for _, id := range ids {
			e2eutil.ToolObject(t, session.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": id, "agent_id": "ao-listing-fixture"}, design)))
		}

		// --json is required: a list-shaped plugin action renders a table by default
		// and only emits the raw JSON envelope when it is set.
		cliOutput := f.run(t, "tasks", "list", "--project-id", project, "--limit", "200", "--json")
		if len(cliOutput) <= threshold {
			t.Fatalf("CLI listing response: got %d bytes, want more than %d", len(cliOutput), threshold)
		}
		if got := len(aoItems(t, aoDecode(t, cliOutput))); got != taskCount {
			t.Fatalf("CLI listing items: got %d, want %d", got, taskCount)
		}
		if strings.Contains(cliOutput, design[:256]) {
			t.Fatalf("the CLI listing embedded a stored design body")
		}

		mcpText := e2eutil.ToolText(t, session.CallTool("tasks", map[string]any{
			"action":     "list",
			"project_id": project,
			"limit":      200,
		}))
		if len(mcpText) <= threshold {
			t.Fatalf("MCP listing response: got %d bytes, want more than %d", len(mcpText), threshold)
		}
		if got := len(aoItems(t, aoDecode(t, mcpText))); got != taskCount {
			t.Fatalf("MCP listing items: got %d, want %d", got, taskCount)
		}
		if strings.Contains(mcpText, design[:256]) {
			t.Fatalf("the MCP listing embedded a stored design body")
		}

		// The same plugin session must still serve the next request correctly.
		task := e2eutil.ToolObject(t, session.CallTool("tasks", map[string]any{
			"action":  "get",
			"task_id": ids[0],
		}))
		if got := e2eutil.StringField(t, task, "description"); got != description {
			t.Fatalf("the request after the oversized listing returned %d description bytes, want %d", len(got), len(description))
		}
	})

	t.Run("10_todo_start_without_hook_takes_non_design_path", func(t *testing.T) {
		// The artifact-hook requirement belongs to the stages a run must REACH,
		// not to the workflow it loaded. This arm runs the bundled default
		// workflow from a todo task while the daemon owner does not advertise the
		// hook capability, so the design corridor's declared outputs exist in the
		// definition but are unreachable: the run must complete.
		//
		// The workflow is selected the way a project selects one: no tier-1 file
		// is shipped, and the project's configured process_name names the bundled
		// definition, so resolution really reaches the bundled software-engineering
		// lifecycle rather than the single-cycle no-workflow path.
		f := newAOFixture(t, aoOptions{stock: true, processName: aoStockProcess, title: "ao non-design fixture"})
		aoInstallHooklessPlugin(t, &f)
		aoAssertProjectPlugin(t, &f)

		result := f.dispatch(t)
		aoAssertTerminal(t, result, "completed")

		// A dispatch with no resolvable workflow still succeeds and still
		// delivers a result, so the mode is the boundary that proves this arm
		// exercised a workflow at all. Assert it before the acks, where its
		// absence would otherwise read as a missing state.
		if mode := aoField(t, result.out, "mode"); mode != "workflow" {
			t.Fatalf("the run did not select a workflow (mode=%q) for process %q:\n%s", mode, aoStockProcess, aoExcerpt(result.out))
		}

		if len(aoStateAcks(t, result.out)) == 0 {
			t.Fatalf("the run reported no workflow state entries:\n%s", aoExcerpt(result.out))
		}
		previous := -1
		for _, state := range []string{"todo", "claimed", "in_progress"} {
			index := aoStateIndex(t, result.out, state)
			if index < 0 {
				t.Errorf("the run never entered %q:\n%s", state, aoExcerpt(result.out))
				continue
			}
			if index < previous {
				t.Errorf("state %q was entered out of order:\n%s", state, aoExcerpt(result.out))
			}
			previous = index
		}
		for _, design := range []string{"needs_design", "design_ready", "design_resume", "design_claimed", "ready_for_implementation", "implement_design"} {
			if aoStateIndex(t, result.out, design) >= 0 {
				t.Errorf("the non-design path entered design state %q:\n%s", design, aoExcerpt(result.out))
			}
		}

		// A preflight refusal happens before any engine runs, so the recorded
		// engine invocation is the boundary that separates "the requirement was
		// scoped to the reachable stages" from "the run started and failed later".
		witnesses := f.witnesses(t)
		if len(witnesses) != 1 {
			t.Fatalf("the run executed %d engine stages, want the single non-design stage: %v", len(witnesses), witnesses)
		}

		// No typed dispatch record may carry the withheld-capability reason.
		for _, line := range aoParse(result.out) {
			for key, value := range line.fields {
				if value == "ARTIFACT_HOOK_UNAVAILABLE" {
					t.Errorf("the completed run reported %s=%s: %s", key, value, line.raw)
				}
			}
		}

		// The run whose hook requirement was scoped away still delivers a result.
		line := aoResultLine(t, result.out)
		if got := line.get("result"); got != "validated" {
			t.Errorf("result status=%q want validated: %s", got, line.raw)
		}
		ref, base, head := line.get("ref"), line.get("base"), line.get("head")
		if ref == "" || base == "" || head == "" {
			t.Fatalf("result line omitted a git boundary: %s", line.raw)
		}
		if head == base {
			t.Fatalf("the run delivered no commit: base=%s head=%s", base, head)
		}
		if got := aoGitOK(t, f.root, "rev-parse", ref); got != head {
			t.Errorf("retained branch %s is %s, the printed head is %s", ref, got, head)
		}
	})
}

func aoEvaluatedDesignRefusal(t *testing.T) {
	const message = "Explain how the author verifies the approved revision"
	f := newAOFixture(t, aoOptions{process: aoEvaluatedRefusalYAML(), title: "evaluated design refusal"})
	aoInstallRejectingReview(t, f)
	run := f.dispatch(t)
	terminal := aoTerminal(t, run.out)
	lines := aoParse(run.out)
	judgments := aoFind(lines, "gate", "design_review")
	if len(judgments) != 1 || judgments[0].get("provider") != "ao-review" ||
		judgments[0].get("edge") != "design_ready->design_resume" || judgments[0].get("outcome") != "rejected" ||
		judgments[0].get("audit") != "confirmed" || judgments[0].get("evaluation_attempt") != "1" {
		t.Fatalf("expected one acknowledged evaluated rejection after approval, terminal=%s\n%s\n%s", terminal.raw, aoExcerpt(run.out), aoExcerpt(run.stderr))
	}
	aoAssertTerminal(t, run, "gate_refused")
	if terminal.get("provider_terminal") != "confirmed" || terminal.get("report_kind") != "fail" || judgments[0].get("policy") != "fail" {
		t.Errorf("expected confirmed fail from the rejected gate: %s\n%s", terminal.raw, judgments[0].raw)
	}
	aoAssertNoValidatedResult(t, run.out, "evaluated design refusal")
	for _, stage := range []string{"design_resume", "design_claimed", "implement_design"} {
		if len(aoFind(lines, "state", stage)) != 0 {
			t.Errorf("advanced to %s after the refusal", stage)
		}
	}
	if findings := aoFind(lines, "message", message); len(findings) != 1 ||
		findings[0].get("type") != "fixture" || findings[0].get("severity") != "HIGH" {
		t.Errorf("CLI did not return the finding: %v", findings)
	}
	var history struct {
		Rows []executor.GateEvaluationRecord `json:"gate_evaluations"`
	}
	raw := f.run(t, "tasks", "list_gate_evaluations", "--task-id", f.task)
	want := gate.Violation{Type: "fixture", Severity: "HIGH", Description: message}
	if err := json.Unmarshal([]byte(raw), &history); err != nil || len(history.Rows) != 1 ||
		len(history.Rows[0].Violations) != 1 || history.Rows[0].Violations[0] != want {
		t.Fatalf("stored gate finding: %v, response=%s", err, aoExcerpt(raw))
	}
	aoAssertRefusalArtifactHistory(t, f, terminal.get("run"), judgments[0].get("gate_reason"))
}

func aoAssertRefusalArtifactHistory(t *testing.T, f aoFixture, runID, gateReason string) {
	t.Helper()
	db, ok := aoOpenDB(t, f.daemonDB)
	if !ok {
		t.Fatalf("host lease store %s does not exist", f.daemonDB)
	}
	defer func() { _ = db.Close() }()
	var raw []byte
	if err := db.QueryRowContext(t.Context(), "SELECT state_json FROM run_states WHERE run_id=?", runID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var state executor.RunState
	if err := json.Unmarshal(raw, &state); err != nil || len(state.StageVisits) != 2 ||
		state.StageVisits[0].Stage != "needs_design" || state.StageVisits[0].Status != "complete" ||
		state.StageVisits[1].Stage != "design_ready" || state.StageVisits[1].Status != "complete" {
		t.Fatalf("expected only completed author and reviewer visits: %v, visits=%v", err, state.StageVisits)
	}
	var review struct{ Data executor.ArtifactStageOutput }
	if err := json.Unmarshal([]byte(state.StageVisits[1].Output.Content), &review); err != nil ||
		review.Data.Receipt.Review != "approved" || gateReason != "reviewed approved revision "+review.Data.Receipt.Revision {
		t.Fatalf("gate did not evaluate the persisted approval: %v, reason=%q, receipt=%+v", err, gateReason, review.Data.Receipt)
	}
	rows, err := db.QueryContext(t.Context(),
		"SELECT state, payload FROM adhoc_operations WHERE run_id=? AND kind='artifact'", runID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	want := map[string]bool{"needs_design/prepare": true, "needs_design/publish": true,
		"design_ready/read": true, "design_ready/prepare": true, "design_ready/publish": true}
	for rows.Next() {
		var disposition string
		var journal []byte
		if err := rows.Scan(&disposition, &journal); err != nil {
			t.Fatal(err)
		}
		var payload struct {
			Value daemonproto.AdhocEffectOperation
		}
		if err := json.Unmarshal(journal, &payload); err != nil {
			t.Fatal(err)
		}
		command, err := daemonproto.DecodeTaskAdhocCommand(payload.Value.Command)
		if err != nil || command.Artifact == nil {
			t.Fatalf("artifact intent payload: %v", err)
		}
		op := command.Artifact.Binding.Stage + "/" + command.Artifact.Phase
		if !want[op] || disposition != "confirmed" {
			t.Errorf("unexpected artifact intent %s visit %d state %s", op, command.Artifact.Binding.Visit, disposition)
		}
		delete(want, op)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(want) != 0 {
		t.Errorf("missing confirmed artifact intents: %v", want)
	}
}

// aoHappyRun is the shared happy-path dispatch: one fixture, one completed run.
type aoHappyRun struct {
	fixture aoFixture
	result  aoResult
}

// aoStages maps the recorded invocations onto their stage roles. The design and
// implement stages run the same engine and are told apart by the resume token the
// host passes only to the continuing stage.
func aoStages(t *testing.T, list []aoWitness) (design, review, implement aoWitness) {
	t.Helper()
	var codex []aoWitness
	for _, w := range list {
		switch w.Engine {
		case "codex":
			codex = append(codex, w)
		case "pi":
			if review.Engine != "" {
				t.Fatalf("more than one review invocation: %v and %v", review, w)
			}
			review = w
		default:
			t.Fatalf("unexpected engine invocation %v", w)
		}
	}
	if len(codex) != 2 {
		t.Fatalf("expected the design and implement invocations on one engine, got %d: %v", len(codex), codex)
	}
	if codex[0].resumed() == codex[1].resumed() {
		t.Fatalf("cannot tell the design from the implement invocation: %v and %v", codex[0], codex[1])
	}
	if codex[0].resumed() {
		design, implement = codex[1], codex[0]
	} else {
		design, implement = codex[0], codex[1]
	}
	if review.Engine == "" {
		t.Fatalf("the review stage recorded no invocation")
	}
	return design, review, implement
}

func aoArgvContains(argv []string, want string) bool {
	for _, arg := range argv {
		if arg == want || strings.Contains(arg, want) {
			return true
		}
	}
	return false
}

func aoStringsContain(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func aoSections() []string {
	return []string{
		"problem_analysis",
		"proposed_solution",
		"implementation_plan",
		"technical_decisions",
		"testing_strategy",
		"risk_assessment",
	}
}

// aoListingDescription is the task-description payload of the listing fixture.
// It is deliberately different text from aoDesignBody: the listing must carry
// the descriptions and none of the stored design bodies.
func aoListingDescription(size int) string {
	const unit = "task description: bounded listing payload; "
	return strings.Repeat(unit, size/len(unit)+1)[:size]
}

// aoVisits indexes the recorded stage visits by stage name.
func aoVisits(t *testing.T, state aoRunState) map[string]aoVisit {
	t.Helper()
	out := map[string]aoVisit{}
	for _, visit := range state.Visits {
		if existing, ok := out[visit.Stage]; ok {
			t.Fatalf("stage %q was visited twice in one run: %+v and %+v", visit.Stage, existing, visit)
		}
		out[visit.Stage] = visit
	}
	if len(out) == 0 {
		t.Fatalf("run state recorded no stage visits")
	}
	return out
}

// aoAttestation reads the design approval readback: the stored design, its latest
// review and the independent attestation the plugin recorded.
func aoAttestation(t *testing.T, f aoFixture) map[string]any {
	t.Helper()
	design := f.object(t, "designs", "get_by_task", "--task-id", f.task)
	if valid, ok := design["approval_valid"].(bool); ok && !valid {
		t.Fatalf("the design approval is not valid: %v", design["approval_rule"])
	}
	attestation, ok := design["attestation"].(map[string]any)
	if !ok {
		t.Fatalf("the design readback carries no attestation object: keys=%v", aoKeys(design))
	}
	return attestation
}

// aoAssertGateRows reads the persisted gate evaluation records through the CLI:
// repository-state evidence independent of the live wire lines.
//
// No --json here: only the action named exactly "list" renders a table by
// default (internal/cli/pluginproxy/text_format.go isListAction), so this audit
// action already answers with the raw envelope.
// aoGateRowEvaluatedPass reads evaluated_pass for one gate from the persisted
// audit; the dispatch line carries the reason, not this field.
func aoGateRowEvaluatedPass(t *testing.T, f aoFixture, gate string) string {
	t.Helper()
	raw := f.run(t, "tasks", "list_gate_evaluations", "--task-id", f.task)
	var envelope struct {
		Rows []struct {
			GateName      string `json:"gate_name"`
			EvaluatedPass *bool  `json:"evaluated_pass"`
		} `json:"gate_evaluations"`
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatalf("gate evaluation envelope: %v\n%s", err, aoExcerpt(raw))
	}
	for _, row := range envelope.Rows {
		if row.GateName == gate {
			if row.EvaluatedPass == nil {
				return "absent"
			}
			return fmt.Sprint(*row.EvaluatedPass)
		}
	}
	t.Fatalf("no persisted %s row\n%s", gate, aoExcerpt(raw))
	return ""
}

func aoAssertGateRows(t *testing.T, f aoFixture, want map[string]string) {
	t.Helper()
	raw := f.run(t, "tasks", "list_gate_evaluations", "--task-id", f.task)
	var envelope struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
		Rows   []struct {
			GateName string `json:"gate_name"`
			Outcome  string `json:"outcome"`
			Policy   string `json:"policy_action"`
		} `json:"gate_evaluations"`
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatalf("gate evaluation envelope: %v\n%s", err, aoExcerpt(raw))
	}
	if envelope.Status != "ok" {
		t.Fatalf("gate evaluation audit status=%q reason=%q, want ok\n%s", envelope.Status, envelope.Reason, aoExcerpt(raw))
	}
	seen := map[string]int{}
	for _, row := range envelope.Rows {
		seen[row.GateName]++
		if expected, ok := want[row.GateName]; ok && row.Outcome != expected {
			t.Errorf("gate %s persisted outcome=%q want %q", row.GateName, row.Outcome, expected)
		}
	}
	for gate := range want {
		if seen[gate] != 1 {
			t.Errorf("gate %s has %d persisted rows, want 1\n%s", gate, seen[gate], aoExcerpt(raw))
		}
	}
}

// aoAssertNoValidatedResult requires that a run which delivered nothing reports
// no validated result. A run may still print a partial result record when the
// workspace was captured before the terminal outcome; what must never appear is
// the validated status reserved for a delivered result.
func aoAssertNoValidatedResult(t *testing.T, out, scenario string) {
	t.Helper()
	lines := aoFind(aoParse(out), "result", "")
	switch {
	case len(lines) > 1:
		t.Fatalf("%s reported %d result records, want at most one:\n%s", scenario, len(lines), aoExcerpt(out))
	case len(lines) == 1 && lines[0].get("result") == "validated":
		t.Errorf("%s reported a validated result: %s", scenario, lines[0].raw)
	}
}

// aoLiveGrants returns the grants that still hold authority.
func aoLiveGrants(t *testing.T, f aoFixture) []aoGrant {
	t.Helper()
	var live []aoGrant
	for _, grant := range f.grants(t) {
		if !adhoclease.GrantReleased(grant.State) {
			live = append(live, grant)
		}
	}
	return live
}

// observeExpiries samples the live grant's expiry repeatedly while the run is in
// flight and returns every distinct value it saw. A second value means the host
// renewed the lease, which is only observable from the host's own store: neither
// a log line nor anything the engine can see carries a renewal.
//
// Sampling stops as soon as two values are seen, when the process exits, or at
// the deadline — never later than the run it watches. The store is read through
// one handle for the whole watch: the sampler polls several times a second, and
// opening a connection per sample would leak a handle per interval.
//
// The host creates the lease store when the ad hoc run first acquires its grant
// (`internal/daemon/adhoclease`; daemon.db is host-owned), so the file can exist
// before the grants table does. While polling, that one not-yet-created
// condition is a reason to look again rather than a failure (the escalation
// wait in e2eutil makes the same distinction); every other read error fails
// immediately, and a watch that ends without ever reading the store reports the
// last one.
func (f aoFixture) observeExpiries(t *testing.T, pending *aoPending, within time.Duration) []string {
	t.Helper()
	deadline := time.Now().Add(within)
	var (
		seen    []string
		db      *sql.DB
		readErr error
	)
	defer func() {
		if db != nil {
			_ = db.Close()
		}
	}()
	unread := func() {
		if readErr != nil {
			t.Fatalf("read the host lease store while the run was in flight: %v", readErr)
		}
	}
	for {
		if db == nil {
			var ok bool
			db, ok = aoOpenDB(t, f.daemonDB)
			if !ok {
				db = nil
			}
		}
		if db != nil {
			grants, err := aoGrantRowsAttempt(db)
			switch {
			case err == nil:
				readErr = nil
				for _, grant := range grants {
					if adhoclease.GrantReleased(grant.State) {
						continue
					}
					if len(seen) == 0 || seen[len(seen)-1] != grant.ExpiresAt {
						seen = append(seen, grant.ExpiresAt)
					}
				}
			case aoGrantRowsWaitRetryable(err):
				readErr = err
			default:
				t.Fatalf("read adhoc_grants: %v", err)
			}
		}
		if len(seen) >= 2 {
			return seen
		}
		if !time.Now().Before(deadline) {
			unread()
			return seen
		}
		select {
		case <-pending.done:
			if len(seen) == 0 {
				unread()
			}
			return seen
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// newTask creates one task and returns its id.
func (f aoFixture) newTask(t *testing.T, project, title, description string) string {
	t.Helper()
	return e2eutil.StringField(t, f.object(t,
		"tasks", "create",
		"--project-id", project,
		"--name", title,
		"--description", description,
	), "id")
}

// aoStageDirectory is the one workspace the stages of a run executed in.
func aoStageDirectory(t *testing.T, list []aoWitness) string {
	t.Helper()
	dir := ""
	for _, w := range list {
		if w.Cwd == "" {
			continue
		}
		if dir == "" {
			dir = w.Cwd
			continue
		}
		if w.Cwd != dir {
			t.Fatalf("stages of one run executed in different directories: %q and %q", dir, w.Cwd)
		}
	}
	return dir
}

// aoWorkspaceRoot asserts the run executed in a provisioned workspace under the
// fixture's own runtime directory, never in the source checkout.
//
// The stub reports its PHYSICAL working directory (pwd -P), so both sides are
// compared after resolving symlinks: a temp root on a platform whose temp dir is
// itself a symlink would otherwise differ only in spelling.
func aoWorkspaceRoot(t *testing.T, f aoFixture, list []aoWitness) string {
	t.Helper()
	dir := aoStageDirectory(t, list)
	if dir == "" {
		t.Fatalf("no engine invocation recorded a working directory")
	}
	physical := func(path string) string {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatalf("resolve %q: %v", path, err)
		}
		return resolved
	}
	sep := string(os.PathSeparator)
	workspaces := physical(filepath.Join(f.runtime, "workspaces"))
	if !strings.HasPrefix(dir+sep, workspaces+sep) {
		t.Fatalf("the run executed outside the owned runtime workspaces %q: %q", workspaces, dir)
	}
	source := physical(f.root)
	if strings.HasPrefix(dir+sep, source+sep) {
		t.Fatalf("the run executed inside the source checkout: %q", dir)
	}
	return dir
}
