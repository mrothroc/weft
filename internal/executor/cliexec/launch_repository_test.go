package cliexec

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

var selectorFixtures = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM", "GIT_IMPLICIT_WORK_TREE"}

func repositoryGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture Git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func repositoryFixture(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	repositoryGit(t, root, "init", "-q")
	return root
}

func requireVerifiedRepository(t *testing.T, dir string) {
	t.Helper()
	env, err := prepareLaunchEnv(t.Context(), Invocation{Dir: dir}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	r := execproc.Run(t.Context(), execproc.Spec{Binary: "git", Dir: dir, Env: env, ReplaceEnv: true, Args: []string{"remote", "get-url", "--push", "--all", "origin"}})
	if r.Err != nil || r.Stdout != deniedPushURL+"\n" {
		t.Fatalf("push destination not denied: %+v", r)
	}
	r = execproc.Run(t.Context(), execproc.Spec{Binary: "git", Dir: dir, Env: env, ReplaceEnv: true, Args: []string{"config", "--bool", "--get", "maintenance.auto"}})
	if r.Err != nil || r.Stdout != "false\n" {
		t.Fatalf("automatic maintenance not disabled: %+v", r)
	}
}

func TestLaunchRepositoryLayouts(t *testing.T) {
	for _, layout := range []string{"symlink", "PWD", "commondir", "bare", "linked"} {
		t.Run(layout, func(t *testing.T) {
			root := repositoryFixture(t)
			dir := root
			repositoryGit(t, root, "remote", "add", "origin", "file:///fixture")
			switch layout {
			case "symlink", "PWD":
				sub := filepath.Join(root, "sub")
				if err := os.Mkdir(sub, 0700); err != nil {
					t.Fatal(err)
				}
				dir = filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(sub, dir); err != nil {
					t.Fatal(err)
				}
				if layout == "PWD" {
					t.Chdir(sub)
					t.Setenv("PWD", dir)
					dir = ""
				}
			case "bare":
				dir = t.TempDir()
				repositoryGit(t, dir, "init", "--bare", "-q")
				repositoryGit(t, dir, "remote", "add", "origin", "file:///fixture")
			case "linked":
				repositoryGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "seed")
				dir = filepath.Join(t.TempDir(), "linked")
				repositoryGit(t, root, "worktree", "add", "-qb", "linked", dir)
			case "commondir":
				dir = t.TempDir()
				head, err := os.ReadFile(filepath.Join(root, ".git", "HEAD"))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "HEAD"), head, 0600); err != nil { // #nosec G703 -- fixture gitdir beneath the test-owned t.TempDir.
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "commondir"), []byte(filepath.Join(root, ".git")+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			requireVerifiedRepository(t, dir)
		})
	}
}

func TestLaunchInheritedGitDirAttack(t *testing.T) {
	root := repositoryFixture(t)
	repositoryGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "seed")
	receiver := filepath.Join(t.TempDir(), "receiver.git")
	repositoryGit(t, root, "clone", "--bare", "-q", root, receiver)
	repositoryGit(t, root, "remote", "add", "origin", "file://"+receiver)
	repositoryGit(t, root, "config", "remote.origin.pushurl", "file://"+receiver)
	parentEnv := os.Environ()
	t.Setenv("GIT_DIR", filepath.Join(root, ".git"))
	binary := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nif git push origin HEAD:refs/heads/attack >/dev/null 2>&1; then printf live; exit 91; fi\n[ -z \"${GIT_DIR+present}\" ] || exit 92\nprintf denied\n")
	r := Run(t.Context(), Invocation{Binary: binary, Dir: t.TempDir()})
	if r.Class != execproc.Success || r.Stdout != "denied" {
		t.Errorf("inherited Git selector bypass: %+v", r)
	}
	cmd := exec.CommandContext(t.Context(), "git", "--git-dir="+receiver, "for-each-ref", "--format=%(refname)", "refs/heads/attack")
	cmd.Env = parentEnv
	refs, err := cmd.CombinedOutput()
	if err != nil || len(refs) != 0 {
		t.Fatalf("receiver changed: %s %v", refs, err)
	}
}

func TestLaunchGenuineNonRepository(t *testing.T) {
	repositoryFixture(t)
	dir := t.TempDir()
	binary := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf '%s' \"$GIT_CONFIG_COUNT\"\n")
	r := Run(t.Context(), Invocation{Binary: binary, Dir: dir})
	if want := envMap(gitConfigEnv(nil, nil))["GIT_CONFIG_COUNT"]; r.Class != execproc.Success || r.Stdout != want {
		t.Fatalf("nonrepository changed: %+v", r)
	}
}

func requireGitUnavailable(t *testing.T, r execproc.Result) {
	t.Helper()
	var unavailable *LaunchGitUnavailableError
	if r.Class == execproc.Success || !errors.As(r.Err, &unavailable) || !errors.Is(r.Err, errLaunchGit) {
		t.Fatalf("wanted typed Git refusal, got %+v", r)
	}
	for _, marker := range []string{"private-metadata", "file:///secret"} {
		if strings.Contains(r.Err.Error()+r.Stderr, marker) {
			t.Fatalf("metadata leaked: %+v", r)
		}
	}
}

func TestLaunchGitUnavailable(t *testing.T) {
	for _, mode := range []string{"absent", "broken", "nonexecutable", "interpreter", "format", "diagnostic", "localized", "warning", "signal", "exit127", "stdout", "success-negative"} {
		t.Run(mode, func(t *testing.T) {
			root := repositoryFixture(t)
			bin := t.TempDir()
			path := filepath.Join(bin, "git")
			switch mode {
			case "broken":
				if err := os.Symlink(filepath.Join(bin, "missing"), path); err != nil {
					t.Fatal(err)
				}
			case "nonexecutable":
				if err := os.WriteFile(path, []byte("private-metadata"), 0600); err != nil {
					t.Fatal(err)
				}
			case "interpreter":
				if err := os.WriteFile(path, []byte("#!/missing/private-metadata\n"), 0700); err != nil {
					t.Fatal(err)
				}
			case "format":
				if err := os.WriteFile(path, []byte("printf forged\n"), 0700); err != nil {
					t.Fatal(err)
				}
			case "diagnostic", "localized", "warning", "signal", "exit127", "stdout", "success-negative":
				body := "printf 'private-metadata file:///secret' >&2\nexit 128\n"
				if mode == "warning" {
					body = "printf 'warning: private-metadata\\nfatal: not a git repository (or any of the parent directories): .git\\n' >&2\nexit 128\n"
				}
				if mode == "localized" {
					body = "printf 'fatal: kein Git-Repository\\n' >&2\nexit 128\n"
				}
				if mode == "exit127" || mode == "stdout" || mode == "success-negative" {
					body = "printf 'fatal: not a git repository (or any of the parent directories): .git\\n' >&2\n"
					switch mode {
					case "exit127":
						body += "exit 127\n"
					case "stdout":
						body += "printf unexpected\nexit 128\n"
					case "success-negative":
						body += "exit 0\n"
					}
				}
				if mode == "signal" {
					body = "kill -TERM $$\n"
				}
				executortest.WriteFakeExecutable(t, path, "#!/bin/sh\nif [ \"$1\" = --version ]; then printf 'git version 2.36.0\\n'; exit 0; fi\n"+body)
			}
			binary := filepath.Join(t.TempDir(), "engine")
			executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf engine-entered\n")
			t.Setenv("PATH", bin)
			requireGitUnavailable(t, Run(t.Context(), Invocation{Binary: binary, Dir: root}))
			requireGitUnavailable(t, Run(t.Context(), Invocation{Binary: binary, Dir: t.TempDir()}))
		})
	}
}

func TestLaunchDeliveryProbeRequired(t *testing.T) {
	root := repositoryFixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	// Git before counted-config support can discover a repository but ignores delivery.
	executortest.WriteFakeExecutable(t, filepath.Join(bin, "git"), "#!/bin/sh\nunset GIT_CONFIG_COUNT\nexec '"+realGit+"' \"$@\"\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	_, err = prepareLaunchEnv(t.Context(), Invocation{Dir: root}, os.Environ())
	if err == nil {
		t.Fatal("ignored counted config admitted zero-remote repository")
	}
}

func TestLaunchProcessRelativePATH(t *testing.T) {
	for _, mode := range []string{"literal", "indirect", "candidate", "return-to-ordinary", "fd"} {
		t.Run(mode, func(t *testing.T) {
			root := repositoryFixture(t)
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			fallback := t.TempDir()
			if err := os.Symlink(realGit, filepath.Join(fallback, "git")); err != nil {
				t.Fatal(err)
			}
			earlier := "/proc/self/cwd/bin"
			switch mode {
			case "indirect":
				earlier = filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink("/proc/self/cwd/bin", earlier); err != nil {
					t.Fatal(err)
				}
			case "candidate":
				earlier = t.TempDir()
				if err := os.Symlink("/proc/self/cwd/bin/git", filepath.Join(earlier, "git")); err != nil {
					t.Fatal(err)
				}
			case "return-to-ordinary":
				earlier = filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink("/proc/self/../../"+strings.TrimPrefix(fallback, "/"), earlier); err != nil {
					t.Fatal(err)
				}
			case "fd":
				earlier = "/dev/fd/999/bin"
			}
			t.Setenv("PATH", earlier+":"+fallback)
			requireGitUnavailable(t, Run(t.Context(), Invocation{Binary: "/must-not-start", Dir: root}))
		})
	}
}

func TestLaunchGitWorkspaceInvariant(t *testing.T) {
	repositoryFixture(t)
	requireGitUnavailable(t, Run(context.Background(), Invocation{Binary: "/must-not-start", Dir: t.TempDir(), GitWorkspace: "relative"}))
}

func TestLaunchDeliveryProbeExactAndEphemeral(t *testing.T) {
	for _, mode := range []string{"zero", "remote", "wrong", "duplicate", "error"} {
		t.Run(mode, func(t *testing.T) {
			root := repositoryFixture(t)
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			if mode == "remote" {
				repositoryGit(t, root, "remote", "add", "origin", "file:///fixture")
			}
			bin := t.TempDir()
			body := "exec '" + realGit + "' \"$@\"\n"
			switch mode {
			case "wrong":
				body = "if [ \"$1\" = config ]; then printf wrong; exit 0; fi\n" + body
			case "duplicate":
				body = "if [ \"$1\" = config ]; then nonce=$(printenv \"GIT_CONFIG_VALUE_$((GIT_CONFIG_COUNT - 1))\"); printf '%s\\n%s\\n' \"$nonce\" \"$nonce\"; exit 0; fi\n" + body
			case "error":
				body = "if [ \"$1\" = config ]; then exit 1; fi\n" + body
			}
			executortest.WriteFakeExecutable(t, filepath.Join(bin, "git"), "#!/bin/sh\n"+body)
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			env, err := prepareLaunchEnv(t.Context(), Invocation{Dir: root}, os.Environ())
			if mode == "wrong" || mode == "duplicate" || mode == "error" {
				if err == nil {
					t.Fatal("probe failure admitted launch")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range env {
				if strings.Contains(entry, "launchProbe") {
					t.Fatal("delivery probe leaked into engine environment")
				}
			}
		})
	}
}

func TestLaunchNoRepositoryDiagnostic(t *testing.T) {
	ordinary := "fatal: not a git repository (or any of the parent directories): .git\n"
	boundary := "fatal: not a git repository (or any parent up to mount point /Volumes)\nStopping at filesystem boundary (GIT_DISCOVERY_ACROSS_FILESYSTEM not set).\n"
	for _, diagnostic := range []string{ordinary, boundary} {
		if !noRepositoryDiagnostic(diagnostic) {
			t.Errorf("recognized diagnostic refused: %q", diagnostic)
		}
	}
	for _, diagnostic := range []string{"warning\n" + ordinary, strings.TrimSpace(ordinary), ordinary + "extra\n", "fatal: not a git repository: /private\n", strings.Replace(boundary, "/Volumes", "relative", 1), strings.Replace(boundary, "/Volumes", "/bad\nmount", 1)} {
		if noRepositoryDiagnostic(diagnostic) {
			t.Errorf("unexpected diagnostic admitted: %q", diagnostic)
		}
	}
}

func TestLaunchGitWorkspaceEffectiveCWD(t *testing.T) {
	root := repositoryFixture(t)
	process := t.TempDir()
	repositoryGit(t, root, "remote", "add", "origin", "file:///fixture")
	binary := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\ncd \"$1\" || exit 91\ngit remote get-url --push --all origin\n")
	r := Run(t.Context(), Invocation{Binary: binary, Args: []string{root}, Dir: process, GitWorkspace: root})
	if r.Class != execproc.Success || r.Stdout != deniedPushURL+"\n" {
		t.Fatalf("effective Git cwd not verified: %+v", r)
	}
}

func TestLaunchExportedShellFunctionsHaveNoEffect(t *testing.T) {
	root := repositoryFixture(t)
	t.Setenv("BASH_FUNC_git%%", "() { printf forged; }")
	t.Setenv("BASH_FUNC_printf%%", "() { return 0; }")
	marker := filepath.Join(t.TempDir(), "startup-ran")
	startup := filepath.Join(t.TempDir(), "startup")
	if err := os.WriteFile(startup, []byte("printf startup > '"+marker+"'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENV", startup)
	t.Setenv("BASH_ENV", startup)
	env, err := prepareLaunchEnv(t.Context(), Invocation{Dir: root}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"BASH_FUNC_git%%", "BASH_FUNC_printf%%", "ENV", "BASH_ENV"} {
		if _, ok := envMap(env)[name]; ok {
			t.Errorf("ambient shell state reached engine: %s", name)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("Git discovery interpreted shell startup state")
	}
}

func TestLaunchUnavailableEventRetainsEngineContext(t *testing.T) {
	root := repositoryFixture(t)
	engine := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, engine, "#!/bin/sh\nexit 0\n")
	privateGit := filepath.Join(t.TempDir(), "private-metadata")
	if err := os.Mkdir(privateGit, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", privateGit)
	e := &CLIExecutor{Binary: engine}
	events, err := e.Execute(t.Context(), root, newQuest("fixture", "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	_, terminal := drain(t, events)
	failed, ok := terminal.(iexecutor.FailedEvent)
	if !ok {
		t.Fatalf("expected refused event, got %T", terminal)
	}
	if !strings.Contains(failed.Reason, "failed to start "+filepath.Base(engine)+":") {
		t.Fatal("engine identity missing")
	}
	if strings.Contains(failed.Reason, engine) || strings.Contains(failed.Reason, privateGit) || strings.Contains(failed.Reason, "private-metadata") {
		t.Fatal("Git lookup metadata leaked into event")
	}
}
