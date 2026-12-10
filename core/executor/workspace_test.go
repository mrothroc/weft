package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceModesAreDefined(t *testing.T) {
	if ModeTmpdir != "tmpdir" {
		t.Errorf("ModeTmpdir = %q, want %q", ModeTmpdir, "tmpdir")
	}
	if ModeWorktree != "worktree" {
		t.Errorf("ModeWorktree = %q, want %q", ModeWorktree, "worktree")
	}
	if ModeContainer != "container" {
		t.Errorf("ModeContainer = %q, want %q", ModeContainer, "container")
	}
}

func TestWorkspaceProvisionerTmpdir(t *testing.T) {
	t.Run("provision creates temp directory", func(t *testing.T) {
		p := NewTmpdirProvisioner()
		ctx := context.Background()

		ws, err := p.Provision(ctx, ProvisionOpts{
			Mode:   ModeTmpdir,
			TaskID: "test-task-1",
		})
		if err != nil {
			t.Fatalf("Provision() error = %v", err)
		}
		defer p.Cleanup(ctx, ws)

		if ws.Mode != ModeTmpdir {
			t.Errorf("ws.Mode = %q, want %q", ws.Mode, ModeTmpdir)
		}
		if ws.TaskID != "test-task-1" {
			t.Errorf("ws.TaskID = %q, want %q", ws.TaskID, "test-task-1")
		}
		if ws.RootDir == "" {
			t.Fatal("ws.RootDir is empty")
		}
		if ws.ID == "" {
			t.Fatal("ws.ID is empty")
		}

		// Verify directory exists
		info, err := os.Stat(ws.RootDir)
		if err != nil {
			t.Fatalf("RootDir does not exist: %v", err)
		}
		if !info.IsDir() {
			t.Error("RootDir is not a directory")
		}
	})

	t.Run("provision clones repo when RepoURL is provided", func(t *testing.T) {
		// Create a local bare repo to clone from
		bareRepo := t.TempDir()
		setupBareRepo(t, bareRepo)

		p := NewTmpdirProvisioner()
		ctx := context.Background()

		ws, err := p.Provision(ctx, ProvisionOpts{
			Mode:    ModeTmpdir,
			RepoURL: bareRepo,
			Branch:  "main",
			TaskID:  "test-task-clone",
		})
		if err != nil {
			t.Fatalf("Provision() error = %v", err)
		}
		defer p.Cleanup(ctx, ws)

		// Verify the cloned repo has a .git directory
		gitDir := filepath.Join(ws.RootDir, ".git")
		if _, err := os.Stat(gitDir); err != nil {
			t.Errorf(".git directory not found in cloned workspace: %v", err)
		}

		// Verify the test file from the bare repo is present
		testFile := filepath.Join(ws.RootDir, "README.md")
		if _, err := os.Stat(testFile); err != nil {
			t.Errorf("README.md not found in cloned workspace: %v", err)
		}
	})

	t.Run("provision clones repo without branch", func(t *testing.T) {
		bareRepo := t.TempDir()
		setupBareRepo(t, bareRepo)

		p := NewTmpdirProvisioner()
		ctx := context.Background()

		ws, err := p.Provision(ctx, ProvisionOpts{
			Mode:    ModeTmpdir,
			RepoURL: bareRepo,
			TaskID:  "test-task-no-branch",
		})
		if err != nil {
			t.Fatalf("Provision() error = %v", err)
		}
		defer p.Cleanup(ctx, ws)

		gitDir := filepath.Join(ws.RootDir, ".git")
		if _, err := os.Stat(gitDir); err != nil {
			t.Errorf(".git directory not found: %v", err)
		}
	})

	t.Run("git clone provisioner passes token via environment-backed askpass", func(t *testing.T) {
		fakeBinDir := t.TempDir()
		captureDir := t.TempDir()
		fakeGitPath := filepath.Join(fakeBinDir, "git")
		fakeGit := `#!/bin/sh
set -eu
printf '%s\n' "$GIT_TOKEN" > "$WEFT_TEST_CAPTURE_DIR/token_env"
printf '%s\n' "$GIT_ASKPASS" > "$WEFT_TEST_CAPTURE_DIR/askpass_path"
"$GIT_ASKPASS" > "$WEFT_TEST_CAPTURE_DIR/askpass_output"
cp "$GIT_ASKPASS" "$WEFT_TEST_CAPTURE_DIR/askpass_script"
eval "dest=\${$#}"
mkdir -p "$dest/.git"
printf 'fixture\n' > "$dest/README.md"
`
		if err := os.WriteFile(fakeGitPath, []byte(fakeGit), 0o755); err != nil {
			t.Fatalf("WriteFile(fake git) error = %v", err)
		}

		t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("GIT_TOKEN", "super-secret-token")
		t.Setenv("WEFT_TEST_CAPTURE_DIR", captureDir)

		p, err := NewProvisioner(ModeGitClone)
		if err != nil {
			t.Fatalf("NewProvisioner(ModeGitClone) error = %v", err)
		}

		ctx := context.Background()
		ws, err := p.Provision(ctx, ProvisionOpts{
			Mode:    ModeGitClone,
			RepoURL: filepath.Join(t.TempDir(), "private.git"),
			TaskID:  "test-task-git-token",
		})
		if err != nil {
			t.Fatalf("Provision() error = %v", err)
		}
		defer func() {
			if err := p.Cleanup(ctx, ws); err != nil {
				t.Fatalf("Cleanup() error = %v", err)
			}
		}()

		if _, err := os.Stat(filepath.Join(ws.RootDir, ".git")); err != nil {
			t.Fatalf(".git directory not found in cloned workspace: %v", err)
		}
		if _, err := os.Stat(filepath.Join(ws.RootDir, "README.md")); err != nil {
			t.Fatalf("README.md not found in cloned workspace: %v", err)
		}

		if got := string(mustReadFile(t, filepath.Join(captureDir, "token_env"))); got != "super-secret-token\n" {
			t.Fatalf("git env token = %q, want %q", got, "super-secret-token\n")
		}
		if got := string(mustReadFile(t, filepath.Join(captureDir, "askpass_output"))); got != "super-secret-token\n" {
			t.Fatalf("askpass output = %q, want %q", got, "super-secret-token\n")
		}

		askpassScript := string(mustReadFile(t, filepath.Join(captureDir, "askpass_script")))
		if strings.Contains(askpassScript, "super-secret-token") {
			t.Fatal("askpass script should not contain token data")
		}
		if !strings.Contains(askpassScript, "$GIT_TOKEN") {
			t.Fatalf("askpass script = %q, want reference to $GIT_TOKEN", askpassScript)
		}
	})

	t.Run("cleanup removes directory completely", func(t *testing.T) {
		p := NewTmpdirProvisioner()
		ctx := context.Background()

		ws, err := p.Provision(ctx, ProvisionOpts{
			Mode:   ModeTmpdir,
			TaskID: "test-task-cleanup",
		})
		if err != nil {
			t.Fatalf("Provision() error = %v", err)
		}

		rootDir := ws.RootDir

		// Create a file inside to make sure nested content is removed
		nested := filepath.Join(rootDir, "subdir")
		if err := os.MkdirAll(nested, 0o755); err != nil {
			t.Fatalf("MkdirAll() error = %v", err)
		}
		if err := os.WriteFile(filepath.Join(nested, "file.txt"), []byte("data"), 0o644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}

		// Cleanup
		if err := p.Cleanup(ctx, ws); err != nil {
			t.Fatalf("Cleanup() error = %v", err)
		}

		// Verify directory is gone
		if _, err := os.Stat(rootDir); !os.IsNotExist(err) {
			t.Errorf("RootDir still exists after cleanup: err = %v", err)
		}
	})

	t.Run("cleanup is idempotent", func(t *testing.T) {
		p := NewTmpdirProvisioner()
		ctx := context.Background()

		ws, err := p.Provision(ctx, ProvisionOpts{
			Mode:   ModeTmpdir,
			TaskID: "test-task-idempotent",
		})
		if err != nil {
			t.Fatalf("Provision() error = %v", err)
		}

		if err := p.Cleanup(ctx, ws); err != nil {
			t.Fatalf("first Cleanup() error = %v", err)
		}
		// Second cleanup should not error
		if err := p.Cleanup(ctx, ws); err != nil {
			t.Fatalf("second Cleanup() error = %v", err)
		}
	})

	t.Run("provision with cancelled context returns error", func(t *testing.T) {
		p := NewTmpdirProvisioner()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		bareRepo := t.TempDir()
		setupBareRepo(t, bareRepo)

		_, err := p.Provision(ctx, ProvisionOpts{
			Mode:    ModeTmpdir,
			RepoURL: bareRepo,
			TaskID:  "test-task-cancelled",
		})
		if err == nil {
			t.Fatal("expected error from cancelled context, got nil")
		}
	})

	t.Run("implements Provisioner interface", func(t *testing.T) {
		var _ = NewTmpdirProvisioner()
	})
}

func TestNewProvisioner(t *testing.T) {
	t.Run("tmpdir mode", func(t *testing.T) {
		p, err := NewProvisioner(ModeTmpdir)
		if err != nil {
			t.Fatalf("NewProvisioner(ModeTmpdir) error = %v", err)
		}
		if p == nil {
			t.Fatal("expected non-nil provisioner")
		}
	})

	t.Run("worktree mode", func(t *testing.T) {
		p, err := NewProvisioner(ModeWorktree)
		if err != nil {
			t.Fatalf("NewProvisioner(ModeWorktree) error = %v", err)
		}
		if p == nil {
			t.Fatal("expected non-nil provisioner")
		}
	})

	t.Run("container mode", func(t *testing.T) {
		p, err := NewProvisioner(ModeContainer)
		if err != nil {
			t.Fatalf("NewProvisioner(ModeContainer) error = %v", err)
		}
		if p == nil {
			t.Fatal("expected non-nil provisioner")
		}
	})

	t.Run("unknown mode returns error", func(t *testing.T) {
		_, err := NewProvisioner("quantum")
		if err == nil {
			t.Fatal("expected error for unknown mode, got nil")
		}
	})
}

// setupBareRepo creates a bare git repo with one commit for clone tests.
func setupBareRepo(t *testing.T, dir string) {
	t.Helper()

	// Create a temporary working repo, commit, then clone --bare
	workDir := t.TempDir()
	cmds := []struct {
		dir  string
		args []string
	}{
		{workDir, []string{"git", "init", "-b", "main"}},
		{workDir, []string{"git", "config", "user.email", "test@test.com"}},
		{workDir, []string{"git", "config", "user.name", "Test"}},
	}
	for _, c := range cmds {
		run(t, c.dir, c.args...)
	}

	// Create a file and commit
	readme := filepath.Join(workDir, "README.md")
	if err := os.WriteFile(readme, []byte("# Test Repo\n"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	run(t, workDir, "git", "add", "README.md")
	run(t, workDir, "git", "commit", "-m", "initial commit")

	// Clone as bare into the target dir (which already exists from TempDir)
	// We need to clone into a subdirectory and then move contents
	cloneTarget := dir + ".bare"
	run(t, workDir, "git", "clone", "--bare", workDir, cloneTarget)

	// Move bare repo contents into dir
	entries, err := os.ReadDir(cloneTarget)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	for _, e := range entries {
		src := filepath.Join(cloneTarget, e.Name())
		dst := filepath.Join(dir, e.Name())
		if err := os.Rename(src, dst); err != nil {
			t.Fatalf("Rename(%s, %s) error = %v", src, dst, err)
		}
	}
	os.RemoveAll(cloneTarget)
}

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := runCmd(dir, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("command %v failed: %v\n%s", args, err, out)
	}
}

func runCmd(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	return cmd
}

func TestCopyDir(t *testing.T) {
	src := t.TempDir()

	// Create a directory tree: src/a/b.txt, src/c.txt, src/empty/
	os.MkdirAll(filepath.Join(src, "a"), 0o755)
	os.WriteFile(filepath.Join(src, "a", "b.txt"), []byte("nested"), 0o644)
	os.WriteFile(filepath.Join(src, "c.txt"), []byte("root-level"), 0o644)
	os.MkdirAll(filepath.Join(src, "empty"), 0o755)

	dst := filepath.Join(t.TempDir(), "dest")
	if err := copyDir(src, dst); err != nil {
		t.Fatalf("copyDir: %v", err)
	}

	// Verify files copied correctly.
	got, err := os.ReadFile(filepath.Join(dst, "a", "b.txt"))
	if err != nil {
		t.Fatalf("read nested file: %v", err)
	}
	if string(got) != "nested" {
		t.Errorf("nested file content = %q, want %q", got, "nested")
	}

	got, err = os.ReadFile(filepath.Join(dst, "c.txt"))
	if err != nil {
		t.Fatalf("read root file: %v", err)
	}
	if string(got) != "root-level" {
		t.Errorf("root file content = %q, want %q", got, "root-level")
	}

	// Verify empty dir was created.
	info, err := os.Stat(filepath.Join(dst, "empty"))
	if err != nil {
		t.Fatalf("stat empty dir: %v", err)
	}
	if !info.IsDir() {
		t.Error("empty should be a directory")
	}

	// Verify executable permissions are preserved.
	execPath := filepath.Join(src, "run.sh")
	os.WriteFile(execPath, []byte("#!/bin/sh\n"), 0o755)
	dst2 := filepath.Join(t.TempDir(), "dest2")
	if err := copyDir(src, dst2); err != nil {
		t.Fatalf("copyDir (permissions): %v", err)
	}
	info, err = os.Stat(filepath.Join(dst2, "run.sh"))
	if err != nil {
		t.Fatalf("stat executable: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("executable permission lost: mode=%v", info.Mode())
	}
}

// TestApplyPatch verifies that ApplyPatch applies a git diff to a workspace.
func TestApplyPatch(t *testing.T) {
	// Skip if git is not available.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	t.Run("valid_patch", func(t *testing.T) {
		ctx := context.Background()

		// Create a git repo with an initial commit.
		dir := t.TempDir()
		mustRun(t, dir, "git", "init")
		mustRun(t, dir, "git", "config", "user.email", "test@test.com")
		mustRun(t, dir, "git", "config", "user.name", "test")

		// Create a file and commit it.
		if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustRun(t, dir, "git", "add", "hello.txt")
		mustRun(t, dir, "git", "commit", "-m", "initial")

		// Make a change and generate a patch.
		if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello world\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, "git", "diff")
		cmd.Dir = dir
		patchBytes, err := cmd.Output()
		if err != nil {
			t.Fatalf("git diff: %v", err)
		}

		// Reset the change.
		mustRun(t, dir, "git", "checkout", "--", "hello.txt")

		// Write patch to a temp file.
		patchFile := filepath.Join(t.TempDir(), "test.diff")
		if err := os.WriteFile(patchFile, patchBytes, 0o644); err != nil {
			t.Fatal(err)
		}

		// Apply the patch.
		ws := &Workspace{ID: "test-ws", RootDir: dir, TaskID: "task-1"}
		if err := ApplyPatch(ctx, ws, patchFile); err != nil {
			t.Fatalf("ApplyPatch: %v", err)
		}

		// Verify the file was modified.
		content, err := os.ReadFile(filepath.Join(dir, "hello.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if string(content) != "hello world\n" {
			t.Errorf("file content after patch: got %q, want %q", string(content), "hello world\n")
		}
	})

	t.Run("invalid_patch", func(t *testing.T) {
		ctx := context.Background()

		// Create a git repo.
		dir := t.TempDir()
		mustRun(t, dir, "git", "init")
		mustRun(t, dir, "git", "config", "user.email", "test@test.com")
		mustRun(t, dir, "git", "config", "user.name", "test")
		if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("content\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustRun(t, dir, "git", "add", "file.txt")
		mustRun(t, dir, "git", "commit", "-m", "initial")

		// Write garbage patch.
		patchFile := filepath.Join(t.TempDir(), "bad.diff")
		if err := os.WriteFile(patchFile, []byte("this is not a valid patch"), 0o644); err != nil {
			t.Fatal(err)
		}

		ws := &Workspace{ID: "test-ws", RootDir: dir, TaskID: "task-1"}
		err := ApplyPatch(ctx, ws, patchFile)
		if err == nil {
			t.Fatal("expected error for invalid patch")
		}
	})

	t.Run("non_git_directory", func(t *testing.T) {
		ctx := context.Background()
		dir := t.TempDir()

		ws := &Workspace{ID: "test-ws", RootDir: dir, TaskID: "task-1"}
		patchFile := filepath.Join(t.TempDir(), "dummy.diff")
		if err := os.WriteFile(patchFile, []byte("diff"), 0o644); err != nil {
			t.Fatal(err)
		}

		err := ApplyPatch(ctx, ws, patchFile)
		if err == nil {
			t.Fatal("expected error for non-git directory")
		}
	})

	t.Run("nil_workspace", func(t *testing.T) {
		err := ApplyPatch(context.Background(), nil, "/tmp/patch.diff")
		if err == nil {
			t.Fatal("expected error for nil workspace")
		}
	})

	t.Run("empty_patch_path", func(t *testing.T) {
		ws := &Workspace{ID: "test-ws", RootDir: "/tmp", TaskID: "task-1"}
		err := ApplyPatch(context.Background(), ws, "")
		if err == nil {
			t.Fatal("expected error for empty patch path")
		}
	})
}

func TestRedactToken(t *testing.T) {
	t.Run("redacts token containing at sign", func(t *testing.T) {
		input := "fatal: could not read from https://x-access-token:ghp_abc@def@github.com/owner/repo.git"
		got := redactToken(input)
		want := "fatal: could not read from https://x-access-token:***@github.com/owner/repo.git"
		if got != want {
			t.Fatalf("redactToken() = %q, want %q", got, want)
		}
	})

	t.Run("redacts standard token", func(t *testing.T) {
		input := "https://x-access-token:plain-token@example.com/org/repo.git"
		got := redactToken(input)
		want := "https://x-access-token:***@example.com/org/repo.git"
		if got != want {
			t.Fatalf("redactToken() = %q, want %q", got, want)
		}
	})

	t.Run("redacts multiple tokens in one string", func(t *testing.T) {
		input := "first=https://x-access-token:abc123@github.com/org/repo.git second=https://x-access-token:tok@en@example.com/team/repo.git"
		got := redactToken(input)
		want := "first=https://x-access-token:***@github.com/org/repo.git second=https://x-access-token:***@example.com/team/repo.git"
		if got != want {
			t.Fatalf("redactToken() = %q, want %q", got, want)
		}
	})
}

func TestWriteAskpassScript(t *testing.T) {
	t.Run("script does not contain token on disk", func(t *testing.T) {
		scriptPath, cleanup, err := writeAskpassScript()
		if err != nil {
			t.Fatalf("writeAskpassScript() error = %v", err)
		}
		defer cleanup()

		content, err := os.ReadFile(scriptPath)
		if err != nil {
			t.Fatalf("ReadFile() error = %v", err)
		}
		if strings.Contains(string(content), "super-secret-token") {
			t.Fatal("askpass script should not contain token data")
		}
		if !strings.Contains(string(content), "$GIT_TOKEN") {
			t.Fatalf("askpass script = %q, want reference to $GIT_TOKEN", string(content))
		}
	})

	t.Run("script reads token from environment", func(t *testing.T) {
		scriptPath, cleanup, err := writeAskpassScript()
		if err != nil {
			t.Fatalf("writeAskpassScript() error = %v", err)
		}
		defer cleanup()

		cmd := exec.Command(scriptPath)
		cmd.Env = append(os.Environ(), "GIT_TOKEN=super-secret-token")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("askpass script failed: %v\n%s", err, out)
		}
		if got := string(out); got != "super-secret-token\n" {
			t.Fatalf("askpass output = %q, want %q", got, "super-secret-token\n")
		}
	})
}

func mustRun(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v failed: %v\n%s", name, args, err, out)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", path, err)
	}
	return data
}
