package embeddedstorage

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

const embeddedV2PolicyYAML = `version: 1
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

const embeddedV2Provider = "fixture-provider"

type v2DeployFixture struct {
	store        *sqlite.SQLiteStore
	release      string
	head         string
	params       []byte
	followUpTask string
	judgeRef     string
}

// newV2DeployFixture builds a real local store whose one release has a
// committed review policy, two finalized version 2 reviewer rows bound to the
// deploy commit, and a clean pushed worktree. It is the end-to-end fixture for
// the deploy decision write.
func newV2DeployFixture(t *testing.T) v2DeployFixture {
	return buildV2DeployFixture(t, false)
}

// newV2DeferralFixture is newV2DeployFixture with one HIGH finding on the judge
// row and an open backpack task to defer it to.
func newV2DeferralFixture(t *testing.T) v2DeployFixture {
	return buildV2DeployFixture(t, true)
}

func buildV2DeployFixture(t *testing.T, highOnJudge bool) v2DeployFixture {
	t.Helper()
	withCleanGitCwd(t)
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	var judgeRef string
	body := []byte("committed content\n")
	if err := os.WriteFile(filepath.Join(root, "file.txt"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, reviewchain.PolicyPath), []byte(embeddedV2PolicyYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "file.txt", reviewchain.PolicyPath},
		{"commit", "-m", "release review fixture"},
		{"branch", "fixture-upstream"},
		{"branch", "--set-upstream-to=fixture-upstream"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	head, err := releasecode.Head(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}

	dbRoot := t.TempDir()
	store, err := sqlite.New(filepath.Join(dbRoot, "store.db"), dbRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "project"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{
		ProjectID: project.ID, Name: "release", Status: "in_progress",
		Labels: []string{"repo:" + filepath.Base(root)},
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, ReleaseID: release.ID, Title: "the only task"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx,
		`UPDATE tasks SET status='completed', completed_at=?, claimed_by='', claimed_at=NULL WHERE id=?`,
		timefmt.Format(time.Now()), task.ID); err != nil {
		t.Fatal(err)
	}
	// A deferral links an open backlog task that is not in the release, so it
	// does not affect the completeness count.
	followUp, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID: project.ID, Title: "follow-up", AcceptanceCriteria: "Add `TestDeferredBehavior`.",
	})
	if err != nil {
		t.Fatal(err)
	}

	policy, err := reviewchain.LoadPolicy(ctx, root, head)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := policy.Digest()
	if err != nil {
		t.Fatal(err)
	}
	owner := reviewer.Provider{PluginID: embeddedV2Provider, DiscoverySource: "installed", Component: "example"}
	scope := reviewchain.ReleaseScope{
		ProjectID: project.ID, ReleaseID: release.ID,
		BaseRef: strings.Repeat("a", 40), HeadCommit: head, Root: root,
		TaskIDs: []string{task.ID},
		Files: []reviewer.File{{
			Path: "file.txt", Status: "M", Bytes: int64(len(body)), SHA256: releasecode.Hash(body),
		}},
		Guidance: "certify release", PolicySHA256: digest,
	}

	for _, row := range []struct {
		slot        string
		identity    reviewer.Reviewer
		trust       string
		kind        string
		reviewerID  string
		disposition string
		coverage    releasecode.Coverage
		findings    []releasecode.EvidenceFinding
	}{
		{
			slot: "static", trust: "deterministic", reviewerID: "static-reviewer",
			disposition: releasecode.DispositionStructural,
			identity: reviewer.Reviewer{
				ID: "static", TrustKind: "deterministic", Owner: owner, Provider: owner,
				AdapterVersion: "1", ConfigSHA256: strings.Repeat("c", 64),
			},
			coverage: releasecode.Coverage{Structural: true, Applicable: 1, Completed: 1},
		},
		{
			slot: "judge", trust: "human", kind: "human", reviewerID: "judge-reviewer",
			disposition: releasecode.DispositionApproved,
			identity: reviewer.Reviewer{
				ID: "judge", TrustKind: "human", Owner: owner, Provider: owner,
				AdapterVersion: "1", ConfigSHA256: strings.Repeat("d", 64),
			},
			findings: func() []releasecode.EvidenceFinding {
				if !highOnJudge {
					return []releasecode.EvidenceFinding{}
				}
				return []releasecode.EvidenceFinding{{Severity: "HIGH", Category: "Code Quality", File: "file.txt", Message: "fix it"}}
			}(),
		},
	} {
		request, err := reviewchain.BuildRequest(scope, row.identity)
		if err != nil {
			t.Fatal(err)
		}
		request.InputID = ""
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		requestSHA := releasecode.Hash(raw)
		attempt, err := store.AdmitReleaseReviewAttempt(ctx, model.AdmitReleaseReviewAttempt{
			ProjectID: project.ID, ReleaseID: release.ID, Slot: row.slot,
			OwnerPluginID: owner.PluginID, OwnerSource: owner.DiscoverySource, OwnerComponent: owner.Component,
			AdapterVersion: row.identity.AdapterVersion, ConfigSHA256: row.identity.ConfigSHA256, PolicySHA256: digest,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.BindReleaseReviewAttemptScope(ctx, attempt.AttemptID, raw, requestSHA); err != nil {
			t.Fatal(err)
		}
		if row.findings == nil {
			row.findings = []releasecode.EvidenceFinding{}
		}
		findingsRaw, err := json.Marshal(row.findings)
		if err != nil {
			t.Fatal(err)
		}
		evidence := releasecode.EvidenceV2{
			Version: releasecode.Version2, AttemptID: attempt.AttemptID, Slot: row.slot,
			ProjectID: project.ID, ReleaseID: release.ID,
			RequestSHA256: requestSHA, PolicySHA256: digest,
			Owner:      releasecode.Tuple{PluginID: owner.PluginID, DiscoverySource: owner.DiscoverySource, Component: owner.Component},
			Provider:   releasecode.Tuple{PluginID: owner.PluginID, DiscoverySource: owner.DiscoverySource, Component: owner.Component},
			Adapter:    releasecode.Adapter{Version: row.identity.AdapterVersion, ConfigSHA256: row.identity.ConfigSHA256},
			ReviewerID: row.reviewerID, ReviewerKind: row.kind, Model: "",
			TrustKind: row.trust, Summary: "reviewed", Disposition: row.disposition, Complete: true,
			Coverage: row.coverage, Findings: row.findings,
		}
		rawEvidence, err := json.Marshal(evidence)
		if err != nil {
			t.Fatal(err)
		}
		result, err := store.FinalizeReleaseReviewAttempt(ctx, model.FinalizeReleaseReviewAttempt{
			AttemptID: attempt.AttemptID, Verdict: row.disposition, FindingsJSON: string(findingsRaw), EvidenceJSON: string(rawEvidence),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(row.findings) > 0 {
			var objects []json.RawMessage
			if err := json.Unmarshal(findingsRaw, &objects); err != nil {
				t.Fatal(err)
			}
			ref, err := releasecode.EvidenceFindingRef(row.slot, attempt.AttemptID, result.ID, 1, objects[0])
			if err != nil {
				t.Fatal(err)
			}
			judgeRef = ref
		}
	}

	params, err := json.Marshal(map[string]any{
		"id": release.ID, "entity": "releases", "body": map[string]string{"status": "deployed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return v2DeployFixture{store: store, release: release.ID, head: head, params: params, followUpTask: followUp.ID, judgeRef: judgeRef}
}

func decisionRowCount(t *testing.T, f v2DeployFixture) int {
	t.Helper()
	var count int
	if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM release_review_decisions WHERE release_id=?`, f.release).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func releaseStatus(t *testing.T, f v2DeployFixture) string {
	t.Helper()
	release, err := f.store.GetRelease(context.Background(), f.release)
	if err != nil {
		t.Fatal(err)
	}
	return release.Status
}

func TestReleaseShippedV2DeployWritesExactlyOneDecision(t *testing.T) {
	f := newV2DeployFixture(t)
	if _, err := handleUpdateRelease(f.store)(fixtureReviewContext(t, embeddedV2Provider), f.params); err != nil {
		t.Fatalf("version 2 deploy refused: %v", err)
	}
	if status := releaseStatus(t, f); status != "deployed" {
		t.Fatalf("release status = %q, want deployed", status)
	}
	if count := decisionRowCount(t, f); count != 1 {
		t.Fatalf("release review decisions = %d, want exactly one", count)
	}
	var outcome, head, selected, decided string
	if err := f.store.DB().QueryRow(`SELECT outcome, head_commit, selected_result_ids, decided_at
		FROM release_review_decisions WHERE release_id=?`, f.release).Scan(&outcome, &head, &selected, &decided); err != nil {
		t.Fatal(err)
	}
	if outcome != releasecode.ReleaseReviewDecisionApproved || head != f.head {
		t.Fatalf("decision = %q head=%q, want approved at %s", outcome, head, f.head)
	}
	var selectedIDs []string
	if err := json.Unmarshal([]byte(selected), &selectedIDs); err != nil {
		t.Fatalf("selected_result_ids is not a JSON array: %v", err)
	}
	if len(selectedIDs) != 2 {
		t.Fatalf("decision did not record both selected rows: %q", selected)
	}
	if decided == "" {
		t.Fatal("decision has no fixed-width decided_at")
	}
}

// TestReleaseShippedV2DeferralDeployWritesDecisionAndAudit proves the local
// deploy accepts a version 2 release whose only blocker is a HIGH finding
// covered by an audited deferral, and commits both the release review decision
// and the deferral audit in the one transition.
func TestReleaseShippedV2DeferralDeployWritesDecisionAndAudit(t *testing.T) {
	f := newV2DeferralFixture(t)
	if f.judgeRef == "" {
		t.Fatal("fixture did not compute the judge finding reference")
	}
	params, err := json.Marshal(map[string]any{
		"id": f.release, "entity": "releases", "body": map[string]string{"status": "deployed"},
		"operator": "operator",
		"code_review_deferrals": []map[string]string{{
			"finding": f.judgeRef, "task_id": f.followUpTask,
			"named_test": "TestDeferredBehavior", "reason": "tracked follow-up",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handleUpdateRelease(f.store)(fixtureReviewContext(t, embeddedV2Provider), params); err != nil {
		t.Fatalf("version 2 deferral deploy refused: %v", err)
	}
	if status := releaseStatus(t, f); status != "deployed" {
		t.Fatalf("release status = %q, want deployed", status)
	}
	if count := decisionRowCount(t, f); count != 1 {
		t.Fatalf("release review decisions = %d, want exactly one", count)
	}
	var finding string
	var audits int
	if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM release_code_review_deferrals WHERE release_id=?`, f.release).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("deferral audits = %d, want exactly one", audits)
	}
	if err := f.store.DB().QueryRow(`SELECT finding_id FROM release_code_review_deferrals WHERE release_id=?`, f.release).Scan(&finding); err != nil {
		t.Fatal(err)
	}
	if finding != f.judgeRef {
		t.Fatalf("deferral audit bound finding %q, want the version 2 reference %q", finding, f.judgeRef)
	}
}

// TestAcceptedDeferralDraftsBindsV2ReviewerRow proves the local deferral audit
// accepts a version 2 draft bound to the exact reviewer row and attempt it was
// accepted from, and refuses one bound to a different attempt.
func TestAcceptedDeferralDraftsBindsV2ReviewerRow(t *testing.T) {
	deferral := releasecode.Deferral{Finding: "v2:judge:attempt-judge:result-judge:1:abc", TaskID: "task", NamedTest: "TestDeferredBehavior", Reason: "tracked"}
	draft := releasecode.DeferralAuditDraft{
		Deferral:        deferral,
		ReleaseID:       "release",
		ReviewResultID:  "result-judge",
		ReviewAttemptID: "attempt-judge",
		Operator:        "operator",
		DeployCommit:    "head",
	}
	input := gates.ReleaseDeployInput{
		ReleaseID: "release",
		CodeReview: gates.CodeReviewEvidence{
			HasAttempts:  true,
			DeployCommit: "head",
			Attempts: []model.ReleaseReviewAttempt{
				{Slot: "static", AttemptID: "attempt-static", ResultID: "result-static"},
				{Slot: "judge", AttemptID: "attempt-judge", ResultID: "result-judge"},
			},
		},
	}
	intent := service.ReleaseTransitionIntent{Operator: "operator", Deferrals: []releasecode.Deferral{deferral}}
	result := coregate.RunResult{Annotations: []any{draft}}
	drafts, err := acceptedDeferralDrafts(result, input, intent)
	if err != nil || len(drafts) != 1 {
		t.Fatalf("a correctly bound v2 deferral was refused: drafts=%+v err=%v", drafts, err)
	}

	misbound := draft
	misbound.ReviewAttemptID = "attempt-static"
	if _, err := acceptedDeferralDrafts(coregate.RunResult{Annotations: []any{misbound}}, input, intent); err == nil {
		t.Fatal("a deferral bound to another reviewer's attempt was accepted")
	}
}

func TestReleaseShippedDecisionWriteIsAtomic(t *testing.T) {
	t.Run("failed status write leaves no decision row", func(t *testing.T) {
		f := newV2DeployFixture(t)
		if _, err := f.store.DB().Exec(`CREATE TRIGGER refuse_deploy BEFORE UPDATE ON releases
			WHEN NEW.status='deployed'
			BEGIN SELECT RAISE(ABORT, 'status write failed after decision'); END`); err != nil {
			t.Fatal(err)
		}
		_, err := handleUpdateRelease(f.store)(fixtureReviewContext(t, embeddedV2Provider), f.params)
		if err == nil || !strings.Contains(err.Error(), "status write failed after decision") {
			t.Fatalf("expected the status write to fail, got %v", err)
		}
		if count := decisionRowCount(t, f); count != 0 {
			t.Fatalf("failed status write left %d decision row(s)", count)
		}
		if status := releaseStatus(t, f); status != "in_progress" {
			t.Fatalf("failed status write changed the release to %q", status)
		}
	})

	t.Run("failed decision write leaves the release undeployed", func(t *testing.T) {
		f := newV2DeployFixture(t)
		if _, err := f.store.DB().Exec(`CREATE TRIGGER refuse_decision BEFORE INSERT ON release_review_decisions
			BEGIN SELECT RAISE(ABORT, 'decision write failed'); END`); err != nil {
			t.Fatal(err)
		}
		_, err := handleUpdateRelease(f.store)(fixtureReviewContext(t, embeddedV2Provider), f.params)
		if err == nil || !strings.Contains(err.Error(), "decision write failed") {
			t.Fatalf("expected the decision write to fail, got %v", err)
		}
		if status := releaseStatus(t, f); status != "in_progress" {
			t.Fatalf("failed decision write still deployed the release: %q", status)
		}
	})
}
