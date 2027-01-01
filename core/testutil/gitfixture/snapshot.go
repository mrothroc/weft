package gitfixture

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// CaptureManagedGit records independent facts before the disposable tree is gone.
const CaptureManagedGit = "git rev-parse --path-format=absolute --git-dir --git-common-dir --show-toplevel --symbolic-full-name HEAD"

type ManagedSnapshot struct{ GitDir, CommonDir, Workspace, Branch string }

func ReadManagedSnapshot(t *testing.T, source, path string) ManagedSnapshot {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	common := Run(t, source, "rev-parse", "--path-format=absolute", "--git-common-dir")
	common, err = filepath.EvalSymlinks(common)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := parseManagedSnapshot(source, common, string(data))
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// ReadPrivateManagedSnapshot derives the expected clone from the independently
// captured working directory. The checkout and clone are gone after settlement.
func ReadPrivateManagedSnapshot(t *testing.T, source, path string) ManagedSnapshot {
	t.Helper()
	cwd, err := os.ReadFile(strings.TrimSuffix(path, ".git") + ".cwd")
	if err != nil {
		t.Fatal(err)
	}
	tree := strings.TrimSuffix(string(cwd), "\n")
	common := filepath.Join(filepath.Dir(tree), "execution.git")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := parseManagedSnapshot(source, common, string(data))
	if err != nil || snapshot.Workspace != tree || filepath.Base(tree) != "tree" || snapshot.GitDir != filepath.Join(common, "worktrees", "tree") {
		t.Fatalf("invalid private Git snapshot for %q: %+v (%v)", tree, snapshot, err)
	}
	Run(t, source, "show-ref", "--verify", snapshot.Branch)
	return snapshot
}

func parseManagedSnapshot(source, common, data string) (ManagedSnapshot, error) {
	fields := strings.Split(strings.TrimSuffix(data, "\n"), "\n")
	if len(fields) != 4 {
		return ManagedSnapshot{}, errors.New("managed Git snapshot must contain four fields")
	}
	s := ManagedSnapshot{GitDir: fields[0], CommonDir: fields[1], Workspace: fields[2], Branch: fields[3]}
	leaseID, ok := strings.CutPrefix(s.Branch, "refs/heads/weft/lease/")
	if s.CommonDir != common || filepath.Dir(s.GitDir) != filepath.Join(common, "worktrees") || !ok || leaseID == "" || strings.Contains(leaseID, "/") || leaseID != filepath.Base(filepath.Dir(s.Workspace)) || s.Workspace == source {
		return ManagedSnapshot{}, errors.New("unexpected fixture managed Git identity")
	}
	return s, nil
}

// LeaseWriteDirectories names bounded Git children independently of any adapter
// or config syntax. Callers serialize these facts into their expected argv.
func (s ManagedSnapshot) LeaseWriteDirectories() []string {
	return []string{s.GitDir, filepath.Join(s.CommonDir, "objects"), filepath.Join(s.CommonDir, "refs", "heads", "weft", "lease"), filepath.Join(s.CommonDir, "logs", "refs", "heads", "weft", "lease")}
}
