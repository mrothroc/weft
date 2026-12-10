package gates

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

// initRepo creates a fresh git repo and returns its path. Tests build their
// own deployment-readiness scenarios by composing dirty/pushed/clean repos.
func initRepoAt(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "--initial-branch=main")
	run("config", "user.email", "t@t.test")
	run("config", "user.name", "tester")
	run("commit", "--allow-empty", "-m", "init")
}

func cleanPushedResolution(t *testing.T) Resolution {
	t.Helper()
	remote := t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}

	local := t.TempDir()
	initRepoAt(t, local)
	cmd := exec.Command("git", "remote", "add", "origin", remote)
	cmd.Dir = local
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("add remote: %v %s", err, out)
	}
	cmd = exec.Command("git", "push", "-u", "origin", "main")
	cmd.Dir = local
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("push: %v %s", err, out)
	}
	return Resolution{
		Roots:      []string{local},
		TargetRepo: filepath.Base(local),
		Status:     ResolutionResolved,
	}
}

func writeUntracked(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseShippedGate_AllConditionsMet(t *testing.T) {
	dir := t.TempDir()
	initRepoAt(t, dir)
	resolution := cleanPushedResolution(t)

	g := NewReleaseShippedGate()
	out := gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          "r1",
			TaskCount:          3,
			CompletedTaskCount: 3,
			Resolution:         resolution,
		},
	}
	res, err := g.Check(context.Background(), withCompleteReviewContract(out))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if !res.Passed {
		t.Errorf("expected gate to pass; got violations: %v", res.Violations)
	}
}

func TestReleaseShippedGate_IncompleteTasksFlagged(t *testing.T) {
	g := NewReleaseShippedGate()
	out := gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:            "r2",
			TaskCount:            5,
			CompletedTaskCount:   3,
			IncompleteTaskTitles: []string{"Add filters", "Mobile responsive"},
			Resolution:           cleanPushedResolution(t),
		},
	}
	res, err := g.Check(context.Background(), withCompleteReviewContract(out))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if res.Passed {
		t.Error("expected gate to fail when 2 of 5 tasks incomplete")
	}
	found := false
	for _, v := range res.Violations {
		if v.Type == "completeness" && strings.Contains(v.Description, "2 task(s) not yet completed") {
			found = true
			if !strings.Contains(v.Description, `"Add filters"`) {
				t.Errorf("expected description to include incomplete title, got: %s", v.Description)
			}
		}
	}
	if !found {
		t.Errorf("expected completeness violation; got: %v", res.Violations)
	}
}

func TestReleaseShippedGate_DirtyWorktreeFlagged(t *testing.T) {
	dir := t.TempDir()
	initRepoAt(t, dir)
	writeUntracked(t, dir, "uncommitted.txt")

	g := NewReleaseShippedGate()
	out := gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          "r3",
			TaskCount:          1,
			CompletedTaskCount: 1,
			Resolution: Resolution{
				Roots:      []string{dir},
				TargetRepo: filepath.Base(dir),
				Status:     ResolutionResolved,
			},
		},
	}
	res, err := g.Check(context.Background(), withCompleteReviewContract(out))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if res.Passed {
		t.Error("expected gate to fail with dirty worktree")
	}
	found := false
	for _, v := range res.Violations {
		if v.Type == "git_state" && strings.Contains(v.Description, "uncommitted file") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected git_state violation about uncommitted files; got: %v", res.Violations)
	}
}

func TestReleaseShippedGate_NoUpstreamFlagged(t *testing.T) {
	dir := t.TempDir()
	initRepoAt(t, dir)

	g := NewReleaseShippedGate()
	out := gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          "r4",
			TaskCount:          1,
			CompletedTaskCount: 1,
			Resolution: Resolution{
				Roots:      []string{dir},
				TargetRepo: filepath.Base(dir),
				Status:     ResolutionResolved,
			},
		},
	}
	res, err := g.Check(context.Background(), withCompleteReviewContract(out))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if res.Passed {
		t.Error("expected gate to fail when worktree has no upstream configured")
	}
	found := false
	for _, v := range res.Violations {
		if v.Type == "git_state" && strings.Contains(v.Description, "no upstream") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected git_state violation about no upstream; got: %v", res.Violations)
	}
}

func TestReleaseShippedGate_AheadOfUpstreamFlagged(t *testing.T) {
	// Build a "remote" repo and a "local" clone, then make a local commit
	// that hasn't been pushed.
	remote := t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}

	local := t.TempDir()
	run := func(dir string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run(local, "init", "--initial-branch=main")
	run(local, "config", "user.email", "t@t.test")
	run(local, "config", "user.name", "tester")
	run(local, "commit", "--allow-empty", "-m", "init")
	run(local, "remote", "add", "origin", remote)
	run(local, "push", "-u", "origin", "main")
	// Now make a local commit that is ahead of origin.
	run(local, "commit", "--allow-empty", "-m", "ahead")

	g := NewReleaseShippedGate()
	out := gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          "r5",
			TaskCount:          1,
			CompletedTaskCount: 1,
			Resolution: Resolution{
				Roots:      []string{local},
				TargetRepo: filepath.Base(local),
				Status:     ResolutionResolved,
			},
		},
	}
	res, err := g.Check(context.Background(), withCompleteReviewContract(out))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if res.Passed {
		t.Error("expected gate to fail when local is ahead of upstream")
	}
	found := false
	for _, v := range res.Violations {
		if v.Type == "git_state" && strings.Contains(v.Description, "unpushed commit") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected git_state violation about unpushed commits; got: %v", res.Violations)
	}
}

// release-scoped code-review subchecks
//
// These tests pin the structural-fix contract: the release_shipped gate
// refuses the in_progress→deployed transition when the release has no
// APPROVED release-scoped code-review evidence, surfaces a
// WARNING when the latest review's source_sha is stale relative to the
// release, and honors the explicit --allow-skip-code-review bypass
// while rejecting bare force=true.

func TestReleaseShippedGate_RejectsWithoutCodeReview(t *testing.T) {
	g := NewReleaseShippedGate()
	out := gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          "r-no-review",
			TaskCount:          2,
			CompletedTaskCount: 2,
			Resolution:         cleanPushedResolution(t),
			CodeReview: CodeReviewEvidence{
				Required: true,
				// LatestVerdict is empty → no review exists.
			},
		},
	}
	res, err := g.Check(context.Background(), withCompleteReviewContract(out))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if res.Passed {
		t.Error("expected gate to fail when required code review is missing")
	}
	found := false
	for _, v := range res.Violations {
		if v.Type == "code_review" && strings.Contains(v.Description, "no release-scoped") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected code_review violation about missing release-scoped review; got: %v", res.Violations)
	}
}

func TestReleaseShippedGate_PassesWithApprovedCodeReview(t *testing.T) {
	g := NewReleaseShippedGate()
	out := gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          "r-approved",
			TaskCount:          1,
			CompletedTaskCount: 1,
			Resolution:         cleanPushedResolution(t),
			CodeReview: CodeReviewEvidence{
				Required:         true,
				LatestVerdict:    "approved",
				ReleaseSourceSHA: "abc",
				LatestSourceSHA:  "abc",
			},
		},
	}
	res, err := g.Check(context.Background(), withCompleteReviewContract(out))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if !res.Passed {
		t.Errorf("expected gate to pass with approved+matching-sha code review; got violations: %v", res.Violations)
	}
}

func TestReleaseShippedGate_RejectsNeedsRevisionCodeReview(t *testing.T) {
	g := NewReleaseShippedGate()
	out := gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          "r-needs-revision",
			TaskCount:          1,
			CompletedTaskCount: 1,
			Resolution:         cleanPushedResolution(t),
			CodeReview: CodeReviewEvidence{
				Required:      true,
				LatestVerdict: "needs_revision",
			},
		},
	}
	res, err := g.Check(context.Background(), withCompleteReviewContract(out))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if res.Passed {
		t.Error("expected gate to fail when latest review is needs_revision")
	}
	found := false
	for _, v := range res.Violations {
		if v.Type == "code_review" && strings.Contains(v.Description, "needs_revision") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected code_review violation citing needs_revision verdict; got: %v", res.Violations)
	}
}

func TestReleaseShippedGate_WarnsOnStaleSourceSHA(t *testing.T) {
	g := NewReleaseShippedGate()
	out := gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          "r-stale",
			TaskCount:          1,
			CompletedTaskCount: 1,
			Resolution:         cleanPushedResolution(t),
			CodeReview: CodeReviewEvidence{
				Required:         true,
				LatestVerdict:    "approved",
				ReleaseSourceSHA: "newsha",
				LatestSourceSHA:  "oldsha",
			},
		},
	}
	res, err := g.Check(context.Background(), withCompleteReviewContract(out))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if !res.Passed {
		t.Errorf("stale SHA must NOT block the gate (Passed expected true); got violations: %v", res.Violations)
	}
	foundWarning := false
	for _, v := range res.Violations {
		if v.Type == "code_review_stale" && v.Severity == "WARNING" {
			foundWarning = true
			if !strings.Contains(v.Description, "oldsha") || !strings.Contains(v.Description, "newsha") {
				t.Errorf("WARNING violation should cite both SHAs; got: %s", v.Description)
			}
			// The staleness message must include the rollout-window
			// hint so operators inside the SHA-alignment rollout
			// window are steered to rebuild + reinstall the relevant
			// plugin + restart instead of treating the WARNING as real
			// drift. Phrase is verbatim from source_sha.go's
			// writeSourceSHAWarning + gate_runner.go's
			// ErrCloudReviewPipelineBehindExpectedVersion so
			// search-ability across runbooks stays unified.
			for _, want := range []string{
				"review pipeline may be behind expected version",
				"weft plugin install <path>",
				"restart Claude",
			} {
				if !strings.Contains(v.Description, want) {
					t.Errorf("stale-SHA WARNING must include rollout-window hint substring %q; got: %s", want, v.Description)
				}
			}
		}
	}
	if !foundWarning {
		t.Errorf("expected WARNING code_review_stale violation when SHAs mismatch; got: %v", res.Violations)
	}
}

func TestReleaseShippedGate_AllowSkipBypassesEvidenceCheck(t *testing.T) {
	g := NewReleaseShippedGate()
	out := gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          "r-skip",
			TaskCount:          1,
			CompletedTaskCount: 1,
			Resolution:         cleanPushedResolution(t),
			CodeReview: CodeReviewEvidence{
				Required:      true,
				AllowSkipFlag: true,
				// no review exists, but operator opted in
			},
		},
	}
	res, err := g.Check(context.Background(), withCompleteReviewContract(out))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if !res.Passed {
		t.Errorf("expected gate to pass when operator sets AllowSkipFlag; got: %v", res.Violations)
	}
	// The bypass must still surface a WARNING / audit-visible signal so the
	// deploy isn't silent.
	foundBypassNotice := false
	for _, v := range res.Violations {
		if v.Type == "code_review_bypass" {
			foundBypassNotice = true
		}
	}
	if !foundBypassNotice {
		t.Errorf("expected an advisory code_review_bypass violation surfacing the skip; got: %v", res.Violations)
	}
}

func TestReleaseShippedGate_NotRequiredSkipsEvidenceCheck(t *testing.T) {
	// When Required=false (e.g. legacy releases with no code-review
	// expectation), the gate must not enforce the evidence check at all.
	g := NewReleaseShippedGate()
	out := gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          "r-legacy",
			TaskCount:          1,
			CompletedTaskCount: 1,
			Resolution:         cleanPushedResolution(t),
			CodeReview: CodeReviewEvidence{
				Required: false,
			},
		},
	}
	res, err := g.Check(context.Background(), withCompleteReviewContract(out))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if !res.Passed {
		t.Errorf("expected gate to pass when CodeReview.Required=false; got: %v", res.Violations)
	}
}

func TestHasBlockingViolationNormalizesAdvisorySeverityPolicy(t *testing.T) {
	tests := []struct {
		name       string
		severity   string
		wantBlocks bool
	}{
		{name: "mixed_case_warning_is_advisory", severity: "Warning", wantBlocks: false},
		{name: "padded_lower_info_is_advisory", severity: " info ", wantBlocks: false},
		{name: "trailing_space_warning_is_advisory", severity: "WARNING ", wantBlocks: false},
		{name: "mixed_case_info_is_advisory", severity: "Info", wantBlocks: false},
		{name: "lowercase_critical_blocks", severity: "critical", wantBlocks: true},
		{name: "uppercase_critical_blocks", severity: "CRITICAL", wantBlocks: true},
		{name: "empty_severity_blocks", severity: "", wantBlocks: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := hasBlockingViolation([]gate.Violation{{Severity: tc.severity}})
			if got != tc.wantBlocks {
				t.Fatalf("hasBlockingViolation(%q) = %v, want %v",
					tc.severity, got, tc.wantBlocks)
			}
		})
	}
}

func TestReleaseShippedGate_BadInputType(t *testing.T) {
	g := NewReleaseShippedGate()
	_, err := g.Check(context.Background(), gate.StageOutput{Data: "not the right shape"})
	if err == nil {
		t.Error("expected gate to return an error on wrong input type")
	}
}

func dependencyGateInput(t *testing.T, ev ReleaseDependencyEvidence) gate.StageOutput {
	t.Helper()
	return withCompleteReviewContract(gate.StageOutput{
		Data: ReleaseDeployInput{
			ReleaseID:          "r2",
			TaskCount:          1,
			CompletedTaskCount: 1,
			Resolution:         cleanPushedResolution(t),
			DependencyOrder:    ev,
		},
	})
}

func TestReleaseShippedGate_ReleaseDependencyBlocks(t *testing.T) {
	reason := "release r2 depends on release(s) that have not shipped: r1 (r1, status planned). Deploy them first, or, if one will not ship, remove the dependency with `weft releases remove_dep`"
	res, err := NewReleaseShippedGate().Check(context.Background(), dependencyGateInput(t, ReleaseDependencyEvidence{Blocked: true, Reason: reason}))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if res.Passed {
		t.Error("expected gate to fail while a depended-on release has not shipped")
	}
	var found []gate.Violation
	for _, v := range res.Violations {
		if v.Type == "release_dependencies" {
			found = append(found, v)
		}
	}
	if len(found) != 1 || found[0].Severity != "critical" || found[0].Description != reason {
		t.Errorf("expected one critical release_dependencies violation carrying the policy reason; got: %v", res.Violations)
	}
}

func TestReleaseShippedGate_ReleaseDependencyNotBlockedIsSilent(t *testing.T) {
	res, err := NewReleaseShippedGate().Check(context.Background(), dependencyGateInput(t, ReleaseDependencyEvidence{}))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if !res.Passed {
		t.Errorf("expected gate to pass with no blocking dependency; got: %v", res.Violations)
	}
	for _, v := range res.Violations {
		if strings.HasPrefix(v.Type, "release_dependencies") {
			t.Errorf("did not expect a dependency violation, got: %v", v)
		}
	}
}

// An archived blocker satisfies the dependency; the gate passes and records
// it with a non-blocking INFO note.
func TestReleaseShippedGate_ArchivedBlockerIsInfo(t *testing.T) {
	res, err := NewReleaseShippedGate().Check(context.Background(), dependencyGateInput(t, ReleaseDependencyEvidence{ArchivedBlockers: []string{"old (r0)"}}))
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if !res.Passed {
		t.Fatalf("an archived-blocker note must not block; got: %v", res.Violations)
	}
	var notes []gate.Violation
	for _, v := range res.Violations {
		if v.Type == "release_dependencies_archived_blocker" {
			notes = append(notes, v)
		}
	}
	if len(notes) != 1 || notes[0].Severity != "info" || !strings.Contains(notes[0].Description, "old (r0)") {
		t.Errorf("expected one INFO archived-blocker note naming old (r0); got: %v", res.Violations)
	}
}
