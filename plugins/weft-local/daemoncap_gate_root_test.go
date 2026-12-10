package weftlocal_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGateRootAdmission(t *testing.T) {
	parent := t.TempDir()
	project := filepath.Join(parent, "project")
	child := filepath.Join(project, "child")
	sibling := filepath.Join(parent, "project-other")
	external := t.TempDir()
	for _, dir := range []string{child, sibling} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(project, "file")
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	inward, outward := filepath.Join(project, "in"), filepath.Join(project, "out")
	if err := os.Symlink(child, inward); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, outward); err != nil {
		t.Fatal(err)
	}
	roots := newCodeReviewPlugin(t, project, nil).DaemonCapabilities()
	for _, tc := range []struct {
		name, path string
		allowed    bool
	}{
		{"project", project, true}, {"descendant", child, true}, {"inward-link", inward, true},
		{"outward-link", outward, false}, {"prefix-sibling", sibling, false}, {"traversal", project + "/../project-other", false},
		{"ephemeral", external, false}, {"blank", "", false}, {"relative", "child", false},
		{"missing", filepath.Join(project, "missing"), false}, {"file", file, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := roots.ResolveGateRoot(tc.path)
			if !tc.allowed {
				if err == nil {
					t.Fatalf("accepted root %q as %q", tc.path, got)
				}
				return
			}
			want, errResolve := filepath.EvalSymlinks(tc.path)
			if errResolve != nil {
				t.Fatal(errResolve)
			}
			if err != nil || got != want {
				t.Fatalf("root=%q err=%v want=%q", got, err, want)
			}
		})
	}
	_, err := roots.ResolveGateRoot(external)
	if err == nil || !strings.Contains(err.Error(), "review_roots") || !strings.Contains(err.Error(), "not attested") {
		t.Fatalf("missing ephemeral remediation: %v", err)
	}
	allowed := newCodeReviewPlugin(t, project, []string{external}).DaemonCapabilities()
	if _, err := allowed.ResolveGateRoot(external); err != nil {
		t.Fatalf("configured external root refused: %v", err)
	}
}

func TestGateRootLinkedWorktree(t *testing.T) {
	project := initGitRepo(t, t.TempDir())
	worktree := addWorktree(t, project, filepath.Join(t.TempDir(), "linked"))
	unrelated := initGitRepo(t, t.TempDir())
	roots := newCodeReviewPlugin(t, project, nil).DaemonCapabilities()
	if _, err := roots.ResolveGateRoot(worktree); err != nil {
		t.Fatalf("linked worktree refused: %v", err)
	}
	if _, err := roots.ResolveGateRoot(unrelated); err == nil {
		t.Fatal("unrelated repository admitted")
	}
}
