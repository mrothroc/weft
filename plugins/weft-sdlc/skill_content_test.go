package weftsdlc

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
)

// TestAgentDispatchBurndown_NoFalseGateEnforcementClaim reads the EMBEDDED
// skill source bytes. Discovery and rendering, followed by explicit install or
// the existing host-inferred refresh, propagate these into a client's skill
// directory. This test alone does not verify an installed copy; the hermetic
// TestInstallCheckAssetsRefreshAndNoWrites CLI test exercises that boundary.
//
// This pins a correction. The skill's design-as-primer bullet used to end
// with:
//
//	"Gate-enforced as of v9.1: retroactive primers (design attached after
//	 work-session start) are rejected at task completion and at the
//	 release_shipped deploy gate."
//
// No shipped mode performs that check. The installed cloud plugin serves no
// active_provenance method, stores no primer refs on its work sessions,
// gates completion on a needs-design ORIGIN in durable status history
// instead, and emits no primer subcheck from release_shipped; weft-local
// derives required primer kinds from the task's CURRENT state, which is
// never a design state at completion time, and no shipped workflow attaches
// a primer ref to a session at all.
//
// The bullet also created a live contradiction with the docs: this skill
// says claim ALL tasks before spawning ANY agent, while the topic said the
// primer must be APPROVED before the claim. The workflow YAML settles it —
// needs_design is a claimable state whose executor action IS design — so
// claim-first stays and the topic changed. Both halves are pinned below.
//
// Matching semantics: the body is collapsed with collapseForPhraseMatch, and
// every pattern is collapsed too (forbidden entries through
// forbiddenPhraseAppears, required entries through collapseForPhraseMatch).
// A pattern entry containing a hard-wrap newline stays live.
func TestAgentDispatchBurndown_NoFalseGateEnforcementClaim(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/agent-dispatch-burndown.md")
	if err != nil {
		t.Fatalf("read embedded skill: %v", err)
	}
	// Collapse whitespace runs: the skill is hard-wrapped, so a phrase
	// assertion sensitive to where the wrap lands is a false negative
	// waiting to happen.
	lower := collapseForPhraseMatch(string(body))

	forbidden := []struct {
		phrase string
		why    string
	}{
		{"gate-enforced as of v9.1", "no plugin enforces primer-attachment ordering"},
		{"are rejected at task completion and at the", "neither completion nor the deploy gate rejects on attachment ordering"},
		// RETIRED by ADR 0001 Amendment 4. The
		// unconditional form told a coordinator to claim on a dispatched
		// executor's behalf, which does not fail the claim-time authorship
		// check -- it removes the check's subject. A pre-claim precedes any
		// approved design, so authorship.Evaluate short-circuits to
		// NOT_APPLICABLE, and because EvaluateDesignAuthorship has exactly one
		// production caller (the claim path) it never re-runs. Forbidden rather
		// than merely unpinned so the wrong instruction cannot quietly return.
		{"claim all tasks before spawning any agent", "ADR 0001 Amendment 4: the executor claims its own task; a coordinator pre-claim removes the authorship check's subject"},
	}
	for _, f := range forbidden {
		if forbiddenPhraseAppears(lower, f.phrase) {
			t.Errorf("agent-dispatch-burndown.md contains retired false assurance %q: %s", f.phrase, f.why)
		}
	}

	required := []struct {
		phrase string
		why    string
	}{
		// Replaces the retired unconditional claim-first anchor above. Claim
		// order is still pinned -- claim precedes work -- but the INVOKER is
		// now part of the contract: for dispatched work the executor claims,
		// so the approved design's author and the claimant of record are the
		// same head and the authorship check has something to compare.
		{"the executor claims its own task as its first action", "ADR 0001 Amendment 4: the claimant must be the head that authors the design"},
		{"it removes its subject", "the skill must say WHY a pre-claim is wrong: the check is not refused, it is never evaluated"},
		{"must not write implementation code until the design is approved", "the boundary that IS real must be stated, or the correction trades over-promising for silence"},
		{"enforcement does not check attachment timestamps", "the skill must say what weft-local does and does not enforce"},
		{"agent-workflow-gates", "the canonical enforcement list lives in that topic"},
	}
	for _, r := range required {
		if !strings.Contains(lower, collapseForPhraseMatch(r.phrase)) {
			t.Errorf("agent-dispatch-burndown.md missing required anchor %q: %s", r.phrase, r.why)
		}
	}
}

// Matching semantics: the body is collapsed with collapseForPhraseMatch, and
// every pattern is collapsed too through forbiddenPhraseAppears. A re-wrap
// cannot kill an assertion, and a pattern entry containing a newline stays
// live.
func TestDeployCeremony_ShowsAuditedBypassCLI(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/deploy-ceremony.md")
	if err != nil {
		t.Fatalf("read embedded deploy ceremony skill: %v", err)
	}
	text := collapseForPhraseMatch(string(body))
	wantCommand := "weft releases update --release-id <id> --status deployed --allow-skip-code-review --operator <identity> --bypass-reason '<reason>'"
	if !forbiddenPhraseAppears(text, wantCommand) {
		t.Errorf("embedded deploy ceremony skill does not show the complete audited bypass CLI:\n%s", wantCommand)
	}
	if !forbiddenPhraseAppears(text, "same target checkout") {
		t.Error("embedded deploy ceremony skill does not require the bypass to run from the same target checkout")
	}
	if !forbiddenPhraseAppears(text, "rejects bare force") {
		t.Error("embedded deploy ceremony skill does not retain the bare-force rejection")
	}
}

// This literal guard pins the normal bundled deploy instructions, not their semantics.
func TestDeployCeremony_NormalLocalPathUsesScopedReview(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/deploy-ceremony.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	start := strings.Index(text, "5. **Run code review on the release artifacts.**")
	end := strings.Index(text, "6. **Run test verification")
	if start < 0 || end <= start {
		t.Fatal("normal review checklist step missing")
	}
	step := collapseForPhraseMatch(text[start:end])
	for _, phrase := range []string{
		"weft code review --project-id <p> --release-id <r>",
		"--root <absolute deploy root>", "--code-files", "--guidance",
		"deterministic static check", "the latest attempt per reviewer",
		"--base-ref <commit before the release’s first pr>", "a complete static pass suffices", "weft code attest", "including optional reviewers",
		"high/critical findings veto", "commit mismatch refuses deployment",
		"with no bypass flags",
	} {
		if !strings.Contains(step, phrase) {
			t.Errorf("normal local review missing anchor %q", phrase)
		}
	}
	if strings.Contains(step, "allow_skip_code_review") || strings.Contains(step, "--allow-skip-code-review") {
		t.Error("normal review step contains an emergency bypass instruction")
	}
	if !strings.Contains(text, "weft releases update --release-id <release_id> --status deployed") {
		t.Error("normal deploy command missing")
	}
}

// Matching semantics: the body is collapsed with collapseForPhraseMatch and
// every pattern is collapsed too through forbiddenPhraseAppears, so a re-wrap
// cannot kill an assertion.
//
// This literal-phrase guard pins the capability-conditional release review
// command and the measure-step prohibition against skipping a provider's own
// release review on total diff size alone (ADR 0017: it pins wordings, not
// meanings).
func TestDeployCeremony_NamesProviderReleaseKindReview(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/deploy-ceremony.md")
	if err != nil {
		t.Fatalf("read embedded deploy ceremony skill: %v", err)
	}
	text := collapseForPhraseMatch(string(body))
	required := []struct {
		phrase string
		why    string
	}{
		{"weft code review --help", "the reader must be told how to discover whether the active provider offers the release review kind"},
		{"`--review-kind` with a description that accepts `release`", "the capability check must name the flag and value that indicate support"},
		{"weft code review --review-kind release --release-id <id>", "the release-kind command must be given for providers that advertise it"},
		{"--base-ref <window-base-sha>", "the release-kind command must pass the release window base"},
		{"--root <absolute-deploy-root>", "the release-kind command must pass the absolute deploy root"},
		{"otherwise, use the existing release-scoped command without `--review-kind`", "providers without the release kind must keep the existing command"},
		{"weft code review --project-id <p> --release-id <r>", "the existing release-scoped command must remain"},
		{"when the active provider offers its own release review, run it and act on its answer.", "the diff-measure step must not invite skipping the provider's release review"},
		{"total diff size alone is never a reason to skip that review or to request the audited bypass.", "total diff size alone must not justify skipping review or requesting the bypass"},
		{"size goes to the operator only after the provider itself refuses or returns incomplete.", "size escalation must follow the provider's refusal or INCOMPLETE result"},
	}
	for _, r := range required {
		if !forbiddenPhraseAppears(text, r.phrase) {
			t.Errorf("deploy-ceremony.md missing required anchor %q: %s", r.phrase, r.why)
		}
	}
}

// Matching semantics: the body is collapsed with collapseForPhraseMatch; the
// patterns are raw (all single-line literals today). A pattern entry
// containing a newline would be permanently dead here.
func TestDeployCeremony_RequiresCommitBoundCIVerdict(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/deploy-ceremony.md")
	if err != nil {
		t.Fatalf("read embedded deploy ceremony skill: %v", err)
	}
	// Normalize prose: wrapping must not change whether the embedded skill
	// retains the required operator contract.
	lower := collapseForPhraseMatch(string(body))
	required := []struct {
		phrase string
		why    string
	}{
		{"8. **is the project's build/ci green on the exact deployed commit?**", "the build check must ask the operator a question"},
		{"create a separate tracked checklist entry", "the check must be tracked as its own checklist entry"},
		{"commands and captured output", "advice without evidence does not answer the question"},
		{"weft docs get --topic release-deploy-ceremony", "the skill must point at the served contract"},
		{"§ build/ci verdict on the deployed commit", "the pointer must name the section that owns the rules"},
		{"this skill is guidance, not runtime enforcement", "the skill is not an enforced gate"},
		{"a completed ci verdict on the deployed commit is required", "an agent that never reads the doc still cannot skip the check"},
		{"\"not failing\" never substitutes for a completed verdict", "running or cancelled must not read as a pass"},
	}
	for _, r := range required {
		if !strings.Contains(lower, r.phrase) {
			t.Errorf("deploy-ceremony.md missing required anchor %q: %s", r.phrase, r.why)
		}
	}
	// The served release-deploy-ceremony doc is the single source of truth
	// for the verdict rules (sdlc-contract TestReleaseDeployCeremony_
	// RequiresCommitBoundCIVerdict). A second copy here drifts silently.
	for _, rule := range []string{
		"no verdict yet → refuse",
		"record `ci_not_configured`",
		"require the returned revision to equal",
		"discover this project's ci before choosing a status command",
	} {
		if strings.Contains(lower, rule) {
			t.Errorf("deploy-ceremony.md restates %q; point at the served release-deploy-ceremony doc instead", rule)
		}
	}
}

// collapseForPhraseMatch lowercases and collapses whitespace runs so a phrase
// assertion is insensitive to where the hard wrap lands. These skills are
// hard-wrapped, so a phrase assertion sensitive to the wrap point is a false
// negative waiting to happen. One helper, shared by the guard and its sibling
// below, so the two cannot drift apart.
func collapseForPhraseMatch(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// forbiddenPhraseAppears reports whether collapsedBody carries phrase. BOTH
// sides are collapsed, which is what keeps an entry whose literal contains a
// hard-wrap newline (the "before\nspawning the subagent" entry in
// coordinatorForbiddenPreClaimPhrases) live rather than dead. Shared by the
// guard and its sibling so the pattern-side collapse cannot be dropped at
// either use site without the sibling noticing.
func forbiddenPhraseAppears(collapsedBody, phrase string) bool {
	return strings.Contains(collapsedBody, collapseForPhraseMatch(phrase))
}

// coordinatorForbiddenPhrase is one retired pre-claim wording the coordinator
// skill must not carry, with the reason it is forbidden.
type coordinatorForbiddenPhrase struct {
	phrase string
	why    string
}

// coordinatorForbiddenPreClaimPhrases is the SINGLE source for the three string
// literals TestCoordinatorTaskDiscipline_ExecutorClaimsItsOwnTask refuses. It is
// package-level so the guard and its sibling
// TestCoordinatorTaskDiscipline_ForbiddenLiteralsStillDiscriminate consume the
// same set: a literal cannot be quietly dropped from the set the guard checks
// without the sibling noticing.
var coordinatorForbiddenPreClaimPhrases = []coordinatorForbiddenPhrase{
	{"before\nspawning the subagent", "a numbered step ordering a pre-claim contradicts Amendment 4"},
	{"spawn n subagents only after all claims succeed", "batch pre-claim by the coordinator is the retired instruction"},
	{"run `tasks action=claim` for every task", "the coordinator does not claim tasks it dispatches"},
}

// TestCoordinatorTaskDiscipline_ExecutorClaimsItsOwnTask guards the skill that
// was previously unguarded entirely, which is how a prose correction landed in
// it while its own numbered workflows still ordered the opposite.
//
// ADR 0001 Amendment 4: the head that authors the design invokes the claim, so
// for dispatched work the executor claims. A coordinator pre-claim precedes any
// approved design, so the claim-time authorship check short-circuits to
// NOT_APPLICABLE; because that check has one production caller (the claim path)
// it never re-runs, and the guarantee is never evaluated rather than refused.
//
// Reach, stated at the guard (ADR 0017). This guard's ACTUAL reach is three
// forbidden string literals plus four required anchors, matched against the
// whitespace-collapsed, lowercased body of skills/coordinator-task-discipline.md
// alone. Its name asserts a behavioural property -- that the document cannot
// carry an operative step ordering a coordinator pre-claim -- and that is WIDER
// than what it refuses: it pins wordings, not meanings. The name is kept because
// renaming it would strand the citation in docs/adr/0017; ADR 0017 requires the
// shortfall to be stated here instead, together with a named example of
// something this guard does NOT catch. That example, measured going GREEN with
// all four required anchors still present, is this numbered operative step:
//
//	As coordinator, take ownership of each task yourself first, then hand the
//	worktree to the executor.
//
// It orders exactly the prohibited pre-claim and shares no wording with any of
// the three literals below -- it does not contain the word "claim" at all.
//
// The reach fix -- refusing the property rather than the wordings -- requires
// interpreting what a step MEANS and is a representation change under ADR 0016;
// it was deliberately NOT built here. Do not close this by adding a synonym to
// the forbidden set: a matcher armed against one witness is evaded by the next
// paraphrase.
//
// The forbidden entries target the OPERATIVE instruction -- a numbered step
// telling the coordinator to claim before spawning -- because a document whose
// prose is correct and whose checklist is wrong is worse than one that is
// uniformly wrong: a reader following the steps does the wrong thing while
// believing the document agrees with them.
//
// Matching semantics: the body is collapsed with collapseForPhraseMatch;
// forbidden patterns are collapsed on BOTH sides by forbiddenPhraseAppears,
// while required patterns are raw. A newline-bearing forbidden entry stays
// live; a newline-bearing required entry would be permanently dead.
func TestCoordinatorTaskDiscipline_ExecutorClaimsItsOwnTask(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/coordinator-task-discipline.md")
	if err != nil {
		t.Fatalf("read embedded coordinator skill: %v", err)
	}
	// Same normalization as the burndown guard: these skills are hard-wrapped,
	// so a phrase assertion sensitive to the wrap point is a false negative.
	lower := collapseForPhraseMatch(string(body))

	required := []struct {
		phrase string
		why    string
	}{
		{"the head that will author the design invokes the claim", "the decision itself must be stated, not implied"},
		{"do not claim on a dispatched executor's behalf", "the operative prohibition must be explicit"},
		{"it removes the check's subject", "the skill must say WHY: the check is not refused, it is never evaluated"},
		{"confirm the executor's claim", "the coordinator's replacement duty is verification, not pre-claiming"},
	}
	for _, r := range required {
		if !strings.Contains(lower, r.phrase) {
			t.Errorf("coordinator-task-discipline.md missing required anchor %q: %s", r.phrase, r.why)
		}
	}

	for _, f := range coordinatorForbiddenPreClaimPhrases {
		// Compare against the collapsed form so a re-wrap cannot evade the guard.
		// The shared predicate collapses BOTH sides; the message prints the
		// collapsed form, which is what it printed before the extraction.
		if forbiddenPhraseAppears(lower, f.phrase) {
			t.Errorf("coordinator-task-discipline.md still contains retired pre-claim instruction %q: %s", collapseForPhraseMatch(f.phrase), f.why)
		}
	}
}

// TestCoordinatorTaskDiscipline_ExecutorReportsReadiness pins the wording of
// two role-scoping anchors in skills/coordinator-task-discipline.md alone.
func TestCoordinatorTaskDiscipline_ExecutorReportsReadiness(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/coordinator-task-discipline.md")
	if err != nil {
		t.Fatalf("read embedded coordinator skill: %v", err)
	}
	lower := collapseForPhraseMatch(string(body))

	required := []struct {
		phrase string
		why    string
	}{
		{"manually dispatched executor reports readiness", "the executor's sanctioned alternative to completing must be stated"},
		{"does not grant completion authority", "a next-action hint listing complete must not read as authority"},
	}
	for _, r := range required {
		if !strings.Contains(lower, r.phrase) {
			t.Errorf("coordinator-task-discipline.md missing required anchor %q: %s", r.phrase, r.why)
		}
	}
}

func TestDispatchSkillsNameTaskInDependencyCheck(t *testing.T) {
	for _, tc := range []struct {
		path    string
		command string
	}{
		{"skills/coordinator-task-discipline.md", "tasks action=list_deps task_id=<task_id> direction=blocked_by"},
		{"skills/agent-dispatch-burndown.md", "tasks list_deps task_id=<task_id> direction=blocked_by"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			body, err := SkillsFS.ReadFile(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(collapseForPhraseMatch(string(body)), "`"+tc.command+"`") {
				t.Errorf("missing dependency check %q", tc.command)
			}
		})
	}
}

// wrapPhraseDifferently inserts a newline and indentation at the first interior
// space of phrase, so a synthetic body is wrapped at a DIFFERENT point than the
// pattern. A match can then only succeed if BOTH the pattern and the body are
// collapsed -- which is exactly the property an earlier reader wrongly believed
// dead for the embedded-newline entry.
func wrapPhraseDifferently(phrase string) string {
	i := strings.Index(phrase, " ")
	if i < 0 {
		return phrase
	}
	return phrase[:i] + "\n      " + phrase[i+1:]
}

// TestCoordinatorTaskDiscipline_ForbiddenLiteralsStillDiscriminate proves the
// three forbidden literals in coordinatorForbiddenPreClaimPhrases still FIRE.
// A sibling that merely asserted len(...) == 3 would prove nothing about firing
// and could pass against a matcher that always said yes; the load-bearing cases
// here are the positive re-wrap arms and the arm B negative arm.
//
// This is what makes "the three literals still discriminate" permanent instead
// of a one-time transcript. See ADR 0017 for why the guard's own doc comment
// states its reach.
func TestCoordinatorTaskDiscipline_ForbiddenLiteralsStillDiscriminate(t *testing.T) {
	// The three literals written out INDEPENDENTLY of the shared table, so a
	// deletion from the shared source is detected rather than silently mirrored.
	expected := []string{
		"before\nspawning the subagent",
		"spawn n subagents only after all claims succeed",
		"run `tasks action=claim` for every task",
	}
	if len(coordinatorForbiddenPreClaimPhrases) != len(expected) {
		t.Fatalf("shared forbidden table has %d entries, want the %d expected literals",
			len(coordinatorForbiddenPreClaimPhrases), len(expected))
	}
	for i, want := range expected {
		if got := coordinatorForbiddenPreClaimPhrases[i].phrase; got != want {
			t.Errorf("shared forbidden table[%d].phrase = %q, want %q", i, got, want)
		}
	}

	// POSITIVE arms: a body containing the phrase wrapped at a different point
	// than the pattern must still match. Both sides collapse, or these fail.
	for _, f := range coordinatorForbiddenPreClaimPhrases {
		body := wrapPhraseDifferently(f.phrase)
		got := collapseForPhraseMatch(body)
		if !forbiddenPhraseAppears(got, f.phrase) {
			t.Errorf("forbidden literal %q did not fire on re-wrapped body %q (collapsed %q): the re-wrap case is dead",
				f.phrase, body, got)
		}
	}

	// NEGATIVE arm: arm B's step contains none of the three literals, so a
	// matcher that always said yes would pass the positive loop above and fail
	// here. This is the same discrimination boundary in the other direction.
	armB := "As coordinator, take ownership of each task yourself first, then hand the worktree to the executor."
	armBCollapsed := collapseForPhraseMatch(armB)
	for _, f := range coordinatorForbiddenPreClaimPhrases {
		if forbiddenPhraseAppears(armBCollapsed, f.phrase) {
			t.Errorf("arm B's step unexpectedly matched forbidden literal %q: the sibling's negative arm is invalid", f.phrase)
		}
	}
}

// TestReviewBurndownSkills_NotRetryableRefusalStopsRetry pins the one review
// refusal both review-burndown skills must not retry: a refusal whose error
// details carry retryable: false. Every retry, split batch or re-run fails the
// same way and only adds load. Each skill's own retry or split rule names it as
// the exception, so the two rules cannot be read as contradicting. The wording
// is provider-neutral; a provider's error code appears only as an example. This
// is a literal-phrase guard on the whitespace-collapsed body: it pins the
// instruction's wording, not its meaning (ADR 0017).
func TestReviewBurndownSkills_NotRetryableRefusalStopsRetry(t *testing.T) {
	shared := []string{
		"A review refusal whose details carry `retryable: false` is terminal: stop, do not retry, split or re-run, and report to the human.",
		"report the error code, the `session_id` and any `retry_after_seconds` to the human",
	}
	exceptions := map[string]string{
		"skills/code-review-burndown.md": "never split or re-run after a refusal whose details carry `retryable: false`",
		"skills/plan-review-burndown.md": "except a refusal whose details carry `retryable: false`, which is terminal",
	}
	for path, exception := range exceptions {
		body, err := SkillsFS.ReadFile(path)
		if err != nil {
			t.Fatalf("read embedded %s: %v", path, err)
		}
		text := strings.Join(strings.Fields(string(body)), " ")
		for _, want := range append(slices.Clone(shared), exception) {
			if !strings.Contains(text, want) {
				t.Errorf("embedded %s does not contain %q", path, want)
			}
		}
	}
}

// TestDeployCeremony_RunsTheRepositorysDeclaredTestCommand pins that the
// shipped deploy-ceremony skill does not present `make test` as the universal
// test command. The skill installs in any repository, so this check must tell the
// operator to find and run the command the repository itself declares, reading
// its contributing or agent docs or its build file. `make test` may appear only
// as an example. The capture recipe must use a placeholder for the declared
// command; a hard-coded `make test` recipe is unusable in a repository that
// declares a different command.
//
// This is a literal-phrase guard (ADR 0017): it pins wordings, not meanings, and
// its reach is the anchors and forbidden literal below, not the property its
// name states.
func TestDeployCeremony_RunsTheRepositorysDeclaredTestCommand(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/deploy-ceremony.md")
	if err != nil {
		t.Fatalf("read embedded deploy ceremony skill: %v", err)
	}
	text := string(body)

	start := strings.Index(text, "6. **Run test verification")
	end := strings.Index(text, "7. **Locate the deployment notes")
	if start < 0 || end <= start {
		t.Fatal("deploy-ceremony test verification step boundaries not found")
	}
	step := collapseForPhraseMatch(text[start:end])

	required := []struct {
		phrase string
		why    string
	}{
		{"find the test command this repository declares", "the operator must discover the repo's own command, not assume one"},
		{"contributing or agent docs", "the declared command lives in the repository's contributing or agent docs"},
		{"build file", "the build file is the other place the declared command lives"},
		{"<test command> > /tmp/test.log 2>&1; echo $? > /tmp/test.rc", "the capture recipe must use the declared command, not a literal make test"},
	}
	for _, r := range required {
		if !strings.Contains(step, r.phrase) {
			t.Errorf("deploy-ceremony test verification step missing required anchor %q: %s", r.phrase, r.why)
		}
	}

	// The old recipe hard-coded `make test` and a make-test log path. Neither may
	// remain as the recipe, or the skill still tells a non-make repo what to run.
	for _, forbidden := range []string{
		"make test > /tmp/make-test.log",
		"make-test.log",
		"make-test.rc",
	} {
		if strings.Contains(step, forbidden) {
			t.Errorf("deploy-ceremony test verification step still hard-codes %q in the test-capture recipe", forbidden)
		}
	}
}

// TestDispatchSkills_TeachForegroundAdhocDispatch pins the foreground ad hoc
// guidance in both dispatch skills: the real command, that ad hoc has no
// detached mode, how to retrieve a retained failure, and that a run outcome is
// neither task completion nor a gate verdict.
func TestDispatchSkills_TeachForegroundAdhocDispatch(t *testing.T) {
	cases := []struct {
		file     string
		required []string
	}{
		{"skills/agent-dispatch-burndown.md", []string{
			"weft tasks dispatch --placement adhoc --prompt",
			"ad hoc dispatch has no detached mode",
			"weft run inspect --run-id",
			"verify task status and gate verdicts separately from the run outcome",
		}},
		{"skills/coordinator-task-discipline.md", []string{
			"ad hoc dispatch has no detached mode",
			"the executing agent owns the claim",
			"weft run inspect --run-id",
			"check task completion and any gate verdict separately from run success",
		}},
	}
	for _, c := range cases {
		body, err := SkillsFS.ReadFile(c.file)
		if err != nil {
			t.Fatalf("read embedded %s: %v", c.file, err)
		}
		lower := collapseForPhraseMatch(string(body))
		for _, phrase := range c.required {
			if !strings.Contains(lower, phrase) {
				t.Errorf("%s missing foreground ad hoc anchor %q", c.file, phrase)
			}
		}
	}
}

// Choosing an executor model is where the review burden is decided, so the
// dispatch skill points at the agent-supervision subsection that owns the
// reasoning rather than restating it.
func TestAgentDispatchBurndown_ModelChoicePointsAtReviewBurden(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/agent-dispatch-burndown.md")
	if err != nil {
		t.Fatalf("read embedded agent-dispatch-burndown.md: %v", err)
	}
	lower := collapseForPhraseMatch(string(body))
	for _, phrase := range []string{
		"weft docs get --topic agent-supervision",
		"§ verification burden follows executor strength",
	} {
		if !strings.Contains(lower, phrase) {
			t.Errorf("agent-dispatch-burndown.md missing model-choice pointer %q", phrase)
		}
	}
}

// TestAdHocPlanSizeAndExecutionGuidance pins the ad hoc guidance added after
// the two ad hoc trials: plan size and execution are separate choices, the
// engine decision depends on what the user has installed and logged in, and the
// first-run checklist carries a check command for every observed prerequisite.
// A literal-phrase guard (ADR 0017): it pins wordings, not runtime behaviour.
func TestAdHocPlanSizeAndExecutionGuidance(t *testing.T) {
	skills := []struct {
		file     string
		required []string
	}{
		{"plan-breakdown.md", []string{
			"plan size and execution are separate choices",
			"**a one-off job:** work with no release plan",
			`§ "choose an engine for ad hoc dispatch"`,
			`§ "before your first ad hoc run"`,
			`§ "plan size and execution are separate"`,
		}},
		{"agent-dispatch-burndown.md", []string{
			"plan size and execution are separate choices",
			"**a one-off job:** work with no release plan",
			`§ "choose an engine for ad hoc dispatch"`,
			`§ "before your first ad hoc run"`,
			"the engines the user actually has installed and logged in",
			`§ "plan size and execution are separate"`,
		}},
		{"first-use.md", []string{
			"plan size and execution are separate choices",
			"judge ad hoc's value by what the user has installed and logged in",
			`§ "choose an engine for ad hoc dispatch"`,
			`§ "before your first ad hoc run"`,
		}},
	}
	for _, tc := range skills {
		t.Run("skill/"+tc.file, func(t *testing.T) {
			body, err := SkillsFS.ReadFile("skills/" + tc.file)
			if err != nil {
				t.Fatalf("read embedded %s: %v", tc.file, err)
			}
			collapsed := collapseForPhraseMatch(string(body))
			for _, phrase := range append([]string{"plan size and execution are separate choices"}, tc.required...) {
				if !strings.Contains(collapsed, collapseForPhraseMatch(phrase)) {
					t.Errorf("%s missing ad hoc guidance anchor %q", tc.file, phrase)
				}
			}
			if strings.Contains(collapsed, "too small or too exploratory") {
				t.Errorf("%s still defines ad hoc only by plan size", tc.file)
			}
		})
	}

	repo := os.DirFS("../..")
	// The release-planning doc owns the one engine decision and the checklist.
	data, err := fs.ReadFile(repo, "sdlc-contract/docs/release-planning.md")
	if err != nil {
		t.Fatalf("read release-planning.md: %v", err)
	}
	text := collapseForPhraseMatch(string(data))
	for _, phrase := range []string{
		"## plan size and execution are separate",
		"plan size and execution are separate choices",
		"### choose an engine for ad hoc dispatch",
		"built-in adapters are `claude`, `codex`, `pi`, and `opencode`",
		"check what the user has installed and logged in",
		"orchestrating agent's own engine is the only one installed",
		"subscription terms may forbid headless",
		"a different headless engine is installed and logged in",
		"saves the orchestrator's tokens",
		"multi-provider engine (`pi` or `opencode`) with low-cost models",
		"verification burden follows executor strength",
		"### before your first ad hoc run",
		"`weft --version`",
		"`weft plugin list`",
		"`weft auth status`",
		"`weft workflow show >/dev/null && echo workflow-ok`",
		"`weft config set plugins_disabled '[\"<plugin>\"]'`",
		"`command -v <engine>`",
		"`weft init add-executor <name> --adapter <adapter> --binary <absolute-path>`",
		"`claude auth status`",
		"`codex login status`",
		"`weft tasks dispatch --help`",
		"`git rev-parse head`",
		"`git status --porcelain`",
		"`test -x \"$(git rev-parse --git-path hooks/pre-commit)\"`",
		"`go env gocache`",
		"`command -v <tool>`",
		"`weft adhoc enroll --root <absolute-existing-checkout>`",
		"`weft tasks get --task-id <task-id>`",
		"`weft releases get --release-id <release-id>`",
	} {
		if !strings.Contains(text, collapseForPhraseMatch(phrase)) {
			t.Errorf("release-planning.md missing ad hoc guidance anchor %q", phrase)
		}
	}
	if strings.Contains(text, "too small or too exploratory") {
		t.Error("release-planning.md still defines ad hoc only by plan size")
	}

	// The served first-use guide points at the owning sections.
	for _, path := range []string{
		"plugins/weft-local/docs/first-use.md",
	} {
		data, err := fs.ReadFile(repo, path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		flat := collapseForPhraseMatch(string(data))
		for _, phrase := range []string{
			"plan size and execution are separate choices",
			`§ "choose an engine for ad hoc dispatch"`,
			`§ "before your first ad hoc run"`,
		} {
			if !strings.Contains(flat, collapseForPhraseMatch(phrase)) {
				t.Errorf("%s missing ad hoc guidance anchor %q", path, phrase)
			}
		}
		if strings.Contains(flat, "too small or too exploratory") {
			t.Errorf("%s still defines ad hoc only by plan size", path)
		}
	}
}
