package gates

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func initNamedRepo(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	initRepoAt(t, dir)
	return dir
}

func checkReleaseDeploy(t *testing.T, input ReleaseDeployInput) gate.GateResult {
	t.Helper()
	res, err := NewReleaseShippedGate().Check(context.Background(), gate.StageOutput{Data: input})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	return res
}

func assertOneCriticalOperability(t *testing.T, res gate.GateResult) gate.Violation {
	t.Helper()
	if res.Passed {
		t.Fatal("expected gate to refuse deploy")
	}
	if len(res.Violations) != 1 {
		t.Fatalf("violations = %v, want exactly one", res.Violations)
	}
	v := res.Violations[0]
	if v.Type != "operability" || v.Severity != "critical" {
		t.Fatalf("violation = %+v, want critical operability", v)
	}
	return v
}

func TestReleaseShippedGate_WrongCwdRefuses(t *testing.T) {
	cwd := initNamedRepo(t, "other-repo")
	resolution, err := ResolveTargetRepo([]string{"repo:required-repo"}, cwd)
	if err != nil {
		t.Fatalf("ResolveTargetRepo: %v", err)
	}
	v := assertOneCriticalOperability(t, checkReleaseDeploy(t, ReleaseDeployInput{Resolution: resolution}))
	if !strings.Contains(v.Description, "required-repo") {
		t.Errorf("violation does not name required checkout directory: %s", v.Description)
	}
	if !strings.Contains(v.Description, "weft releases update --release-id") {
		t.Errorf("violation does not include deploy CLI instruction: %s", v.Description)
	}
}

func TestReleaseShippedGate_CwdOutsideWorktreeRefuses(t *testing.T) {
	resolution, err := ResolveTargetRepo([]string{"repo:required-repo"}, t.TempDir())
	if err != nil {
		t.Fatalf("ResolveTargetRepo: %v", err)
	}
	assertOneCriticalOperability(t, checkReleaseDeploy(t, ReleaseDeployInput{Resolution: resolution}))
}

func TestReleaseShippedGate_NoRepoLabelDoesNotInspectCwd(t *testing.T) {
	cwd := initNamedRepo(t, "unrelated-repo")
	writeUntracked(t, cwd, "dirty.txt")
	resolution, err := ResolveTargetRepo(nil, cwd)
	if err != nil {
		t.Fatalf("ResolveTargetRepo: %v", err)
	}
	res := checkReleaseDeploy(t, ReleaseDeployInput{Resolution: resolution})
	assertOneCriticalOperability(t, res)
	for _, v := range res.Violations {
		if v.Type == "git_state" {
			t.Fatalf("unexpected git_state violation against unrelated cwd: %+v", v)
		}
	}
}

func TestReleaseShippedGate_ZeroResolutionRefuses(t *testing.T) {
	assertOneCriticalOperability(t, checkReleaseDeploy(t, ReleaseDeployInput{}))
}

func TestReleaseShippedGate_ReleaseUnavailableRefuses(t *testing.T) {
	assertOneCriticalOperability(t, checkReleaseDeploy(t, ReleaseDeployInput{
		Resolution: Resolution{Status: ResolutionReleaseUnavailable},
	}))
}

func TestReleaseShippedGate_ResolvedCleanPushedRepoHasNoOperabilityViolation(t *testing.T) {
	res := checkReleaseDeploy(t, ReleaseDeployInput{Resolution: cleanPushedResolution(t)})
	for _, v := range res.Violations {
		if v.Type == "operability" {
			t.Fatalf("unexpected operability violation: %+v", v)
		}
	}
	if !res.Passed {
		t.Fatalf("expected gate to pass: %v", res.Violations)
	}
}

func TestTargetResolutionViolationOffersNoBypassAdvice(t *testing.T) {
	statuses := []ResolutionStatus{
		ResolutionUnset,
		ResolutionNoRepoLabel,
		ResolutionNoCwd,
		ResolutionCwdNotAWorktree,
		ResolutionCwdRepoMismatch,
		ResolutionReleaseUnavailable,
		ResolutionResolved,
	}
	for _, status := range statuses {
		v := targetResolutionViolation("release-1", Resolution{Status: status, TargetRepo: "target-repo"})
		text := strings.ToLower(v.Description)
		if strings.Contains(text, "force") || strings.Contains(text, "drop the") {
			t.Errorf("status %v contains bypass advice: %s", status, v.Description)
		}
	}
}

// scope: is a work area (scope:core, scope:backlog), never a repository name.
// Only a nonblank repo: label names the target, even when a scope: value
// happens to equal the checkout's basename.
func TestResolveTargetRepo_RequiresRepoLabel(t *testing.T) {
	matching := initNamedRepo(t, "scope-target")
	weft := initNamedRepo(t, "weft")
	for _, tc := range []struct {
		name   string
		labels []string
		cwd    string
	}{
		{"scope literally matching the checkout", []string{"scope:scope-target"}, matching},
		{"work-area scope", []string{"scope:backlog"}, weft},
		{"blank repo beside scope", []string{"repo:  ", "scope:weft"}, weft},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolution, err := ResolveTargetRepo(tc.labels, tc.cwd)
			if err != nil {
				t.Fatalf("ResolveTargetRepo: %v", err)
			}
			if resolution.Status != ResolutionNoRepoLabel || resolution.TargetRepo != "" || len(resolution.Roots) != 0 {
				t.Fatalf("resolution = %+v, want missing repo label", resolution)
			}
			refusal := TargetResolutionRefusal("release-1", "the deploy", "operator cwd", resolution)
			if !strings.Contains(refusal, "add a `repo:<name>` label") || !strings.Contains(refusal, "`scope:` label names a work area and is not read as a repository") ||
				strings.Contains(refusal, "backlog") || strings.Contains(refusal, "scope-target") {
				t.Fatalf("refusal lacks the add-repo remedy or names the scope value: %s", refusal)
			}
		})
	}

	repoDir := initNamedRepo(t, "repo-target")
	resolution, err := ResolveTargetRepo([]string{"scope:core", "repo:repo-target"}, repoDir)
	if err != nil {
		t.Fatalf("repo with scope: %v", err)
	}
	if resolution.Status != ResolutionResolved || resolution.TargetRepo != "repo-target" || len(resolution.Roots) != 1 {
		t.Fatalf("explicit repo: beside an irrelevant scope: = %+v", resolution)
	}
}

func TestResolveTargetRepo_UnresolvedStatuses(t *testing.T) {
	tests := []struct {
		name   string
		labels []string
		cwd    string
		want   ResolutionStatus
	}{
		{name: "no cwd", labels: []string{"repo:target"}, cwd: "", want: ResolutionNoCwd},
		{name: "no label", cwd: t.TempDir(), want: ResolutionNoRepoLabel},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resolution, err := ResolveTargetRepo(tc.labels, tc.cwd)
			if err != nil {
				t.Fatalf("ResolveTargetRepo: %v", err)
			}
			if resolution.Status != tc.want {
				t.Fatalf("status = %v, want %v", resolution.Status, tc.want)
			}
		})
	}
}

func TestResolveTargetRepo_MatchingBasenameReturnsOneRoot(t *testing.T) {
	dir := initNamedRepo(t, "target-repo")
	resolution, err := ResolveTargetRepo([]string{"repo:target-repo"}, filepath.Join(dir, ".git"))
	if err != nil {
		t.Fatalf("ResolveTargetRepo: %v", err)
	}
	if resolution.Status != ResolutionResolved {
		t.Fatalf("status = %v, want ResolutionResolved", resolution.Status)
	}
	if len(resolution.Roots) != 1 || resolution.Roots[0] != dir {
		t.Fatalf("roots = %v, want [%s]", resolution.Roots, dir)
	}
}
