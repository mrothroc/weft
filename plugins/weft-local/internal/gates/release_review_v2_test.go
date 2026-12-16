package gates

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

const v2PolicyYAML = `version: 1
reviewers:
  - id: static
    kind: static
  - id: judge
    kind: attest
required:
  - static
  - judge
implementer_models:
  - implementer-gpt
`

var v2Owner = reviewer.Provider{PluginID: "weft-local", DiscoverySource: "embedded", Component: "review"}

// v2PolicyRepo commits weft-review.yaml and returns the deploy root, HEAD and
// the normalized policy + digest as the gate will read them.
func v2PolicyRepo(t *testing.T) (string, string, reviewchain.Policy, string) {
	t.Helper()
	root := t.TempDir()
	initRepoAt(t, root)
	if err := os.WriteFile(filepath.Join(root, reviewchain.PolicyPath), []byte(v2PolicyYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", reviewchain.PolicyPath}, {"commit", "-m", "policy"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	head := gitHead(t, root)
	policy, err := reviewchain.LoadPolicy(context.Background(), root, head)
	if err != nil {
		t.Fatalf("load policy: %v", err)
	}
	digest, err := policy.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return root, head, policy, digest
}

func gitHead(t *testing.T, root string) string {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func v2Request(t *testing.T, root, head, digest string, identity reviewer.Reviewer) ([]byte, string) {
	t.Helper()
	scope := reviewchain.ReleaseScope{
		ProjectID: "project", ReleaseID: "release",
		BaseRef: strings.Repeat("a", 40), HeadCommit: head, Root: root,
		TaskIDs:  []string{"task-1"},
		Files:    []reviewer.File{{Path: "file.txt", Status: "M", Bytes: 2, SHA256: strings.Repeat("b", 64)}},
		Guidance: "certify release", PolicySHA256: digest,
	}
	request, err := reviewchain.BuildRequest(scope, identity)
	if err != nil {
		t.Fatal(err)
	}
	inputID := request.InputID
	request.InputID = ""
	stored, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return stored, inputID
}

func v2Evidence(slot, attemptID, requestDigest, policyDigest string, disposition, trust string, findings []releasecode.EvidenceFinding, model string) releasecode.EvidenceV2 {
	coverage := releasecode.Coverage{}
	if trust == "deterministic" {
		coverage = releasecode.Coverage{Structural: true, Applicable: 1, Completed: 1}
	}
	return releasecode.EvidenceV2{
		Version: releasecode.Version2, AttemptID: attemptID, Slot: slot,
		ProjectID: "project", ReleaseID: "release",
		RequestSHA256: requestDigest, PolicySHA256: policyDigest,
		Owner:      releasecode.Tuple{PluginID: v2Owner.PluginID, DiscoverySource: v2Owner.DiscoverySource, Component: v2Owner.Component},
		Provider:   releasecode.Tuple{PluginID: v2Owner.PluginID, DiscoverySource: v2Owner.DiscoverySource, Component: v2Owner.Component},
		Adapter:    releasecode.Adapter{Version: "1", ConfigSHA256: strings.Repeat("c", 64)},
		ReviewerID: "reviewer-1", ReviewerKind: "agent", Model: model, TrustKind: trust,
		Summary: "reviewed", Disposition: disposition, Complete: true, Coverage: coverage, Findings: findings,
	}
}

type v2Fixture struct {
	input ReleaseDeployInput
	root  string
	head  string
}

// v2PassFixture builds a release with two finalized, independent rows whose
// stored requests all match the deploy scope.
func v2PassFixture(t *testing.T) v2Fixture {
	t.Helper()
	root, head, _, digest := v2PolicyRepo(t)
	staticIdentity := reviewer.Reviewer{ID: "static", TrustKind: "deterministic", Owner: v2Owner, Provider: v2Owner, AdapterVersion: "1", ConfigSHA256: strings.Repeat("c", 64)}
	judgeIdentity := reviewer.Reviewer{ID: "judge", TrustKind: "human", Owner: v2Owner, Provider: v2Owner, AdapterVersion: "1", ConfigSHA256: strings.Repeat("d", 64), ReviewerID: "reviewer-1"}
	staticJSON, staticDigest := v2Request(t, root, head, digest, staticIdentity)
	judgeJSON, judgeDigest := v2Request(t, root, head, digest, judgeIdentity)

	staticEvidence := v2Evidence("static", "attempt-static", staticDigest, digest, releasecode.DispositionStructural, "deterministic", nil, "")
	judgeEvidence := v2Evidence("judge", "attempt-judge", judgeDigest, digest, releasecode.DispositionApproved, "human", nil, "")
	staticEvidenceJSON, _ := json.Marshal(staticEvidence)
	judgeEvidenceJSON, _ := json.Marshal(judgeEvidence)

	in := ReleaseDeployInput{
		ReleaseID: "release",
		CodeReview: CodeReviewEvidence{
			Required: true, ProjectID: "project",
			DeployRoot: root, DeployCommit: head,
			ActiveProvider:          transport.PluginIdentity{PluginID: v2Owner.PluginID, DiscoverySource: v2Owner.DiscoverySource},
			ActiveProviderComponent: v2Owner.Component,
			HasAttempts:             true,
			Attempts: []model.ReleaseReviewAttempt{
				{AttemptID: "attempt-static", ProjectID: "project", ReleaseID: "release", Slot: "static",
					OwnerPluginID: v2Owner.PluginID, OwnerSource: v2Owner.DiscoverySource, OwnerComponent: v2Owner.Component,
					AdapterVersion: "1", ConfigSHA256: strings.Repeat("c", 64), PolicySHA256: digest, RequestSHA256: staticDigest,
					InputDigest: staticDigest, RequestJSON: staticJSON, State: model.ReleaseReviewAttemptFinalized, ResultID: "result-static"},
				{AttemptID: "attempt-judge", ProjectID: "project", ReleaseID: "release", Slot: "judge",
					OwnerPluginID: v2Owner.PluginID, OwnerSource: v2Owner.DiscoverySource, OwnerComponent: v2Owner.Component,
					AdapterVersion: "1", ConfigSHA256: strings.Repeat("d", 64), PolicySHA256: digest, RequestSHA256: judgeDigest,
					InputDigest: judgeDigest, RequestJSON: judgeJSON, State: model.ReleaseReviewAttemptFinalized, ResultID: "result-judge"},
			},
			AttemptResults: map[string]*model.ReviewResult{
				"result-static": {ID: "result-static", Verdict: releasecode.DispositionStructural, EvidenceJSON: string(staticEvidenceJSON), FindingsJSON: "[]"},
				"result-judge":  {ID: "result-judge", Verdict: releasecode.DispositionApproved, EvidenceJSON: string(judgeEvidenceJSON), FindingsJSON: "[]"},
			},
		},
	}
	return v2Fixture{input: in, root: root, head: head}
}

func TestReleaseShippedV2PassWritesDecision(t *testing.T) {
	f := v2PassFixture(t)
	violations, _, decision := runReleaseReviewV2Check(context.Background(), f.input)
	if hasBlockingViolation(violations) {
		t.Fatalf("valid v2 pass refused: %+v", violations)
	}
	if decision == nil || decision.Outcome != releasecode.ReleaseReviewDecisionApproved {
		t.Fatalf("expected one approved decision, got %+v", decision)
	}
	if len(decision.SelectedResultIDs) != 2 || decision.HeadCommit != f.head {
		t.Fatalf("decision is missing the selected rows or head: %+v", decision)
	}
}

func TestReleaseShippedV2Refusals(t *testing.T) {
	t.Run("missing required row", func(t *testing.T) {
		f := v2PassFixture(t)
		f.input.CodeReview.Attempts = f.input.CodeReview.Attempts[:1]
		assertV2Refusal(t, f.input)
	})
	t.Run("scope mismatch", func(t *testing.T) {
		f := v2PassFixture(t)
		f.input.CodeReview.DeployCommit = strings.Repeat("e", 40)
		assertV2Refusal(t, f.input)
	})
	t.Run("inactive owner", func(t *testing.T) {
		f := v2PassFixture(t)
		f.input.CodeReview.ActiveProvider = transport.PluginIdentity{PluginID: "other", DiscoverySource: "embedded"}
		assertV2Refusal(t, f.input)
	})
	t.Run("claimant reviewer", func(t *testing.T) {
		f := v2PassFixture(t)
		f.input.CodeReview.Claimants = []string{"reviewer-1"}
		assertV2Refusal(t, f.input)
	})
	t.Run("implementer model", func(t *testing.T) {
		f := v2PassFixture(t)
		// Re-stamp the judge row with an implementer model.
		row := f.input.CodeReview.AttemptResults["result-judge"]
		ev, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
		if err != nil {
			t.Fatal(err)
		}
		ev.Model = "implementer-gpt"
		raw, _ := json.Marshal(ev)
		row.EvidenceJSON = string(raw)
		assertV2Refusal(t, f.input)
	})
	t.Run("no-verdict row", func(t *testing.T) {
		f := v2PassFixture(t)
		row := f.input.CodeReview.AttemptResults["result-judge"]
		ev, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
		if err != nil {
			t.Fatal(err)
		}
		ev.Disposition = releasecode.DispositionUnable
		ev.Complete = false
		ev.Reason = "timeout"
		ev.Model = ""
		ev.Coverage = releasecode.Coverage{}
		raw, _ := json.Marshal(ev)
		row.EvidenceJSON = string(raw)
		row.Verdict = releasecode.DispositionUnable
		assertV2Refusal(t, f.input)
	})
	t.Run("high not deferred", func(t *testing.T) {
		f := v2PassFixture(t)
		addV2HighFinding(t, &f, "judge", "attempt-judge", "result-judge")
		assertV2Refusal(t, f.input)
	})
	t.Run("base mismatch", func(t *testing.T) {
		f := v2PassFixture(t)
		mutateV2RequestScope(t, &f, "result-judge", func(r *reviewer.Request) { r.BaseRef = strings.Repeat("d", 40) })
		assertV2Refusal(t, f.input)
	})
	t.Run("roster mismatch", func(t *testing.T) {
		f := v2PassFixture(t)
		mutateV2RequestScope(t, &f, "result-judge", func(r *reviewer.Request) { r.Roster.TaskIDs = []string{"task-2"} })
		assertV2Refusal(t, f.input)
	})
	t.Run("policy mismatch", func(t *testing.T) {
		f := v2PassFixture(t)
		mutateV2RequestScope(t, &f, "result-judge", func(r *reviewer.Request) { r.PolicySHA256 = strings.Repeat("d", 64) })
		assertV2Refusal(t, f.input)
	})
	t.Run("structural without deterministic trust", func(t *testing.T) {
		f := v2PassFixture(t)
		row := f.input.CodeReview.AttemptResults["result-judge"]
		ev, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
		if err != nil {
			t.Fatal(err)
		}
		ev.TrustKind = "human"
		ev.Disposition = releasecode.DispositionStructural
		ev.Coverage = releasecode.Coverage{}
		raw, _ := json.Marshal(ev)
		row.EvidenceJSON = string(raw)
		assertV2Refusal(t, f.input)
	})
}

func assertV2Refusal(t *testing.T, in ReleaseDeployInput) {
	t.Helper()
	violations, _, decision := runReleaseReviewV2Check(context.Background(), in)
	if !hasBlockingViolation(violations) {
		t.Fatalf("expected a v2 refusal, got %+v (decision=%+v)", violations, decision)
	}
	if decision != nil {
		t.Fatalf("a refused v2 evaluation must not produce a decision: %+v", decision)
	}
}

// mutateV2RequestScope rewrites one attempt's stored request and repoints the
// bound digests so the mutation survives validation. It proves a scope field is
// independently checked across rows, not merely carried in the request.
func mutateV2RequestScope(t *testing.T, f *v2Fixture, resultID string, mutate func(*reviewer.Request)) {
	t.Helper()
	ev := &f.input.CodeReview
	row := ev.AttemptResults[resultID]
	if row == nil {
		t.Fatalf("no result %s", resultID)
	}
	decoded, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
	if err != nil {
		t.Fatal(err)
	}
	for i := range ev.Attempts {
		attempt := &ev.Attempts[i]
		if attempt.ResultID != resultID {
			continue
		}
		var request reviewer.Request
		if err := json.Unmarshal(attempt.RequestJSON, &request); err != nil {
			t.Fatal(err)
		}
		mutate(&request)
		request.InputID = ""
		digest, err := request.Digest()
		if err != nil {
			t.Fatalf("mutated request is invalid: %v", err)
		}
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		attempt.RequestJSON = raw
		attempt.RequestSHA256 = digest
		attempt.InputDigest = digest
		decoded.RequestSHA256 = digest
		rawEvidence, err := json.Marshal(decoded)
		if err != nil {
			t.Fatal(err)
		}
		row.EvidenceJSON = string(rawEvidence)
		return
	}
	t.Fatalf("no attempt for result %s", resultID)
}

// addV2HighFinding stamps one HIGH finding on a row and returns its
// reviewer-specific reference.
func addV2HighFinding(t *testing.T, f *v2Fixture, slot, attemptID, resultID string) string {
	t.Helper()
	row := f.input.CodeReview.AttemptResults[resultID]
	ev, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
	if err != nil {
		t.Fatal(err)
	}
	ev.Findings = []releasecode.EvidenceFinding{{Severity: "HIGH", Category: "Code Quality", File: "file.txt", Message: "fix it"}}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	row.EvidenceJSON = string(raw)
	findingsRaw, err := json.Marshal(ev.Findings)
	if err != nil {
		t.Fatal(err)
	}
	row.FindingsJSON = string(findingsRaw)
	var objects []json.RawMessage
	if err := json.Unmarshal(findingsRaw, &objects); err != nil {
		t.Fatal(err)
	}
	ref, err := releasecode.EvidenceFindingRef(slot, attemptID, resultID, 1, objects[0])
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// setV2Deferral installs an audited deferral bound to the given finding
// reference with the task evidence the gate requires.
func setV2Deferral(t *testing.T, f *v2Fixture, findings ...string) {
	t.Helper()
	deferrals := make([]releasecode.Deferral, 0, len(findings))
	for _, finding := range findings {
		deferrals = append(deferrals, releasecode.Deferral{
			Finding: finding, TaskID: "task", NamedTest: "TestDeferredBehavior", Reason: "tracked follow-up"})
	}
	f.input.CodeReview.DeferralOperator = "operator"
	f.input.CodeReview.Deferrals = deferrals
	f.input.CodeReview.DeferralTasks = map[string]DeferralTaskEvidence{
		"task": {Task: &model.Task{ID: "task", ProjectID: "project", Status: model.TaskStatusTodo, AcceptanceCriteria: "Add `TestDeferredBehavior`."}},
	}
}

// TestReleaseShippedV2DeferralBindsOwnReviewer proves a deferral only clears
// the finding it names on the reviewer row that owns it: one reviewer's HIGH
// stays a veto even when another reviewer's finding is deferred.
func TestReleaseShippedV2DeferralBindsOwnReviewer(t *testing.T) {
	t.Run("deferral never clears another reviewers finding", func(t *testing.T) {
		f := v2PassFixture(t)
		staticRef := addV2HighFinding(t, &f, "static", "attempt-static", "result-static")
		addV2HighFinding(t, &f, "judge", "attempt-judge", "result-judge")
		setV2Deferral(t, &f, staticRef)
		assertV2Refusal(t, f.input)
	})
	t.Run("both reviewers findings deferred passes", func(t *testing.T) {
		f := v2PassFixture(t)
		staticRef := addV2HighFinding(t, &f, "static", "attempt-static", "result-static")
		judgeRef := addV2HighFinding(t, &f, "judge", "attempt-judge", "result-judge")
		setV2Deferral(t, &f, staticRef, judgeRef)
		violations, drafts, decision := runReleaseReviewV2Check(context.Background(), f.input)
		if hasBlockingViolation(violations) {
			t.Fatalf("a fully deferred pass was refused: %+v", violations)
		}
		if len(drafts) != 2 || decision == nil {
			t.Fatalf("expected two deferral drafts and one decision, got %d drafts decision=%+v", len(drafts), decision)
		}
	})
}

// TestReleaseShippedAttemptsNeverFallBackToV1 proves the no-downgrade rule: a
// release with any attempt row is evaluated only on the version 2 path, and the
// version 2 path refuses when its rows are missing, incomplete or unreadable.
func TestReleaseShippedAttemptsNeverFallBackToV1(t *testing.T) {
	t.Run("attempt row but no version 2 result", func(t *testing.T) {
		in := approvedV1GoldenInput(t)
		in.CodeReview.HasAttempts = true
		in.CodeReview.Attempts = []model.ReleaseReviewAttempt{{Slot: "static", AttemptID: "a1", State: model.ReleaseReviewAttemptFinalized}}
		violations, _, _ := runCodeReviewEvidenceChecks(context.Background(), in)
		if !hasBlockingViolation(violations) {
			t.Fatalf("attempt row with no version 2 result fell back to v1: %+v", violations)
		}
	})
	t.Run("attempt row and an older version 1 APPROVED row", func(t *testing.T) {
		in := approvedV1GoldenInput(t)
		in.CodeReview.HasAttempts = true
		in.CodeReview.Attempts = []model.ReleaseReviewAttempt{{Slot: "static", AttemptID: "a1", State: model.ReleaseReviewAttemptAdmitted}}
		violations, _, _ := runCodeReviewEvidenceChecks(context.Background(), in)
		if !hasBlockingViolation(violations) {
			t.Fatalf("v2 path downgraded to the older v1 approval: %+v", violations)
		}
	})
	t.Run("attempts read unavailable", func(t *testing.T) {
		in := approvedV1GoldenInput(t)
		in.CodeReview.HasAttempts = true
		in.CodeReview.AttemptsReadError = "store unavailable"
		violations, _, _ := runCodeReviewEvidenceChecks(context.Background(), in)
		if !hasBlockingViolation(violations) {
			t.Fatalf("unavailable attempts read fell back to v1: %+v", violations)
		}
	})
}

// TestReleaseShippedV2RefusesUndeferredHigh isolates the refusal that a
// blocking finding with no supplied deferral produces. Every other check in
// the fixture passes: both required rows are finalized, in scope and owned by
// the active provider. Only the HIGH finding on the judge row blocks, and it
// has no deferral. The refusal must name the undeferred-HIGH remedy; if that
// branch is removed the loop falls through and emits a different (empty
// deferral) refusal, so this test turns red.
func TestReleaseShippedV2RefusesUndeferredHigh(t *testing.T) {
	f := v2PassFixture(t)
	addV2HighFinding(t, &f, "judge", "attempt-judge", "result-judge")
	violations, drafts, decision := runReleaseReviewV2Check(context.Background(), f.input)
	if decision != nil {
		t.Fatalf("an undeferred HIGH produced a decision: %+v", decision)
	}
	if len(drafts) != 0 {
		t.Fatalf("an undeferred HIGH produced deferral drafts: %+v", drafts)
	}
	if len(violations) != 1 {
		t.Fatalf("an undeferred HIGH must produce exactly one refusal, got %+v", violations)
	}
	if violations[0].Type != "code_review" || violations[0].Severity != "critical" {
		t.Fatalf("refusal = %+v, want a critical code_review violation", violations[0])
	}
	if !strings.Contains(violations[0].Description, "supply a deferral with --code-review-deferrals") {
		t.Fatalf("refusal did not come from the undeferred-HIGH check: %q", violations[0].Description)
	}
}

// TestReleaseShippedV2RefusesNoVerdictRow isolates the no-verdict refusal. The
// judge row carries an incomplete inability with a reason and no findings; the
// static row and every scope/owner/independence check pass. The refusal must
// identify the missing verdict rather than a generic incomplete evaluation, so
// removing the disposition check turns it red (the completeness check then
// emits a different message).
func TestReleaseShippedV2RefusesNoVerdictRow(t *testing.T) {
	f := v2PassFixture(t)
	row := f.input.CodeReview.AttemptResults["result-judge"]
	ev, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
	if err != nil {
		t.Fatal(err)
	}
	ev.Disposition = releasecode.DispositionUnable
	ev.Complete = false
	ev.Reason = "the reviewer timed out"
	ev.Model = ""
	ev.Coverage = releasecode.Coverage{}
	ev.Findings = nil
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	row.EvidenceJSON = string(raw)
	row.Verdict = releasecode.DispositionUnable

	violations, drafts, decision := runReleaseReviewV2Check(context.Background(), f.input)
	if decision != nil || len(drafts) != 0 {
		t.Fatalf("a no-verdict row produced a decision or drafts: decision=%+v drafts=%+v", decision, drafts)
	}
	if len(violations) != 1 {
		t.Fatalf("a no-verdict row must produce exactly one refusal, got %+v", violations)
	}
	if !strings.Contains(violations[0].Description, "no verdict") {
		t.Fatalf("refusal did not come from the no-verdict check: %q", violations[0].Description)
	}
}

func attestFixture(t *testing.T, required bool) v2Fixture {
	t.Helper()
	f := v2PassFixture(t)
	if required {
		doc := strings.ReplaceAll(v2PolicyYAML, "judge", "attest")
		if err := os.WriteFile(filepath.Join(f.root, reviewchain.PolicyPath), []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
	} else if err := os.Remove(filepath.Join(f.root, reviewchain.PolicyPath)); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", f.root, "commit", "-am", "attest policy")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit: %v %s", err, out)
	}
	ev := &f.input.CodeReview
	ev.DeployCommit = gitHead(t, f.root)
	policy, err := reviewchain.LoadPolicy(t.Context(), f.root, ev.DeployCommit)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := policy.Digest()
	if err != nil {
		t.Fatal(err)
	}
	ev.Attempts[1].Slot = "attest"
	for i := range ev.Attempts {
		a := &ev.Attempts[i]
		a.PolicySHA256 = digest
		mutateV2RequestScope(t, &f, a.ResultID, func(q *reviewer.Request) {
			q.PolicySHA256 = digest
			q.HeadCommit = ev.DeployCommit
			q.Reviewer.ID = a.Slot
		})
		row := ev.AttemptResults[a.ResultID]
		e, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
		if err != nil {
			t.Fatal(err)
		}
		e.Slot, e.PolicySHA256 = a.Slot, digest
		raw, _ := json.Marshal(e)
		row.EvidenceJSON = string(raw)
	}
	return f
}
func TestReleaseShippedV2PassesOnStaticAloneByDefault(t *testing.T) {
	f := attestFixture(t, false)
	f.input.CodeReview.Attempts = f.input.CodeReview.Attempts[:1]
	delete(f.input.CodeReview.AttemptResults, "result-judge")
	v, _, d := runCodeReviewEvidenceChecks(t.Context(), f.input)
	if len(v) != 0 || d == nil || d.Outcome != releasecode.ReleaseReviewDecisionApproved || len(d.SelectedResultIDs) != 1 || d.SelectedResultIDs[0] != "result-static" {
		t.Fatalf("static alone: violations=%v decision=%+v", v, d)
	}
}

func TestReleaseShippedV2RefusesMissingRequiredAttest(t *testing.T) {
	f := attestFixture(t, true)
	if v, _, d := runCodeReviewEvidenceChecks(t.Context(), f.input); len(v) != 0 || d == nil || len(d.SelectedResultIDs) != 2 {
		t.Fatalf("independent approval failed: %v", v)
	}
	f.input.CodeReview.Attempts = f.input.CodeReview.Attempts[:1]
	delete(f.input.CodeReview.AttemptResults, "result-judge")
	v, _, d := runCodeReviewEvidenceChecks(t.Context(), f.input)
	if d != nil || len(v) != 1 || !strings.Contains(v[0].Description, `required reviewer "attest"`) {
		t.Fatalf("missing attest: violations=%v decision=%+v", v, d)
	}
}

func TestReleaseShippedV2RefusesUndeferredHighFromOptionalAttest(t *testing.T) {
	f := attestFixture(t, false)
	if v, _, d := runCodeReviewEvidenceChecks(t.Context(), f.input); len(v) != 0 || d == nil || len(d.SelectedResultIDs) != 1 {
		t.Fatalf("clean optional review: %v", v)
	}
	addV2HighFinding(t, &f, "attest", "attempt-judge", "result-judge")
	row := f.input.CodeReview.AttemptResults["result-judge"]
	for _, severity := range []string{"HIGH", "CRITICAL"} {
		row.EvidenceJSON = strings.ReplaceAll(row.EvidenceJSON, "HIGH", severity)
		row.FindingsJSON = strings.ReplaceAll(row.FindingsJSON, "HIGH", severity)
		v, _, d := runCodeReviewEvidenceChecks(t.Context(), f.input)
		if d != nil || len(v) != 1 || !strings.Contains(v[0].Description, "v2:attest:") || !strings.Contains(v[0].Description, severity) {
			t.Fatalf("optional %s: violations=%v decision=%+v", severity, v, d)
		}
	}
	f.input.CodeReview.Attempts[1].State = model.ReleaseReviewAttemptBound
	v, _, d := runCodeReviewEvidenceChecks(t.Context(), f.input)
	if d != nil || len(v) != 1 || !strings.Contains(v[0].Description, "not finalized") {
		t.Fatalf("unfinished optional: %v", v)
	}
}
