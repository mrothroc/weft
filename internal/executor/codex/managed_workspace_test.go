package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type managedCodexFixture struct {
	lease       coreexecutor.TaskLease
	ws          *coreexecutor.Workspace
	repo        string
	provisioner coreexecutor.Provisioner
}

func codexGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	return gitfixture.Run(t, root, args...)
}

func managedCodexRepo(t *testing.T, root string, config ...[2]string) managedCodexFixture {
	t.Helper()
	return managedCodexRepoWithGitName(t, root, "git space é", config...)
}

func managedCodexRepoWithGitName(t *testing.T, root, gitName string, config ...[2]string) managedCodexFixture {
	t.Helper()
	repo := filepath.Join(root, "source")
	settings := append([][2]string{{"gc.auto", "0"}, {"core.hooksPath", filepath.Join(root, "no-hooks")}}, config...)
	gitfixture.Init(t, repo, gitfixture.InitOptions{SeparateGitDir: filepath.Join(root, gitName), Config: settings, Files: map[string]string{"line.txt": "before\n"}, Message: "fixture base"})
	lease := coreexecutor.TaskLease{TaskID: "fixture", LeaseToken: "fixture-token", LeaseGeneration: "fixture-generation", Run: coreexecutor.RunBinding{RunID: "fixture-run"}, Contract: coreexecutor.TaskContract{RepoURL: repo, WorkspaceMode: string(coreexecutor.ModeWorktree)}}
	p, err := coreexecutor.NewManagedWorktreeProvisioner(coreexecutor.ManagedWorktreeConfig{BaseDir: filepath.Join(root, "managed"), Lease: &coreexecutor.ManagedWorktreeLease{Ref: coreexecutor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, HeartbeatInterval: time.Hour, ServerTime: time.Now().UTC()}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := p.Provision(t.Context(), coreexecutor.ProvisionOptsFromLease(lease))
	if err != nil {
		t.Fatal(err)
	}
	return managedCodexFixture{lease: lease, ws: ws, repo: repo, provisioner: p}
}

func TestCodexManagedWorkspaceReuse(t *testing.T) {
	for _, worker := range []bool{false, true} {
		for _, native := range []bool{false, true} {
			t.Run(fmt.Sprintf("%t/%t", worker, native), func(t *testing.T) {
				f := managedCodexRepo(t, isolatedCodexHome(t), [2]string{"core.logAllRefUpdates", "false"})
				second := f
				var err error
				second.ws, err = f.provisioner.Provision(t.Context(), coreexecutor.ProvisionOptsFromLease(f.lease))
				if err != nil {
					t.Fatal(err)
				}
				codexGit(t, f.repo, "pack-refs", "--all")
				if err := os.WriteFile(filepath.Join(second.ws.RootDir, "revision"), []byte("unfinished"), 0600); err != nil {
					t.Fatal(err)
				}
				binary, record := managedArgvFake(t)
				cfg := executor.ExecutorConfig{Model: "fixture-model"}
				if native {
					cfg = sessionConfig()
					cfg.Invocation.Session = nil
				}
				factory := NewAdapterFactory(func(string) (string, error) { return binary, nil })
				if worker {
					factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
				}
				adapter, err := factory(cfg)
				if err != nil {
					t.Fatal(err)
				}
				unmanaged := f
				copy := *f.ws
				copy.ManagedIdentity = nil
				unmanaged.ws = &copy
				for i, current := range []managedCodexFixture{f, second, unmanaged} {
					if _, err := invokeManagedCodex(t.Context(), current, adapter, testQuest()); err != nil {
						t.Fatal(err)
					}
					var got []string
					for _, arg := range recordedCodexArgs(t, record) {
						if value, ok := strings.CutPrefix(arg, "sandbox_workspace_write.writable_roots="); ok {
							if err := json.Unmarshal([]byte(value), &got); err != nil {
								t.Fatal(err)
							}
						}
					}
					var want []string
					if i < 2 {
						want = expectedManagedRoots(t, current)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("invocation %d roots=%q want=%q", i, got, want)
					}
				}
			})
		}
	}
}

func TestCodexManagedWorkspaceExplicitSandbox(t *testing.T) {
	for _, sandbox := range []string{"read-only", "danger-full-access"} {
		for _, worker := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", sandbox, worker), func(t *testing.T) {
				f := managedCodexRepo(t, isolatedCodexHome(t))
				binary, record := managedArgvFake(t)
				factory := NewAdapterFactory(func(string) (string, error) { return binary, nil })
				if worker {
					factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
				}
				adapter, err := factory(executor.ExecutorConfig{Sandbox: sandbox})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := invokeManagedCodex(t.Context(), f, adapter, testQuest()); err != nil {
					t.Fatal(err)
				}
				for _, arg := range recordedCodexArgs(t, record) {
					if strings.Contains(arg, "writable_roots") {
						t.Fatalf("sandbox %s gained roots", sandbox)
					}
				}
			})
		}
	}
}

func TestManagedGitRootsBounds(t *testing.T) {
	for _, change := range []string{"valid", "source", "common", "unrelated", "home", "unbound", "private-home", "private-runtime", "symlink", "component-prefix", "nonutf8"} {
		t.Run(change, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			common := filepath.Join(root, "git")
			facts := coreexecutor.ManagedWorkspaceGit{CommonDir: common, GitDir: filepath.Join(common, "worktrees", "tree"), SourceRoot: filepath.Join(root, "source"), Branch: "refs/heads/weft/lease/fixture"}
			home := filepath.Join(root, "home")
			ctx := t.Context()
			if change == "private-runtime" || change == "private-home" || change == "unbound" {
				layout, err := runtimepath.Resolve("", home)
				if err != nil {
					t.Fatal(err)
				}
				if change != "unbound" {
					ctx = runtimepath.WithAdhocLayout(ctx, layout)
				}
				slot := filepath.Join(layout.Workspaces(), "project", "fixture")
				if change == "private-home" {
					slot = filepath.Join(home, ".weft", "other")
				}
				facts.PrivateStore = true
				facts.RootDir = filepath.Join(slot, "tree")
				facts.CommonDir = filepath.Join(slot, "execution.git")
				facts.GitDir = filepath.Join(facts.CommonDir, "worktrees", "tree")
			}
			if change == "home" {
				facts.CommonDir = filepath.Join(home, ".weft", "git")
				facts.GitDir = filepath.Join(facts.CommonDir, "worktrees", "tree")
			}
			if err := os.MkdirAll(facts.GitDir, 0700); err != nil {
				t.Fatal(err)
			}
			if change == "nonutf8" {
				facts.CommonDir = filepath.Join(root, string([]byte{'g', 0xff}))
				facts.GitDir = filepath.Join(facts.CommonDir, "worktrees", "tree")
			}
			switch change {
			case "source":
				facts.SourceRoot = facts.GitDir
			case "common":
				facts.GitDir = facts.CommonDir
			case "unrelated":
				facts.GitDir = filepath.Join(root, "other")
			case "symlink":
				if err := os.Symlink(root, filepath.Join(common, "objects")); err != nil {
					t.Fatal(err)
				}
			case "component-prefix":
				facts.SourceRoot = facts.GitDir + "-other"
			}
			got, err := managedGitRoots(ctx, facts, home)
			valid := change == "valid" || change == "private-runtime" || change == "component-prefix"
			if valid && (err != nil || len(got) != 4) {
				t.Fatalf("valid roots refused: %q %v", got, err)
			}
			if !valid && err == nil {
				t.Fatalf("unsafe %s accepted: %q", change, got)
			}
		})
	}
}

func TestCodexManagedWorkspaceRefusalBeforeLaunch(t *testing.T) {
	f := managedCodexRepo(t, isolatedCodexHome(t))
	f.lease.LeaseGeneration = "other"
	binary, record := managedArgvFake(t)
	adapter, err := NewAdapterFactory(func(string) (string, error) { return binary, nil })(executor.ExecutorConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := invokeManagedCodex(t.Context(), f, adapter, testQuest()); err == nil {
		t.Fatal("mismatched acquisition launched")
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatalf("process started before refusal: %v", err)
	}
}

func TestCodexManagedWorkspaceRootOverrideRefused(t *testing.T) {
	for _, settings := range []bool{false, true} {
		t.Run(fmt.Sprint(settings), func(t *testing.T) {
			f := managedCodexRepo(t, isolatedCodexHome(t))
			binary, record := managedArgvFake(t)
			cfg := executor.ExecutorConfig{}
			if settings {
				cfg.Invocation = &executor.InvocationSettings{}
			}
			adapter, err := NewAdapterFactory(func(string) (string, error) { return binary, nil })(cfg)
			if err != nil {
				t.Fatal(err)
			}
			quest := testQuest()
			quest.Context.Extra = map[string]any{"root": f.repo}
			if _, err := invokeManagedCodex(t.Context(), f, adapter, quest); err == nil {
				t.Fatal("quest root override launched with managed Git access")
			}
			if _, err := os.Stat(record); !os.IsNotExist(err) {
				t.Fatalf("process started before root refusal: %v", err)
			}
		})
	}
}

func isolatedCodexHome(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	return root
}

func managedArgvFake(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	record := filepath.Join(root, "argv")
	binary := filepath.Join(root, "codex")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$@" > "${0%/*}/argv"
while [ "$#" -gt 0 ]; do
 if [ "$1" = -C ]; then shift; cd "$1"; fi
 shift
done
pwd > "${0%/*}/argv.cwd"
cat > "${0%/*}/argv.stdin"
printf '%s\n' '{"type":"thread.started","thread_id":"managed-native"}' '{"type":"turn.completed"}'
`
	executortest.WriteFakeEngine(t, binary, script)
	return binary, record
}

// Exercise the production core bridge: only it has the provisioned Workspace.
func invokeManagedCodex(ctx context.Context, f managedCodexFixture, adapter executor.Executor, quest *executor.Quest) (*coreexecutor.AffinitySession, error) {
	var session *coreexecutor.AffinitySession
	ctx = coreexecutor.WithSessionObserver(ctx, func(_ context.Context, s coreexecutor.AffinitySession) error { session = &s; return nil })
	engine := coreexecutor.NewExecutorEngine(func(ctx context.Context, _ coreexecutor.TaskLease, dir string) (<-chan coreexecutor.AdapterEvent, error) {
		events, err := adapter.Execute(ctx, dir, quest)
		if err != nil {
			return nil, err
		}
		out := make(chan coreexecutor.AdapterEvent, 16)
		go func() {
			defer close(out)
			for event := range events {
				var converted coreexecutor.AdapterEvent
				switch e := event.(type) {
				case executor.NativeSessionEvent:
					converted = coreexecutor.AdapterEvent{Type: "native_session", Session: &e.Session}
				case executor.CompleteEvent:
					converted = coreexecutor.AdapterEvent{Type: "complete"}
				case executor.FailedEvent:
					converted = coreexecutor.AdapterEvent{Type: "failed", Reason: e.Reason}
				default:
					continue
				}
				select {
				case out <- converted:
				case <-ctx.Done():
				}
			}
		}()
		return out, nil
	})
	_, err := engine.Execute(ctx, f.lease, f.ws)
	return session, err
}

func expectedManagedRoots(t *testing.T, f managedCodexFixture) []string {
	t.Helper()
	common := codexGit(t, f.ws.RootDir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	private := codexGit(t, f.ws.RootDir, "rev-parse", "--absolute-git-dir")
	branch := codexGit(t, f.ws.RootDir, "symbolic-ref", "HEAD")
	return []string{private, filepath.Join(common, "objects"), filepath.Dir(filepath.Join(common, branch)), filepath.Dir(filepath.Join(common, "logs", branch))}
}

// expectedDocsOnlyMCPArgs mirrors docsOnlyMCPOverrideArgs: the running test
// expectedDocsOnlyMCPArgs mirrors docsOnlyMCPOverrideArgs via the shared
// expectation: the running test binary stands in for the weft binary.
func expectedDocsOnlyMCPArgs(t *testing.T) []string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	return executortest.CodexDocsOnlyMCPOverride(t, binary, nil)
}

func recordedCodexArgs(t *testing.T, record string) []string {
	t.Helper()
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func TestCodexManagedWorkspaceArgv(t *testing.T) {
	for _, worker := range []bool{false, true} {
		for _, mode := range []string{"legacy", "settings", "fresh", "resume"} {
			for _, managed := range []bool{true, false} {
				t.Run(fmt.Sprintf("%t/%s/%t", worker, mode, managed), func(t *testing.T) {
					root := isolatedCodexHome(t)
					f := managedCodexRepo(t, root)
					roots := expectedManagedRoots(t, f)
					if !managed {
						copy := *f.ws
						copy.ManagedIdentity = nil
						f.ws = &copy
					}
					binary, record := managedArgvFake(t)
					cfg := executor.ExecutorConfig{Name: "codex", Model: "fixture-model", Sandbox: "workspace-write"}
					if mode != "legacy" {
						cfg.Invocation = &executor.InvocationSettings{}
						cfg.Options = map[string]string{"effort": "high"}
					}
					if mode == "fresh" || mode == "resume" {
						cfg.Invocation.Session = &executor.NativeSessionRequest{Principal: "author", PortabilityScope: "fixture"}
					}
					if mode == "resume" {
						cfg.Invocation.Session.Resume = &coreexecutor.AffinitySession{Engine: "codex", AdapterVersion: nativeVersion, SessionID: "managed-native", Principal: "author", PortabilityScope: "fixture"}
					}
					factory := NewAdapterFactory(func(string) (string, error) { return binary, nil })
					if worker {
						factory = NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
					}
					adapter, err := factory(cfg)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := invokeManagedCodex(t.Context(), f, adapter, testQuest()); err != nil {
						t.Fatal(err)
					}
					want := []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "fixture-model"}
					if !worker {
						want = append(want, "-C", f.ws.RootDir)
					}
					if mode != "legacy" {
						want = append(want, "-c", `model_reasoning_effort="high"`)
					}
					if mode == "resume" {
						want = []string{"exec", "resume", "managed-native", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "fixture-model", "-c", `model_reasoning_effort="high"`}
					}
					if managed {
						encoded, err := json.Marshal(roots)
						if err != nil {
							t.Fatal(err)
						}
						want = append(want, "-c", "sandbox_workspace_write.writable_roots="+string(encoded))
						want = append(want, expectedDocsOnlyMCPArgs(t)...)
						for _, r := range roots {
							for _, forbidden := range []string{filepath.Join(root, ".weft"), f.repo} {
								rel, err := filepath.Rel(r, forbidden)
								if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
									t.Fatalf("root %q contains forbidden %q", r, forbidden)
								}
							}
						}
					}
					if mode == "fresh" || mode == "resume" {
						want = append(want, "--json")
					}
					want = append(want, "-")
					got := recordedCodexArgs(t, record)
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("managed writable-root argv mismatch\ngot:  %q\nwant: %q", got, want)
					}
					for i, arg := range got {
						if strings.HasPrefix(arg, "sandbox_workspace_write.writable_roots=") {
							if i == 0 || got[i-1] != "-c" {
								t.Fatal("root override is not one config argument")
							}
							var parsed struct {
								Sandbox struct {
									Roots []string `toml:"writable_roots"`
								} `toml:"sandbox_workspace_write"`
							}
							if err := toml.Unmarshal([]byte(arg), &parsed); err != nil || !reflect.DeepEqual(parsed.Sandbox.Roots, roots) {
								t.Fatalf("invalid TOML roots: %+v, %v", parsed, err)
							}
						}
					}
					cwd, err := os.ReadFile(record + ".cwd")
					if err != nil || strings.TrimSpace(string(cwd)) != f.ws.RootDir {
						t.Fatalf("cwd=%q err=%v", cwd, err)
					}
				})
			}
		}
	}
}

// TestCodexManagedWorkspaceDocsMCPOverride pins the engine-facing MCP wiring: a
// managed Codex launch carries the docs-only server definition, and an
// unmanaged launch is unchanged.
func TestCodexManagedWorkspaceDocsMCPOverride(t *testing.T) {
	for _, managed := range []bool{true, false} {
		t.Run(fmt.Sprintf("managed_%t", managed), func(t *testing.T) {
			f := managedCodexRepo(t, isolatedCodexHome(t))
			if !managed {
				copy := *f.ws
				copy.ManagedIdentity = nil
				f.ws = &copy
			}
			binary, record := managedArgvFake(t)
			adapter, err := NewAdapterFactory(func(string) (string, error) { return binary, nil })(executor.ExecutorConfig{Name: "codex", Sandbox: "workspace-write"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := invokeManagedCodex(t.Context(), f, adapter, testQuest()); err != nil {
				t.Fatal(err)
			}
			got := recordedCodexArgs(t, record)
			if !managed {
				for _, arg := range got {
					if strings.HasPrefix(arg, "mcp_servers.") {
						t.Fatalf("unmanaged run gained an MCP override: %q", got)
					}
				}
				return
			}
			for _, needle := range expectedDocsOnlyMCPArgs(t) {
				found := false
				for i, arg := range got {
					if arg != needle {
						continue
					}
					if strings.HasPrefix(needle, "mcp_servers.") && (i == 0 || got[i-1] != "-c") {
						t.Fatalf("MCP override %q is not one config argument: %q", needle, got)
					}
					found = true
					break
				}
				if !found {
					t.Fatalf("managed run missing MCP override %q: %q", needle, got)
				}
			}
		})
	}
}

// TestCodexManagedWritableRootsExcludeMaintenanceJournal is the AC5 guard: no
// managed Git grant may equal, contain or lie inside the maintenance journal
// directory, and none may expose enrollment.lock.
func TestCodexManagedWritableRootsExcludeMaintenanceJournal(t *testing.T) {
	home := isolatedCodexHome(t)
	f := managedCodexRepo(t, home)
	roots := expectedManagedRoots(t, f)
	layout, err := runtimepath.Current(runtimepath.Inputs{RuntimeDir: filepath.Join(home, "runtime")})
	if err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(layout.Root, "maintenance")
	lock := filepath.Join(journal, "enrollment.lock")
	for _, root := range roots {
		if pathContains(root, journal) || pathContains(journal, root) {
			t.Fatalf("granted writable root %q overlaps maintenance journal %q", root, journal)
		}
		if root == lock || pathContains(root, lock) {
			t.Fatalf("granted writable root %q exposes %q", root, lock)
		}
	}
}
