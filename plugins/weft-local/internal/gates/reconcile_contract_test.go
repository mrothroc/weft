package gates

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/reconcile"
	coreresult "wefthq.dev/weft/core/result"
	acceptancegate "wefthq.dev/weft/plugins/weft-local/internal/gates/acceptance"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/observation"
	plangate "wefthq.dev/weft/plugins/weft-local/internal/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/runevidence"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/schemas"
)

// remedyExceptions documents the violation kinds for which no command closes
// the finding. The remedy contract allows a documented reason instead of a
// command; the table keeps that decision explicit and prevents a blanket
// fallback from reappearing.
var remedyExceptions = map[string]string{
	"completion_evidence":         "the finding reports missing or unverifiable work; a status command shows state but no command produces the withheld change",
	"environment":                 "the gate could not inspect the workspace; no command repairs an environment limitation",
	"standalone_check_verdict":    "an informational label that a check ran standalone; no operator action closes it",
	"verification_policy_binding": "a malformed verification policy binding; no single command repairs the configuration",
	"no_change_declared":          "the managed run declared no change; no command produces the withheld change",
}

func requireRemedy(t *testing.T, label string, rem *coreresult.Remedy) {
	t.Helper()
	if rem == nil {
		t.Fatalf("%s: missing remedy", label)
	}
	if !rem.Valid() {
		t.Fatalf("%s: invalid remedy: %+v", label, rem)
	}
	if strings.TrimSpace(rem.Command) == "" {
		t.Fatalf("%s: empty remedy command", label)
	}
}

func requireDocumentedException(t *testing.T, label, kind string, rem *coreresult.Remedy) {
	t.Helper()
	reason, ok := remedyExceptions[kind]
	if !ok {
		t.Fatalf("%s: kind %q has no documented exception reason", label, kind)
	}
	if strings.TrimSpace(reason) == "" {
		t.Fatalf("%s: kind %q exception reason is blank", label, kind)
	}
	if rem != nil {
		t.Fatalf("%s: kind %q is a documented exception but carries remedy %q", label, kind, rem.Command)
	}
}

func requireViolations(t *testing.T, label string, violations []gate.Violation, seen map[string]bool) {
	t.Helper()
	for _, v := range violations {
		seen[v.Type] = true
		if _, ok := remedyExceptions[v.Type]; ok {
			requireDocumentedException(t, label+"/"+v.Type, v.Type, v.Remedy)
			continue
		}
		requireRemedy(t, label+"/"+v.Type+": "+v.Description, v.Remedy)
	}
}

func TestWeftLocalGateViolationsCarryRemedies(t *testing.T) {
	seen := map[string]bool{}

	// Release deploy gate: many independent subchecks in one run.
	in := ReleaseDeployInput{
		ReleaseID:            "rel-remedy",
		TaskCount:            2,
		CompletedTaskCount:   1,
		IncompleteTaskTitles: []string{"Finish work"},
		DependencyOrder: ReleaseDependencyEvidence{
			Blocked: true, Reason: "release depends on an unfinished release",
			ArchivedBlockers: []string{"rel-old"},
		},
		CompletedDesignApprovals: []CompletedTaskDesignApproval{
			{TaskID: "task-override", Source: "operator_override", ReceiptID: "receipt"},
			{TaskID: "task-legacy", Source: "legacy_unverified"},
		},
		CodeReview: CodeReviewEvidence{Required: true},
	}
	res, err := NewReleaseShippedGate().Check(context.Background(), gate.StageOutput{Data: in})
	if err != nil {
		t.Fatalf("deploy gate: %v", err)
	}
	requireViolations(t, "deploy", res.Violations, seen)

	// Deploy gate git_state.
	dir := t.TempDir()
	initRepoAt(t, dir)
	writeUntracked(t, dir, "scratch.txt")
	res, err = NewReleaseShippedGate().Check(context.Background(), gate.StageOutput{Data: ReleaseDeployInput{
		ReleaseID: "rel-git", TaskCount: 1, CompletedTaskCount: 1,
		Resolution: Resolution{Roots: []string{dir}, TargetRepo: "repo", Status: ResolutionResolved},
	}})
	if err != nil {
		t.Fatalf("deploy git gate: %v", err)
	}
	requireViolations(t, "deploy-git", res.Violations, seen)

	// Deploy gate bypass, stale, and accepted deferral advisories.
	bypass := ReleaseDeployInput{ReleaseID: "rel-bypass", CodeReview: CodeReviewEvidence{Required: true, AllowSkipFlag: true, AllowSkipOperator: "op", AllowSkipReason: "emergency"}}
	bypassViolations, _ := runCodeReviewEvidenceCheck(bypass)
	requireViolations(t, "deploy-bypass", bypassViolations, seen)

	staleInput := contractInput(contractFixture())
	staleEv := staleInput.CodeReview
	staleEv.ReleaseSourceSHA, staleEv.LatestSourceSHA = "new", "old"
	requireViolations(t, "deploy-stale", appendSourceAdvisory(nil, staleInput, staleEv), seen)

	deferralInput := deferralGateFixture(t, "HIGH", "Code Quality", "task", "Add `TestDeferredBehavior`.", false)
	deferralViolations, _ := runCodeReviewEvidenceCheck(deferralInput)
	requireViolations(t, "deploy-deferral", deferralViolations, seen)

	// Release start gate: every plan violation carries a remedy through conversion.
	// The zero-score advisories remain advice, not blocking violations.
	planInput := planRemedyInput()
	planFindings := 0
	for _, g := range plangate.ReleaseReviewGates() {
		if g.Name() == "plan-advisories" {
			continue
		}
		findings, err := g.Check(context.Background(), planInput)
		if err != nil {
			t.Fatalf("plan gate %s: %v", g.Name(), err)
		}
		for _, f := range findings {
			planFindings++
			requireRemedy(t, "plan/"+g.Name()+"/"+f.Category, f.Remedy)
		}
	}
	if planFindings == 0 {
		t.Fatal("plan review produced no findings; remedy test did not exercise the release start gate")
	}

	// Task completion gate: deterministic acceptance findings and shared run evidence.
	acceptanceDir := t.TempDir()
	initRepoAt(t, acceptanceDir)
	findings, err := (&acceptancegate.AcceptanceCheckGate{}).Check(context.Background(), acceptancegate.AcceptanceInput{Root: acceptanceDir})
	if err != nil {
		t.Fatalf("acceptance gate: %v", err)
	}
	if len(findings) == 0 {
		t.Fatal("acceptance gate produced no finding on empty diff")
	}
	for _, f := range findings {
		if _, ok := remedyExceptions[f.Category]; ok {
			requireDocumentedException(t, "acceptance/"+f.Category, f.Category, f.Remedy)
			continue
		}
		requireRemedy(t, "acceptance/"+f.Category, f.Remedy)
	}
	requireDocumentedException(t, "run-evidence", "completion_evidence", runevidence.MissingViolation(runevidence.Decision{Dirty: true}).Remedy)

	// Every violation kind exercised above must have reported a remedy.
	for _, kind := range []string{
		"completeness", "operability", "git_state", "code_review",
		"code_review_bypass", "code_review_stale", "code_review_deferral",
		"release_dependencies", "release_dependencies_archived_blocker",
		"design_operator_override", "design_approval_unverified",
	} {
		if !seen[kind] {
			t.Errorf("test did not exercise violation kind %q", kind)
		}
	}

	// Review conversion also supplies a fallback remedy for producers that omit one.
	rr := pluginreview.ReviewResult{
		Disposition: pluginreview.DispositionNeedsRevision,
		Findings:    []pluginreview.Finding{{Severity: "HIGH", Category: "x", Message: "needs work"}},
	}
	cr, err := pluginreview.ToCoreResult(rr, "code_review")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range cr.Violations {
		requireRemedy(t, "review-conversion/"+v.Type, v.Remedy)
	}
}

// planRemedyInput builds a tiny release plan with a dependency cycle so every
// plan gate (definition, effort, cycle, coverage, seams) emits findings.
func planRemedyInput() plangate.PlanInput {
	return plangate.PlanInput{
		Release: model.Release{ID: "rel-plan", ProjectID: "proj-plan"},
		Tasks: []plangate.PlanTask{
			{ID: "a", Title: "A", Status: "todo", DependsOn: []string{"b"}},
			{ID: "b", Title: "B", Status: "todo", DependsOn: []string{"a"}},
		},
	}
}

func TestWeftLocalExpensiveGatesDeclared(t *testing.T) {
	target := observation.Target{ReleaseID: "rel-1", ProjectID: "proj-1", TaskID: "task-1", Commit: strings.Repeat("a", 40), BaseRef: "base", Root: "/repo", Guidance: "review release"}
	decls := observation.Declarations(observationGateNames, target)
	if len(decls) != len(observationGateNames) {
		t.Fatalf("Declarations returned %d entries, want %d", len(decls), len(observationGateNames))
	}
	for i, name := range observationGateNames {
		d := decls[i]
		if d.Gate != name {
			t.Fatalf("declaration[%d].Gate = %q, want %q", i, d.Gate, name)
		}
		switch d.Mode {
		case reconcile.Expensive:
			requireRemedy(t, name, d.Remedy)
		case reconcile.ObserveOnly:
			if d.Remedy != nil {
				t.Fatalf("%s: observe_only declaration carries remedy %q", name, d.Remedy.Command)
			}
		default:
			t.Fatalf("%s: mode = %q, want expensive or observe_only", name, d.Mode)
		}
	}
	if got := observation.Declarations([]string{"unknown_gate"}, target); len(got) != 0 {
		t.Fatalf("unknown gate must stay unsupported, got %+v", got)
	}
}

// TestIncompleteTasksRemedyNamesTheProject keeps the suggested command runnable
// outside a bound checkout: listing by release alone is refused there because no
// project scope resolves.
func TestIncompleteTasksRemedyNamesTheProject(t *testing.T) {
	for project, want := range map[string]string{
		"proj-1": "weft tasks list --project-id proj-1 --release-id rel-1",
		"":       "weft tasks list --project-id <project-id> --release-id rel-1",
	} {
		res, err := NewReleaseShippedGate().Check(context.Background(), gate.StageOutput{Data: ReleaseDeployInput{
			ReleaseID: "rel-1", TaskCount: 1, IncompleteTaskTitles: []string{"Finish work"},
			CodeReview: CodeReviewEvidence{ProjectID: project},
		}})
		if err != nil {
			t.Fatal(err)
		}
		var got string
		for _, v := range res.Violations {
			if v.Type == "completeness" && v.Remedy != nil {
				got = v.Remedy.Command
			}
		}
		if got != want {
			t.Errorf("project %q: remedy = %q, want %q", project, got, want)
		}
	}
}

func TestWeftLocalOperatorOnlyRemediesMarked(t *testing.T) {
	// Audited deploy bypass.
	bypass := ReleaseDeployInput{ReleaseID: "rel-op", CodeReview: CodeReviewEvidence{
		Required: true, AllowSkipFlag: true, AllowSkipOperator: "operator-1", AllowSkipReason: "emergency deploy",
	}}
	bypassViolations, _ := runCodeReviewEvidenceCheck(bypass)
	if len(bypassViolations) != 1 || bypassViolations[0].Type != "code_review_bypass" {
		t.Fatalf("bypass violations: %+v", bypassViolations)
	}
	requireRemedy(t, "bypass", bypassViolations[0].Remedy)
	if bypassViolations[0].Remedy.RequiredAuthority != coreresult.AuthorityOperator {
		t.Fatalf("audited deploy bypass authority = %q, want operator", bypassViolations[0].Remedy.RequiredAuthority)
	}

	// Accepted deferral also requires operator authorization.
	deferralInput := deferralGateFixture(t, "HIGH", "Code Quality", "task", "Add `TestDeferredBehavior`.", false)
	deferralViolations, _ := runCodeReviewEvidenceCheck(deferralInput)
	if len(deferralViolations) != 1 || deferralViolations[0].Type != "code_review_deferral" {
		t.Fatalf("deferral violations: %+v", deferralViolations)
	}
	requireRemedy(t, "deferral", deferralViolations[0].Remedy)
	if deferralViolations[0].Remedy.RequiredAuthority != coreresult.AuthorityOperator {
		t.Fatalf("deferral authority = %q, want operator", deferralViolations[0].Remedy.RequiredAuthority)
	}

	// Escalation resolution is an operator decision.
	res, err := NewEscalationResolutionCompleteGate().Check(context.Background(), gate.StageOutput{Data: EscalationResolutionInput{EscalationID: "esc-1", ResolutionOption: -1}})
	if err != nil {
		t.Fatalf("escalation gate: %v", err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("escalation violations: %+v", res.Violations)
	}
	for _, v := range res.Violations {
		requireRemedy(t, "escalation/"+v.Type, v.Remedy)
		if v.Remedy.RequiredAuthority != coreresult.AuthorityOperator {
			t.Fatalf("escalation %s authority = %q, want operator", v.Type, v.Remedy.RequiredAuthority)
		}
	}
}

func TestWeftLocalUnobservableGatesReportCheckManually(t *testing.T) {
	items := observation.UnobservableItems(observation.Target{
		ReleaseID: "rel-1", ProjectID: "proj-1",
		Commit: strings.Repeat("b", 40), BaseRef: "main", Root: "/repo", Guidance: "review release",
	})
	seen := map[string]bool{}
	for _, item := range items {
		seen[item.Gate] = true
		if item.Kind != "not_evaluated" {
			t.Fatalf("%s: kind = %q, want not_evaluated (never silent or a pass)", item.Gate, item.Kind)
		}
		if !strings.Contains(item.Diagnostic, "unknown, check manually") {
			t.Fatalf("%s: diagnostic = %q, want unknown, check manually", item.Gate, item.Diagnostic)
		}
		requireRemedy(t, "unobservable/"+item.Gate, item.Remedy)
		if strings.TrimSpace(item.Reason) == "" {
			t.Fatalf("%s: missing reason", item.Gate)
		}
	}
	for _, gateName := range []string{"ci_verdict", "release_review_capacity"} {
		if !seen[gateName] {
			t.Fatalf("missing unobservable item for %s", gateName)
		}
	}
}

// ── remedy command flag contract ────────────────────────────────────────

var observationGateNames = []string{
	observation.GatePlanReview,
	observation.GatePlanCompleteness,
	observation.GatePlanDesignCoverage,
	observation.GatePlanAdvisories,
	observation.GatePlanSeams,
	observation.GateCodeReview,
	observation.GateDesignReview,
	observation.GateAcceptanceCheck,
	observation.GateVerification,
	observation.GateDocsCurrent,
	observation.GateStochasticEvidence,
	observation.GateReleaseShipped,
	observation.GateEscalationResolution,
	observation.GateDesignReviewClean,
}

type remedyCommand struct {
	label   string
	command string
}

// TestWeftLocalRemedyCommandsUseDeclaredFlags collects every remedy command a
// gate can produce and fails when it names an undeclared tool, action or flag,
// or omits a required one. The allowed flags come from the embedded tool
// schemas (the plugin's own runtime contract); nothing here is a copied list.
func TestWeftLocalRemedyCommandsUseDeclaredFlags(t *testing.T) {
	declarations := declaredCommandFlags(t)
	commands := collectRemedyCommands(t)
	if len(commands) == 0 {
		t.Fatal("no remedy commands collected; the flag check would be vacuous")
	}
	for _, rc := range commands {
		validateRemedyCommand(t, rc.label, rc.command, declarations)
		assertSafeRemedyCommand(t, rc.label, rc.command)
	}
}

func collectRemedyCommands(t *testing.T) []remedyCommand {
	t.Helper()
	var out []remedyCommand
	add := func(label string, rem *coreresult.Remedy) {
		if rem == nil {
			return
		}
		if !rem.Valid() {
			t.Fatalf("%s: invalid remedy %+v", label, rem)
		}
		out = append(out, remedyCommand{label: label, command: rem.Command})
	}
	addViolations := func(label string, vs []gate.Violation) {
		for _, v := range vs {
			add(label+"/"+v.Type, v.Remedy)
		}
	}
	addFindings := func(label string, fs []pluginreview.Finding) {
		for _, f := range fs {
			add(label+"/"+f.Category, f.Remedy)
		}
	}

	deploy := ReleaseDeployInput{
		ReleaseID:            "rel-remedy",
		TaskCount:            2,
		CompletedTaskCount:   1,
		IncompleteTaskTitles: []string{"Finish work"},
		DependencyOrder: ReleaseDependencyEvidence{
			Blocked: true, Reason: "release depends on an unfinished release",
			ArchivedBlockers: []string{"rel-old"},
		},
		CompletedDesignApprovals: []CompletedTaskDesignApproval{
			{TaskID: "task-override", Source: "operator_override", ReceiptID: "receipt"},
			{TaskID: "task-legacy", Source: "legacy_unverified"},
		},
		CodeReview: CodeReviewEvidence{Required: true},
	}
	res, err := NewReleaseShippedGate().Check(context.Background(), gate.StageOutput{Data: deploy})
	if err != nil {
		t.Fatalf("deploy gate: %v", err)
	}
	addViolations("deploy", res.Violations)

	for _, sc := range gitStateScenarios {
		add("deploy-git/"+sc.name, gitStateRemedy(t, sc.setup(t)))
	}

	bypass := ReleaseDeployInput{ReleaseID: "rel-bypass", CodeReview: CodeReviewEvidence{Required: true, AllowSkipFlag: true, AllowSkipOperator: "op", AllowSkipReason: "emergency"}}
	bypassViolations, _ := runCodeReviewEvidenceCheck(bypass)
	addViolations("deploy-bypass", bypassViolations)

	staleInput := contractInput(contractFixture())
	staleEv := staleInput.CodeReview
	staleEv.ReleaseSourceSHA, staleEv.LatestSourceSHA = "new", "old"
	addViolations("deploy-stale", appendSourceAdvisory(nil, staleInput, staleEv))

	deferralInput := deferralGateFixture(t, "HIGH", "Code Quality", "task", "Add `TestDeferredBehavior`.", false)
	deferralViolations, _ := runCodeReviewEvidenceCheck(deferralInput)
	addViolations("deploy-deferral", deferralViolations)

	planInput := planRemedyInput()
	for _, g := range plangate.ReleaseReviewGates() {
		findings, err := g.Check(context.Background(), planInput)
		if err != nil {
			t.Fatalf("plan gate %s: %v", g.Name(), err)
		}
		addFindings("plan/"+g.Name(), findings)
	}

	acceptanceDir := t.TempDir()
	initRepoAt(t, acceptanceDir)
	acceptanceFindings, err := (&acceptancegate.AcceptanceCheckGate{}).Check(context.Background(), acceptancegate.AcceptanceInput{Root: acceptanceDir})
	if err != nil {
		t.Fatalf("acceptance gate: %v", err)
	}
	addFindings("acceptance", acceptanceFindings)
	add("run-evidence", runevidence.MissingViolation(runevidence.Decision{Dirty: true}).Remedy)

	designReview := NewDesignReviewCleanGate()
	designRes, err := designReview.Check(context.Background(), gate.StageOutput{Data: DesignApprovalInput{DesignID: "design-1", ApprovalSource: model.DesignApprovalOperatorOverride}})
	if err != nil {
		t.Fatalf("design review clean gate: %v", err)
	}
	addViolations("design-review-clean", designRes.Violations)

	escalationRes, err := NewEscalationResolutionCompleteGate().Check(context.Background(), gate.StageOutput{Data: EscalationResolutionInput{EscalationID: "esc-1", ResolutionOption: -1}})
	if err != nil {
		t.Fatalf("escalation gate: %v", err)
	}
	addViolations("escalation", escalationRes.Violations)

	structureRes, err := (&PlanStructureGate{}).Check(context.Background(), gate.StageOutput{Data: map[string]any{}})
	if err != nil {
		t.Fatalf("plan structure gate: %v", err)
	}
	addViolations("plan-structure", structureRes.Violations)

	rr := pluginreview.ReviewResult{
		Disposition: pluginreview.DispositionNeedsRevision,
		Findings:    []pluginreview.Finding{{Severity: "HIGH", Category: "x", Message: "needs work"}},
	}
	cr, err := pluginreview.ToCoreResult(rr, "code_review")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range cr.Violations {
		add("review-conversion/"+v.Type, v.Remedy)
	}

	target := observation.Target{ReleaseID: "rel-1", ProjectID: "proj-1", TaskID: "task-1", Commit: strings.Repeat("a", 40), BaseRef: "base", Root: "/repo", Guidance: "review release"}
	for _, name := range observationGateNames {
		decls := observation.Declarations([]string{name}, target)
		if len(decls) != 1 {
			t.Fatalf("%s: no observation declaration", name)
		}
		add("observation/"+name, decls[0].Remedy)
		add("default/"+name, remedy.DefaultForGate(name))
	}
	for _, item := range observation.UnobservableItems(target) {
		add("unobservable/"+item.Gate, item.Remedy)
	}

	// The release-start plan_review refusal builds its command directly in
	// embeddedstorage/storage_handler_release_transitions.go; sample it so the
	// flag contract covers that producer too.
	add("plan-review/no-tasks", remedy.TasksCreate("<project-id>", "<release-id>"))

	return out
}

// ── git state scenarios ─────────────────────────────────────────────────

type gitStateScenario struct {
	name  string
	setup func(t *testing.T) string
}

var gitStateScenarios = []gitStateScenario{
	{"dirty", func(t *testing.T) string {
		dir := t.TempDir()
		initRepoAt(t, dir)
		writeUntracked(t, dir, "scratch.txt")
		return dir
	}},
	{"no-upstream", func(t *testing.T) string {
		dir := t.TempDir()
		initRepoAt(t, dir)
		return dir
	}},
	{"ahead", func(t *testing.T) string {
		dir := t.TempDir()
		initRepoAt(t, dir)
		gitAt(t, dir, "branch", "fixture-upstream")
		gitAt(t, dir, "commit", "--allow-empty", "-m", "ahead")
		gitAt(t, dir, "branch", "--set-upstream-to=fixture-upstream")
		return dir
	}},
	{"behind", func(t *testing.T) string {
		dir := t.TempDir()
		initRepoAt(t, dir)
		gitAt(t, dir, "branch", "fixture-upstream")
		gitAt(t, dir, "checkout", "fixture-upstream")
		gitAt(t, dir, "commit", "--allow-empty", "-m", "upstream")
		gitAt(t, dir, "checkout", "main")
		gitAt(t, dir, "branch", "--set-upstream-to=fixture-upstream")
		return dir
	}},
	{"diverged", func(t *testing.T) string {
		dir := t.TempDir()
		initRepoAt(t, dir)
		gitAt(t, dir, "branch", "fixture-upstream")
		gitAt(t, dir, "checkout", "fixture-upstream")
		gitAt(t, dir, "commit", "--allow-empty", "-m", "upstream")
		gitAt(t, dir, "checkout", "main")
		gitAt(t, dir, "commit", "--allow-empty", "-m", "local")
		gitAt(t, dir, "branch", "--set-upstream-to=fixture-upstream")
		return dir
	}},
}

func gitAt(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func gitStateRemedy(t *testing.T, root string) *coreresult.Remedy {
	t.Helper()
	res, err := NewReleaseShippedGate().Check(context.Background(), gate.StageOutput{Data: ReleaseDeployInput{
		ReleaseID: "rel-git", TaskCount: 1, CompletedTaskCount: 1,
		Resolution: Resolution{Roots: []string{root}, TargetRepo: "repo", Status: ResolutionResolved},
	}})
	if err != nil {
		t.Fatalf("deploy git gate: %v", err)
	}
	for _, v := range res.Violations {
		if v.Type == "git_state" {
			return v.Remedy
		}
	}
	t.Fatalf("no git_state violation for scenario root %s", root)
	return nil
}

// TestWeftLocalGitStateRemediesAreSafe pins the only advice each git_state
// case may give: a dirty tree shows status, a diverged branch shows status,
// and neither rebases nor chains add/commit/push.
func TestWeftLocalGitStateRemediesAreSafe(t *testing.T) {
	want := map[string]string{
		"dirty":       "git -C %s status --short",
		"no-upstream": "git -C %s push -u origin %s",
		"ahead":       "git -C %s push",
		"behind":      "git -C %s pull --ff-only",
		"diverged":    "git -C %s status -sb",
	}
	for _, sc := range gitStateScenarios {
		root := sc.setup(t)
		rem := gitStateRemedy(t, root)
		if rem == nil {
			t.Fatalf("%s: missing git_state remedy", sc.name)
		}
		var expected string
		switch sc.name {
		case "dirty", "ahead", "behind", "diverged":
			expected = fmt.Sprintf(want[sc.name], remedy.Quote(root))
		case "no-upstream":
			expected = fmt.Sprintf(want[sc.name], remedy.Quote(root), remedy.Quote("main"))
		}
		if rem.Command != expected {
			t.Errorf("%s: remedy = %q, want %q", sc.name, rem.Command, expected)
		}
		assertSafeRemedyCommand(t, sc.name, rem.Command)
	}
}

func assertSafeRemedyCommand(t *testing.T, label, command string) {
	t.Helper()
	lower := strings.ToLower(command)
	for _, unsafe := range []string{"git add -a", "git add .", "pull --rebase", "rebase"} {
		if strings.Contains(lower, unsafe) {
			t.Errorf("%s: unsafe remedy %q contains %q", label, command, unsafe)
		}
	}
	if strings.Contains(lower, "git add") && strings.Contains(lower, "git commit") && strings.Contains(lower, "git push") {
		t.Errorf("%s: unsafe remedy %q chains add, commit and push", label, command)
	}
}

// ── schema-derived flag contract ────────────────────────────────────────

type requiredCommandFlag struct {
	canonical string
	aliases   []string
}

type commandDeclaration struct {
	allowed  map[string]bool
	required []requiredCommandFlag
}

func declaredCommandFlags(t *testing.T) map[string]map[string]commandDeclaration {
	t.Helper()
	names, err := schemas.Names()
	if err != nil {
		t.Fatalf("schemas.Names: %v", err)
	}
	out := map[string]map[string]commandDeclaration{}
	for _, tool := range names {
		raw, err := schemas.Read(tool)
		if err != nil {
			t.Fatalf("schemas.Read(%s): %v", tool, err)
		}
		var doc struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
			OneOf      []struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"oneOf"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s schema: %v", tool, err)
		}
		if len(doc.OneOf) == 0 {
			allowed, aliases := schemaFlagSet(doc.Properties)
			out[tool] = map[string]commandDeclaration{tool: {
				allowed:  allowed,
				required: requiredFlags(doc.Required, aliases),
			}}
			continue
		}
		byAction := map[string]commandDeclaration{}
		for _, branch := range doc.OneOf {
			action := actionConst(branch.Properties["action"])
			if action == "" {
				continue
			}
			merged := map[string]json.RawMessage{}
			for k, v := range doc.Properties {
				merged[k] = v
			}
			for k, v := range branch.Properties {
				merged[k] = v
			}
			allowed, aliases := schemaFlagSet(merged)
			required := append(append([]string{}, doc.Required...), branch.Required...)
			byAction[action] = commandDeclaration{allowed: allowed, required: requiredFlags(required, aliases)}
		}
		out[tool] = byAction
	}
	return out
}

func schemaFlagSet(props map[string]json.RawMessage) (map[string]bool, map[string][]string) {
	// --json is the shared catch-all the proxy exposes for complex inputs.
	allowed := map[string]bool{"json": true}
	aliases := map[string][]string{}
	for name, raw := range props {
		if name == "action" {
			continue
		}
		flag := cliFlag(name)
		if flag == "" {
			continue
		}
		allowed[flag] = true
		var prop struct {
			Aliases []string `json:"x-weft-cli-aliases"`
		}
		_ = json.Unmarshal(raw, &prop)
		for _, alias := range prop.Aliases {
			aliasFlag := cliFlag(alias)
			if aliasFlag == "" {
				continue
			}
			allowed[aliasFlag] = true
			aliases[flag] = append(aliases[flag], aliasFlag)
		}
	}
	return allowed, aliases
}

func requiredFlags(names []string, aliases map[string][]string) []requiredCommandFlag {
	var out []requiredCommandFlag
	seen := map[string]bool{}
	for _, name := range names {
		if name == "action" {
			continue
		}
		flag := cliFlag(name)
		if flag == "" || seen[flag] {
			continue
		}
		seen[flag] = true
		out = append(out, requiredCommandFlag{canonical: flag, aliases: aliases[flag]})
	}
	return out
}

func actionConst(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var prop struct {
		Const string `json:"const"`
	}
	_ = json.Unmarshal(raw, &prop)
	return prop.Const
}

func cliFlag(name string) string {
	return strings.Trim(strings.ReplaceAll(name, "_", "-"), "-")
}

func validateRemedyCommand(t *testing.T, label, command string, declarations map[string]map[string]commandDeclaration) {
	t.Helper()
	tool, action, flags, ok := parseFirstWeftCommand(command)
	if !ok {
		return
	}
	if tool == "gate" {
		// `weft gate run` is a host command, not a weft-local tool action.
		return
	}
	byAction, ok := declarations[tool]
	if !ok {
		t.Errorf("%s: command %q names undeclared tool %q", label, command, tool)
		return
	}
	decl, ok := byAction[action]
	if !ok {
		t.Errorf("%s: command %q names action %q not declared for tool %q", label, command, action, tool)
		return
	}
	for flag := range flags {
		if !decl.allowed[flag] {
			t.Errorf("%s: command %q uses undeclared flag --%s for %s %s", label, command, flag, tool, action)
		}
	}
	for _, req := range decl.required {
		if flags[req.canonical] {
			continue
		}
		satisfied := false
		for _, alias := range req.aliases {
			if flags[alias] {
				satisfied = true
				break
			}
		}
		if !satisfied {
			t.Errorf("%s: command %q omits required flag --%s for %s %s", label, command, req.canonical, tool, action)
		}
	}
	checkHandlerRequiredFlags(t, label, command, tool, action, flags)
}

// checkHandlerRequiredFlags covers cross-field requirements the schema cannot
// express. code review needs a declared file roster for every non-task-scoped
// run: handlers_code_release.go strictDeclaredRoster refuses a blank roster.
func checkHandlerRequiredFlags(t *testing.T, label, command, tool, action string, flags map[string]bool) {
	t.Helper()
	if tool != "code" || action != "review" {
		return
	}
	if flags["task-id"] || flags["code-files"] || flags["files"] {
		return
	}
	t.Errorf("%s: command %q omits --code-files, required for a non-task-scoped code review", label, command)
}

func parseFirstWeftCommand(command string) (tool, action string, flags map[string]bool, ok bool) {
	fields := strings.Fields(command)
	start := -1
	for i, f := range fields {
		if strings.Trim(f, "`") == "weft" {
			start = i
			break
		}
	}
	if start < 0 || start+2 >= len(fields) {
		return "", "", nil, false
	}
	tool = strings.Trim(fields[start+1], "`'\"")
	action = strings.Trim(fields[start+2], "`'\"")
	flags = map[string]bool{}
	for i := start + 3; i < len(fields); i++ {
		f := fields[i]
		if f == "&&" || f == "||" || f == "|" || f == ";" {
			break
		}
		if !strings.HasPrefix(f, "--") {
			continue
		}
		name := strings.TrimPrefix(f, "--")
		if idx := strings.IndexByte(name, '='); idx >= 0 {
			name = name[:idx]
		}
		flags[name] = true
	}
	return tool, action, flags, true
}
