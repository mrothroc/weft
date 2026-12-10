//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

const trustWorkflow = `process: {name: trust}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: delivered, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [delivered]}
`

type trustBackend struct {
	wfMockBackend
	results []executor.RunResult
	reasons []string
	states  []string
}

func (b *trustBackend) Complete(ctx context.Context, token string, result executor.RunResult) error {
	b.results = append(b.results, result)
	return b.wfMockBackend.Complete(ctx, token, result)
}
func (b *trustBackend) Fail(ctx context.Context, token, reason string) error {
	b.reasons = append(b.reasons, reason)
	return b.wfMockBackend.Fail(ctx, token, reason)
}
func (b *trustBackend) EnterWorkflowState(_ context.Context, _, _, state string) error {
	b.states = append(b.states, state)
	return nil
}

type trustEngine struct {
	calls int
	run   func(*executor.Workspace)
}

func (e *trustEngine) Execute(_ context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	if e.run != nil {
		e.run(ws)
	}
	return gate.StageOutput{}, nil
}

type trustWorkspace struct {
	repo, base string
	lease      *executor.TaskLease
	provider   executor.LeaseWorkspaceProvisioner
}

func newTrustWorkspace(t *testing.T, override bool) *trustWorkspace {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "absent-gitconfig"))
	t.Setenv("WEFT_RUNTIME_DIR", "")
	if err := os.Unsetenv("WEFT_RUNTIME_DIR"); err != nil {
		t.Fatal(err)
	}
	// Core accepts a supplied pool; host default selection belongs to runtimepath.
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if override {
		t.Setenv("WEFT_RUNTIME_DIR", root)
	}
	repo := t.TempDir()
	trustGit(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "answer.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	trustGit(t, repo, "add", "answer.txt")
	trustCommit(t, repo, "base")
	lease := &executor.TaskLease{Run: fixtureRun("trust-token", "1"), TaskID: "trust-fixture", LeaseToken: "trust-token", LeaseGeneration: "1", RequiredEngine: "fixture", Contract: executor.TaskContract{RepoURL: repo}, Workflow: &executor.WorkflowSpec{ProcessYAML: trustWorkflow}}
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: root, SourceRoot: repo, Lease: &executor.ManagedWorktreeLease{Ref: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}})
	if err != nil {
		t.Fatal(err)
	}
	return &trustWorkspace{repo: repo, base: trustGit(t, repo, "rev-parse", "HEAD"), lease: lease, provider: provider.(executor.LeaseWorkspaceProvisioner)}
}
func trustGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
func trustCommit(t *testing.T, repo, message string) {
	t.Helper()
	trustGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", message)
}
func trustRun(t *testing.T, f *trustWorkspace, b *trustBackend, e *trustEngine, p executor.Provisioner, gates executor.GateRunnerIface) error {
	t.Helper()
	factory := func(string) (executor.RuntimeEngine, error) { return e, nil }
	loop := &WorkerLoop{reporter: b, provisioner: p, engineFactory: factory, workflowRunner: NewWorkflowRunner(b, factory, p, gates)}
	return loop.runTaskBody(withTrustFixtureGrant(context.Background(), f.lease), f.lease)
}

// Direct runner fixtures bypass pool admission and supply their own confirmation.
func withTrustFixtureGrant(ctx context.Context, lease *executor.TaskLease) context.Context {
	binding := executor.LeaseBinding{Run: lease.Run, TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: executor.ProvisionOptsFromLease(*lease).Lease}
	return executor.WithManagedEntryCheck(executor.WithLeaseBinding(ctx, binding), context.Cause)
}
func trustResultJSON(t *testing.T, result executor.RunResult) map[string]any {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	return obj
}
func trustHasState(states []string, want string) bool {
	for _, state := range states {
		if state == want {
			return true
		}
	}
	return false
}

func TestTrustWorkflowResultDelivery(t *testing.T) {
	for _, override := range []bool{false, true} {
		t.Run(fmt.Sprintf("runtime_override_%t", override), func(t *testing.T) {
			f := newTrustWorkspace(t, override)
			b := &trustBackend{}
			var root, branch, head, common string
			e := &trustEngine{run: func(ws *executor.Workspace) {
				root = ws.RootDir
				if got := trustGit(t, root, "rev-parse", "--show-toplevel"); got != root {
					t.Fatalf("executor cwd=%q git top=%q", root, got)
				}
				branch = trustGit(t, root, "symbolic-ref", "HEAD")
				common = trustGit(t, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
				if got := trustGit(t, root, "rev-parse", "HEAD"); got != f.base {
					t.Fatalf("executor start=%s base=%s", got, f.base)
				}
				if err := os.WriteFile(filepath.Join(root, "answer.txt"), []byte("delivered\n"), 0600); err != nil {
					t.Fatal(err)
				}
				trustGit(t, root, "add", "answer.txt")
				trustCommit(t, root, "fixture result")
				head = trustGit(t, root, "rev-parse", "HEAD")
			}}
			if err := trustRun(t, f, b, e, f.provider, approvingGates()); err != nil {
				t.Fatalf("run failed before delivery assertion: %v", err)
			}
			if e.calls != 1 || len(b.results) != 1 {
				t.Fatalf("engine=%d results=%d", e.calls, len(b.results))
			}
			if got := trustGit(t, f.repo, "rev-parse", branch); got != head {
				t.Errorf("cleanup did not retain result branch %s head %s: %s", branch, head, got)
			}
			if got := trustGit(t, f.repo, "show", head+":answer.txt"); got != "delivered" {
				t.Errorf("retained result content=%q", got)
			}
			if _, err := os.Stat(root); !os.IsNotExist(err) {
				t.Errorf("successful worktree was not cleaned: %v", err)
			}
			if got, err := os.ReadFile(filepath.Join(f.repo, "answer.txt")); err != nil || string(got) != "base\n" {
				t.Errorf("source checkout changed: %q %v", got, err)
			}
			t.Log("characterization: Git cwd, allocation base, retained branch/commit, unchanged source and cleanup already pass")
			ref, ok := trustResultJSON(t, b.results[0])["workspace_result_ref"].(map[string]any)
			if !ok {
				t.Errorf("completed managed run omitted named workspace_result_ref: branch=%s head=%s base=%s", branch, head, f.base)
				return
			}
			for key, want := range map[string]string{"branch": branch, "head_commit": head, "base_commit": f.base, "repository_common_dir": common} {
				if ref[key] != want {
					t.Errorf("result ref %s=%v, want %s", key, ref[key], want)
				}
			}
		})
	}
}

func TestTrustWorkflowUnreachableResult(t *testing.T) {
	for _, fault := range []string{"branch_missing", "head_unreachable"} {
		t.Run(fault, func(t *testing.T) {
			f := newTrustWorkspace(t, true)
			b := &trustBackend{}
			var root, branch, head string
			e := &trustEngine{run: func(ws *executor.Workspace) {
				root = ws.RootDir
				branch = trustGit(t, root, "symbolic-ref", "HEAD")
				if err := os.WriteFile(filepath.Join(root, "answer.txt"), []byte("result\n"), 0600); err != nil {
					t.Fatal(err)
				}
				trustGit(t, root, "add", "answer.txt")
				trustCommit(t, root, "result")
				head = trustGit(t, root, "rev-parse", "HEAD")
				if fault == "branch_missing" {
					trustGit(t, f.repo, "update-ref", "-d", branch)
				} else {
					common := trustGit(t, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
					if err := os.WriteFile(filepath.Join(common, filepath.FromSlash(branch)), []byte(strings.Repeat("1", len(head))+"\n"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}}
			err := trustRun(t, f, b, e, f.provider, approvingGates())
			// Restore only our disposable fixture ref, even when today's cleanup removed its tree.
			trustGit(t, f.repo, "update-ref", branch, head)
			t.Cleanup(func() {
				_ = f.provider.Cleanup(context.Background(), &executor.Workspace{ID: filepath.Base(filepath.Dir(root)), RootDir: root, RepoURL: f.repo})
			})
			if len(b.results) != 0 || trustHasState(b.states, "delivered") {
				t.Errorf("%s result branch %s admitted Complete/success entry: results=%d states=%v", fault, branch, len(b.results), b.states)
			}
			if err == nil {
				t.Errorf("%s result did not return a delivery recovery failure", fault)
			}
			if len(b.reasons) != 0 {
				t.Errorf("%s result recovery triggered destructive fallback Fail: %v", fault, b.reasons)
			}
			if _, statErr := os.Stat(root); statErr != nil {
				t.Errorf("%s result recovery did not retain workspace: %v", fault, statErr)
			}
		})
	}
}

func TestTrustWorkflowProvisionFailure(t *testing.T) {
	f := newTrustWorkspace(t, true)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shim := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *'worktree add'*) echo fixture-add-refused >&2; exit 1;; esac\nexec '" + strings.ReplaceAll(realGit, "'", "'\\''") + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	b := &trustBackend{}
	e := &trustEngine{}
	err = trustRun(t, f, b, e, f.provider, approvingGates())
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || len(b.reasons) != 1 {
		t.Fatalf("expected one handled Fail for real add refusal: err=%v reasons=%v", err, b.reasons)
	}
	if e.calls != 0 {
		t.Errorf("partial provision workspace entered executor: calls=%d", e.calls)
	}
	if len(b.results) != 0 || trustHasState(b.states, "delivered") {
		t.Errorf("partial provision admitted completion: results=%v states=%v", b.results, b.states)
	}
	t.Logf("characterization: engine calls=%d Fail reports=%d reason=%q", e.calls, len(b.reasons), b.reasons[0])
	if !strings.HasPrefix(b.reasons[0], "WORKSPACE_FAILURE:") {
		t.Errorf("provision failure report lacks distinct WORKSPACE_FAILURE class: %s", b.reasons[0])
	}
}

type trustInvalidProvisioner struct {
	executor.LeaseWorkspaceProvisioner
	root   string
	marker []byte
}

func (p *trustInvalidProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.LeaseWorkspaceProvisioner.Provision(ctx, opts)
	if err != nil {
		return ws, err
	}
	p.root = ws.RootDir
	p.marker, err = os.ReadFile(filepath.Join(ws.RootDir, ".git"))
	if err != nil {
		return ws, err
	}
	return ws, os.Remove(filepath.Join(ws.RootDir, ".git"))
}
func TestTrustWorkflowInvalidWorkspace(t *testing.T) {
	f := newTrustWorkspace(t, true)
	b := &trustBackend{}
	e := &trustEngine{}
	p := &trustInvalidProvisioner{LeaseWorkspaceProvisioner: f.provider}
	t.Cleanup(func() {
		if p.root == "" {
			return
		}
		if _, statErr := os.Stat(p.root); statErr == nil && len(p.marker) != 0 {
			if writeErr := os.WriteFile(filepath.Join(p.root, ".git"), p.marker, 0600); writeErr != nil {
				t.Error(writeErr)
			}
		}
		_ = f.provider.Cleanup(context.Background(), &executor.Workspace{ID: filepath.Base(filepath.Dir(p.root)), RootDir: p.root, RepoURL: f.repo})
	})
	err := trustRun(t, f, b, e, p, approvingGates())
	var workspace *executor.WorkspaceProvisionError
	if !errors.As(err, &workspace) {
		t.Errorf("invalid managed workspace lacks typed WorkspaceProvisionError: %v", err)
	}
	if len(b.reasons) != 1 || !strings.HasPrefix(b.reasons[0], "WORKSPACE_FAILURE:") {
		t.Errorf("invalid managed workspace lacks one WORKSPACE_FAILURE terminal Fail: %v", b.reasons)
	}
	if e.calls != 0 {
		t.Errorf("invalid successful managed workspace entered executor: calls=%d", e.calls)
	}
	if len(b.results) != 0 || err == nil {
		t.Errorf("invalid Git workspace admitted successful run: results=%d err=%v", len(b.results), err)
	}
}
