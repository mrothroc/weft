package acceptance

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// gitFixture initializes a git repo with one initial commit on a base
// branch so origin/main equivalents can be resolved.
func gitFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "README.md"), "initial\n")
	runGitCmd(t, root, "init", "-q", "-b", "main")
	runGitCmd(t, root, "config", "user.email", "test@example.com")
	runGitCmd(t, root, "config", "user.name", "Test User")
	runGitCmd(t, root, "add", ".")
	runGitCmd(t, root, "commit", "-q", "-m", "initial")
	return root
}

func TestAcceptanceCheckGate_RejectsEmptyDiff(t *testing.T) {
	root := gitFixture(t)

	g := &AcceptanceCheckGate{}
	findings, err := g.Check(context.Background(), AcceptanceInput{Root: root})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("expected exactly 1 finding, got %d: %+v", len(findings), findings)
	}
	if findings[0].Severity != "CRITICAL" {
		t.Fatalf("expected CRITICAL severity, got %q", findings[0].Severity)
	}
	if !strings.Contains(findings[0].Message, "empty patch") {
		t.Fatalf("expected message to mention empty patch, got %q", findings[0].Message)
	}
}

func TestAcceptanceCheckGate_ApprovesUncommittedChange(t *testing.T) {
	root := gitFixture(t)
	writeFile(t, filepath.Join(root, "README.md"), "initial\nupdated\n")

	g := &AcceptanceCheckGate{}
	evaluation, err := g.Evaluate(context.Background(), AcceptanceInput{Root: root})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(evaluation.Findings) != 0 || !evaluation.NoNamedPaths || evaluation.ComparedPaths != 0 || evaluation.Skipped {
		t.Fatalf("expected a nonempty diff with no named paths, got %+v", evaluation)
	}
}

func TestAcceptanceCheckGate_ApprovesUntrackedFile(t *testing.T) {
	root := gitFixture(t)
	writeFile(t, filepath.Join(root, "newpkg/new.go"), "package newpkg\n")

	g := &AcceptanceCheckGate{}
	evaluation, err := g.Evaluate(context.Background(), AcceptanceInput{Root: root})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(evaluation.Findings) != 0 || !evaluation.NoNamedPaths || evaluation.ComparedPaths != 0 || evaluation.Skipped {
		t.Fatalf("expected a nonempty diff with no named paths, got %+v", evaluation)
	}
}

func TestAcceptanceCheckGate_ApprovesCommittedChange(t *testing.T) {
	root := gitFixture(t)
	runGitCmd(t, root, "checkout", "-q", "-b", "feat/work")
	writeFile(t, filepath.Join(root, "newpkg/new.go"), "package newpkg\n")
	runGitCmd(t, root, "add", ".")
	runGitCmd(t, root, "commit", "-q", "-m", "feat: add newpkg")

	g := &AcceptanceCheckGate{}
	evaluation, err := g.Evaluate(context.Background(), AcceptanceInput{Root: root})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(evaluation.Findings) != 0 || !evaluation.NoNamedPaths || evaluation.ComparedPaths != 0 || evaluation.Skipped {
		t.Fatalf("expected a nonempty diff with no named paths, got %+v", evaluation)
	}
}

func TestAcceptanceCheckGate_RejectsWhenACFileNotTouched(t *testing.T) {
	root := gitFixture(t)
	// Diff exists, but it touches an unrelated file.
	writeFile(t, filepath.Join(root, "unrelated.txt"), "hello\n")

	g := &AcceptanceCheckGate{}
	findings, err := g.Check(context.Background(), AcceptanceInput{
		Root:               root,
		AcceptanceCriteria: "- Publish `api/c2-openapi.yaml` as canonical self-hoster spec\n- Link from README.md",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("expected exactly 1 finding, got %+v", findings)
	}
	if findings[0].Severity != "CRITICAL" {
		t.Fatalf("expected CRITICAL severity, got %q", findings[0].Severity)
	}
	if !strings.Contains(findings[0].Message, "api/c2-openapi.yaml") {
		t.Fatalf("expected finding to name the missing file, got %q", findings[0].Message)
	}
}

func TestAcceptanceCheckGate_ApprovesWhenACFileTouched(t *testing.T) {
	root := gitFixture(t)
	writeFile(t, filepath.Join(root, "api/c2-openapi.yaml"), "openapi: 3.0.0\n")

	g := &AcceptanceCheckGate{}
	findings, err := g.Check(context.Background(), AcceptanceInput{
		Root:               root,
		AcceptanceCriteria: "Publish `api/c2-openapi.yaml` as canonical self-hoster spec",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected no findings, got %+v", findings)
	}
}

func TestAcceptanceCheckGate_ApprovesWhenACMentionsURL(t *testing.T) {
	root := gitFixture(t)
	writeFile(t, filepath.Join(root, "anything.txt"), "hello\n")

	g := &AcceptanceCheckGate{}
	evaluation, err := g.Evaluate(context.Background(), AcceptanceInput{
		Root:               root,
		AcceptanceCriteria: "Reference https://example.com/some/path/file.html in docs",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(evaluation.Findings) != 0 || !evaluation.NoNamedPaths || evaluation.ComparedPaths != 0 || evaluation.Skipped {
		t.Fatalf("expected a nonempty diff with no named paths, got %+v", evaluation)
	}
}

func TestAcceptanceCheckGate_RejectsWhenRootMissing(t *testing.T) {
	g := &AcceptanceCheckGate{}
	_, err := g.Check(context.Background(), AcceptanceInput{})
	if err == nil {
		t.Fatalf("expected error for missing root")
	}
}

func TestAcceptanceCheckGate_FailsOpenWhenNotGitRepo(t *testing.T) {
	root := t.TempDir()
	g := &AcceptanceCheckGate{}
	findings, err := g.Check(context.Background(), AcceptanceInput{Root: root})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(findings) != 1 || findings[0].Severity != "INFO" {
		t.Fatalf("expected single INFO finding for non-git root, got %+v", findings)
	}
}

// TestAcceptanceCheckGate_EnvironmentFindingsRouteToHumanDecision is the
// regression (parity with an earlier fix on build_test_gate.go, regression test
// TestRunCommand_EnvironmentFindingsRouteToHumanDecision). The
// fail-open branch in Check (collectTouchedPaths returned an error, e.g.
// not a git repo) used to emit ActionClass="AUTO_FIX", which tells the
// revision loop to rewrite the agent's code to make the finding go
// away. An inability to inspect the workspace diff is an environment
// constraint (no git, no repo, command blocked) — not a code bug — so
// the correct ActionClass is HUMAN_DECISION. HUMAN_DECISION routes
// through gate_runner's resolveKnowledgeBackedFindings path (KB hit
// upgrades to AUTO_FIX with the prior resolution; KB miss escalates),
// which is the operator-decides semantic the env-class message text
// already implies.
//
// The completion_evidence branches (empty diff, AC-referenced file not
// touched) still emit AUTO_FIX — those are real completion gaps the
// agent can resolve by producing the required changes; this regression
// pins them in place so a future refactor does not accidentally
// downgrade them along with the env branch.
func TestAcceptanceCheckGate_EnvironmentFindingsRouteToHumanDecision(t *testing.T) {
	t.Run("non_git_root_emits_human_decision", func(t *testing.T) {
		root := t.TempDir()
		g := &AcceptanceCheckGate{}
		findings, err := g.Check(context.Background(), AcceptanceInput{Root: root})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(findings) != 1 {
			t.Fatalf("expected exactly 1 finding, got %d: %+v", len(findings), findings)
		}
		f := findings[0]
		if f.Category != "environment" {
			t.Errorf("category = %q, want environment", f.Category)
		}
		if f.Severity != "INFO" {
			t.Errorf("severity = %q, want INFO", f.Severity)
		}
		if f.ActionClass != "HUMAN_DECISION" {
			t.Errorf("env-class ActionClass = %q, want HUMAN_DECISION (env constraint, not a code bug)", f.ActionClass)
		}
		if f.ActionClass == "AUTO_FIX" {
			t.Errorf("env-class finding regressed to AUTO_FIX — the revision loop cannot fix the absence of git by editing code")
		}
	})

	t.Run("empty_diff_still_emits_auto_fix", func(t *testing.T) {
		root := gitFixture(t)
		g := &AcceptanceCheckGate{}
		findings, err := g.Check(context.Background(), AcceptanceInput{Root: root})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(findings) != 1 {
			t.Fatalf("expected exactly 1 finding, got %+v", findings)
		}
		f := findings[0]
		if f.Category != "completion_evidence" {
			t.Errorf("category = %q, want completion_evidence", f.Category)
		}
		if f.ActionClass != "AUTO_FIX" {
			t.Errorf("empty-diff ActionClass = %q, want AUTO_FIX (real completion gap)", f.ActionClass)
		}
	})

	t.Run("ac_file_not_touched_still_emits_auto_fix", func(t *testing.T) {
		root := gitFixture(t)
		writeFile(t, filepath.Join(root, "unrelated.txt"), "hello\n")
		g := &AcceptanceCheckGate{}
		findings, err := g.Check(context.Background(), AcceptanceInput{
			Root:               root,
			AcceptanceCriteria: "Update `api/c2-openapi.yaml`",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(findings) != 1 {
			t.Fatalf("expected exactly 1 finding, got %+v", findings)
		}
		f := findings[0]
		if f.Category != "completion_evidence" {
			t.Errorf("category = %q, want completion_evidence", f.Category)
		}
		if f.ActionClass != "AUTO_FIX" {
			t.Errorf("ac-file-missing ActionClass = %q, want AUTO_FIX (real completion gap)", f.ActionClass)
		}
	})
}

func TestExtractACFilePaths(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"empty", "", nil},
		{"single inline", "Publish `api/c2-openapi.yaml` as canonical", []string{"api/c2-openapi.yaml"}},
		{"bare path", "Update path/to/file.go to do X", []string{"path/to/file.go"}},
		{"url filtered", "See https://example.com/x/y.html", nil},
		{"absolute filtered", "Edit /etc/hosts/ignored.go", nil},
		{"version-like dotted not a path", "Bump v1.12 release", nil},
		{"multiple", "Edit core/foo.go and plugins/bar/baz.go", []string{"core/foo.go", "plugins/bar/baz.go"}},
		{"traversal filtered", "Edit ../escape/file.go", nil},
		{"wildcard filtered", "Edit core/*/file.go", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractACFilePaths(tt.in)
			sort.Strings(got)
			want := append([]string(nil), tt.want...)
			sort.Strings(want)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("extractACFilePaths(%q) = %v, want %v", tt.in, got, want)
			}
		})
	}
}

// helpers

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}
