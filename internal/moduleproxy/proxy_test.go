package moduleproxy

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProspectiveArchiveChecksums(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, "core"), 0700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		"LICENSE":     "fixture license\n",
		"core/go.mod": "module wefthq.dev/weft/core\n\ngo 1.24.0\n",
		"core/api.go": "package core\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "--force", "LICENSE", "core"}} {
		if _, err := git(repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	revision, err := git(repo, "write-tree")
	if err != nil {
		t.Fatal(err)
	}
	proxy := t.TempDir()
	const version = "v0.1.0"
	if err := Pack(repo, strings.TrimSpace(string(revision)), "core", version, proxy, time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cmd := exec.Command("go", "mod", "download", "-json", rootModule+"/core@"+version)
	cmd.Dir = home
	cmd.Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home, "GOENV=off", "GOFLAGS=-modcacherw", "GOWORK=off",
		"GOPATH="+filepath.Join(home, "gopath"), "GOMODCACHE="+filepath.Join(home, "mod"),
		"GOPROXY="+fileProxyURL(proxy), "GONOPROXY=none", "GONOSUMDB="+rootModule+"/core")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("download prospective module: %v\n%s", err, out)
	}
	var download struct{ Sum, GoModSum string }
	if err := json.Unmarshal(out, &download); err != nil {
		t.Fatal(err)
	}
	path := rootModule + "/core"
	sums := []byte(path + " " + version + " " + download.Sum + "\n" +
		path + " " + version + "/go.mod " + download.GoModSum + "\n")
	base := filepath.Join(proxy, path, "@v", version)
	if err := verifySums(base, path, version, sums); err != nil {
		t.Fatal(err)
	}
	// An inherited license is part of the archive but leaves go.mod unchanged.
	if err := os.WriteFile(filepath.Join(repo, "LICENSE"), []byte("new license\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := git(repo, "add", "LICENSE"); err != nil {
		t.Fatal(err)
	}
	revision, err = git(repo, "write-tree")
	if err != nil {
		t.Fatal(err)
	}
	if err := Pack(repo, strings.TrimSpace(string(revision)), "core", version, proxy, time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := verifySums(base, path, version, sums); !errors.Is(err, ErrCheckout) {
		t.Fatalf("expected archive checksum refusal, got %v", err)
	}
}

func TestLinkedWorktreePublicationProxy(t *testing.T) {
	parent := t.TempDir()
	repo := filepath.Join(parent, "main")
	linked := filepath.Join(parent, "linked")
	home := filepath.Join(parent, "home")
	for _, dir := range []string{filepath.Join(repo, "core"), filepath.Join(repo, "sdlc-contract"), home} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("GOMODCACHE", filepath.Join(home, "modules"))
	t.Setenv("GOENV", "off")
	t.Setenv("WEFT_CHECK_PUBLISHED_MODULES", "0")
	t.Cleanup(func() {
		for _, cache := range []string{"modules", "refreshed"} {
			cmd := exec.Command("go", "clean", "-modcache")
			cmd.Dir = home
			cmd.Env = append(os.Environ(), "HOME="+home, "GOENV=off", "GOFLAGS=", "GOWORK=off",
				"GOMODCACHE="+filepath.Join(home, cache))
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("clean test module cache: %v\n%s", err, output)
			}
		}
	})
	for path, content := range map[string]string{
		"LICENSE":              "fixture license\n",
		"go.mod":               "module wefthq.dev/weft\n\ngo 1.24.0\n\nrequire (\n wefthq.dev/weft/core v0.1.0\n wefthq.dev/weft/sdlc-contract v0.1.0\n)\n",
		"go.sum":               "",
		"core/go.mod":          "module wefthq.dev/weft/core\n\ngo 1.24.0\n",
		"core/api.go":          "package core\nconst Value = 1\n",
		"sdlc-contract/go.mod": "module wefthq.dev/weft/sdlc-contract\n\ngo 1.24.0\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "--template="},
		{"add", "--force", "."},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
			"-c", "commit.gpgSign=false", "commit", "-qm", "fixture"},
		{"worktree", "add", "-q", "--detach", linked, "HEAD"},
	} {
		if _, err := git(repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(filepath.Join(linked, ".git"))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("expected linked worktree Git file, got %v, %v", info, err)
	}
	// refresh-sums reads origin's tags; point it at a reachable bare remote.
	remote := filepath.Join(parent, "origin.git")
	if err := os.MkdirAll(remote, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := git(remote, "init", "--bare", "-q"); err != nil {
		t.Fatal(err)
	}
	if _, err := git(repo, "remote", "add", "origin", remote); err != nil {
		t.Fatal(err)
	}
	if err := RefreshSums(linked); err != nil {
		t.Fatal(err)
	}
	if err := Prefetch(linked); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(linked, "core", "api.go")
	if err := os.WriteFile(path, []byte("package core\nconst Value = 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Prefetch(linked); !errors.Is(err, ErrCheckout) || !strings.Contains(err.Error(), refreshTarget) {
		t.Fatalf("expected actionable unstaged-input refusal, got %v", err)
	}
	if _, err := git(linked, "add", "core/api.go"); err != nil {
		t.Fatal(err)
	}
	if err := Prefetch(linked); !errors.Is(err, ErrCheckout) || !strings.Contains(err.Error(), refreshTarget) {
		t.Fatalf("expected actionable checksum refusal, got %v", err)
	}
	if err := RefreshSums(linked); err != nil {
		t.Fatal(err)
	}
	// The Make/hook cache selector routes refreshed sums to a fresh cache.
	t.Setenv("GOMODCACHE", filepath.Join(home, "refreshed"))
	if err := Prefetch(linked); err != nil {
		t.Fatal(err)
	}
}
