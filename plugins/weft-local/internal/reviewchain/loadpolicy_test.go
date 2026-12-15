package reviewchain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitRepo(t *testing.T, files map[string]string) (root, head string) {
	t.Helper()
	root = t.TempDir()
	git(t, root, "init", "-q", "-b", "main")
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, root, "add", "-A")
	git(t, root, "commit", "-qm", "init")
	return root, git(t, root, "rev-parse", "HEAD")
}

func git(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestLoadPolicyConfirmedAbsenceUsesDefault(t *testing.T) {
	root, head := gitRepo(t, map[string]string{"README.md": "hello\n"})
	p, err := LoadPolicy(context.Background(), root, head)
	if err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}
	checkDefaultPolicy(t, p)
}

func TestLoadPolicyRefusesDeclaredStaticOnly(t *testing.T) {
	checkMissingJudge(t, `version: 1
reviewers:
  - {id: static, kind: static}
  - {id: attest, kind: attest}
required: [static]
`)
}

func TestLoadPolicyRefusesDeclaredDefaultEquivalent(t *testing.T) {
	// Commit the exact canonical JSON as a YAML document.
	const doc = `{"version":1,"reviewers":[{"id":"static","kind":"static"},{"id":"attest","kind":"attest"}],"required":["static"]}`
	checkMissingJudge(t, doc)

	// A parsed policy must also keep the file rule when revalidated for hashing.
	declared, err := ParsePolicy([]byte(strings.Replace(doc, `["static"]`, `["static","attest"]`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	declared.Required = []string{"static"}
	if _, err := declared.Digest(); err == nil || !strings.Contains(err.Error(), "required must include at least one judge") {
		t.Fatalf("digest accepted the default shape from a file or used the wrong rule: %v", err)
	}
}

func checkMissingJudge(t *testing.T, doc string) {
	t.Helper()
	root, head := gitRepo(t, map[string]string{PolicyPath: doc})
	if _, err := LoadPolicy(t.Context(), root, head); err == nil || !strings.Contains(err.Error(), "required must include at least one judge") {
		t.Fatalf("want missing judge refusal, got %v", err)
	}
}

func TestLoadPolicyParsesCommittedBlob(t *testing.T) {
	root, head := gitRepo(t, map[string]string{PolicyPath: walkthroughPolicy(t)})
	p, err := LoadPolicy(context.Background(), root, head)
	if err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}
	if len(p.Reviewers) != 2 || p.Reviewers[1].ID != "codex" {
		t.Fatalf("policy = %+v", p)
	}
}

func TestLoadPolicyRejections(t *testing.T) {
	t.Run("untracked shadow", func(t *testing.T) {
		root, head := gitRepo(t, map[string]string{"README.md": "hello\n"})
		if err := os.WriteFile(filepath.Join(root, PolicyPath), []byte(walkthroughPolicy(t)), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPolicy(context.Background(), root, head); err == nil {
			t.Fatal("untracked shadow accepted")
		}
	})
	t.Run("read error", func(t *testing.T) {
		root, _ := gitRepo(t, map[string]string{PolicyPath: walkthroughPolicy(t)})
		if _, err := LoadPolicy(context.Background(), root, strings.Repeat("f", 40)); err == nil {
			t.Fatal("unknown head accepted")
		}
	})
	t.Run("non-regular blob", func(t *testing.T) {
		root := t.TempDir()
		git(t, root, "init", "-q", "-b", "main")
		if err := os.WriteFile(filepath.Join(root, "policy-real.yaml"), []byte(walkthroughPolicy(t)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("policy-real.yaml", filepath.Join(root, PolicyPath)); err != nil {
			t.Fatal(err)
		}
		git(t, root, "add", "-A")
		git(t, root, "commit", "-qm", "init")
		head := git(t, root, "rev-parse", "HEAD")
		if _, err := LoadPolicy(context.Background(), root, head); err == nil {
			t.Fatal("symlink policy blob accepted")
		}
	})
	t.Run("invalid blob", func(t *testing.T) {
		root, head := gitRepo(t, map[string]string{PolicyPath: "version: 2\nreviewers: []\n"})
		if _, err := LoadPolicy(context.Background(), root, head); err == nil {
			t.Fatal("invalid committed policy accepted")
		}
	})
	t.Run("checkout differs", func(t *testing.T) {
		root, head := gitRepo(t, map[string]string{PolicyPath: walkthroughPolicy(t)})
		if err := os.WriteFile(filepath.Join(root, PolicyPath), []byte("version: 1\nreviewers: []\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPolicy(context.Background(), root, head); err == nil {
			t.Fatal("modified checkout accepted")
		}
	})
	t.Run("checkout missing", func(t *testing.T) {
		root, head := gitRepo(t, map[string]string{PolicyPath: walkthroughPolicy(t)})
		if err := os.Remove(filepath.Join(root, PolicyPath)); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPolicy(context.Background(), root, head); err == nil {
			t.Fatal("deleted checkout accepted")
		}
	})
	t.Run("relative root", func(t *testing.T) {
		root, head := gitRepo(t, map[string]string{PolicyPath: walkthroughPolicy(t)})
		if _, err := LoadPolicy(context.Background(), "relative", head); err == nil {
			t.Fatal("relative root accepted")
		}
		_ = root
	})
}
