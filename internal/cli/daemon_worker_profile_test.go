package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
	"wefthq.dev/weft/internal/workerlabels"
)

func TestProvisionerForShape_WorkerLeasesUseDistinctTrees(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	workerInputEnvironment(&inputs, "WEFT_RUNTIME_DIR", "")
	if runtime.GOOS == "windows" {
		t.Skip("cross-process worktree serialization requires unix")
	}
	home := t.TempDir()
	workerInputEnvironment(&inputs, "HOME", home)
	repo := filepath.Join(t.TempDir(), "project")
	cliartifact.InitGitRepoForCLI(t, repo)
	cliWorkspaceGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "initial")
	sourceHead := cliWorkspaceGit(t, repo, "rev-parse", "HEAD")
	sourceBranch := cliWorkspaceGit(t, repo, "branch", "--show-current")
	prov, selectErr := provisionerForShape(workerlabels.ShapePersistentProject, repo, inputs)
	if selectErr != nil {
		t.Fatal(selectErr)
	}
	managed, ok := prov.(executor.LeaseWorkspaceProvisioner)
	if !ok {
		t.Fatalf("worker-selected provider=%T, want lease-managed provider", prov)
	}
	// B3 scopes the selected configuration with each existing admission renewal.
	var roots, indexes, gitdirs [2]string
	for i, token := range []string{"lease-a", "lease-b"} {
		ref := executor.LeaseRef{Token: token, Generation: "opaque-generation"}
		p, err := managed.ScopeManagedLease(ref, time.Second, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		// Source comes from host selection, not an optional contract RepoURL.
		ws, err := p.Provision(context.Background(), executor.ProvisionOpts{RunID: "fixture-run", TaskID: "same-task", Lease: ref})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := p.Cleanup(context.Background(), ws); err != nil {
				t.Error(err)
			}
		})
		roots[i] = ws.RootDir
		gitdirs[i] = cliWorkspaceGit(t, ws.RootDir, "rev-parse", "--absolute-git-dir")
		indexes[i] = cliWorkspaceGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "index")
		if cliWorkspaceGit(t, ws.RootDir, "rev-parse", "HEAD") != sourceHead {
			t.Fatal("lease base differs from source HEAD")
		}
		canonicalHome, err := filepath.EvalSymlinks(home)
		if err != nil {
			t.Fatal(err)
		}
		base := runtimeLayoutForTest(t, canonicalHome, inputs.Paths).Workspaces()
		rel, err := filepath.Rel(base, ws.RootDir)
		if err != nil || strings.HasPrefix(rel, "..") {
			t.Fatalf("root %q outside runtime base %q", ws.RootDir, base)
		}
	}
	if roots[0] == roots[1] || roots[0] == repo || roots[1] == repo || gitdirs[0] == gitdirs[1] || indexes[0] == indexes[1] {
		t.Fatalf("shared worker state: roots=%v gitdirs=%v indexes=%v", roots, gitdirs, indexes)
	}
	if err := os.WriteFile(filepath.Join(roots[0], "lease-a-change"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	cliWorkspaceGit(t, roots[0], "add", "lease-a-change")
	cliWorkspaceGit(t, roots[0], "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-m", "lease-a")
	if cliWorkspaceGit(t, roots[0], "rev-parse", "HEAD") == cliWorkspaceGit(t, roots[1], "rev-parse", "HEAD") {
		t.Fatal("lease HEADs not independent")
	}
	if cliWorkspaceGit(t, roots[1], "rev-parse", "HEAD") != sourceHead || cliWorkspaceGit(t, repo, "rev-parse", "HEAD") != sourceHead || cliWorkspaceGit(t, repo, "branch", "--show-current") != sourceBranch {
		t.Fatal("lease commit moved another checkout")
	}
	if out := cliWorkspaceGit(t, roots[1], "status", "--porcelain"); out != "" {
		t.Fatalf("lease B index changed: %s", out)
	}
}

func cliWorkspaceGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestProvisionerForShape_BaseResolutionFailsClosed(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	workerInputEnvironment(&inputs, "WEFT_RUNTIME_DIR", "")
	workerInputEnvironment(&inputs, "HOME", t.TempDir())
	repo := filepath.Join(t.TempDir(), "project")
	cliartifact.InitGitRepoForCLI(t, repo)
	workerInputEnvironment(&inputs, "HOME", "")
	workerInputEnvironment(&inputs, "USERPROFILE", "")
	if prov, err := provisionerForShape(workerlabels.ShapePersistentProject, repo, inputs); prov != nil || err == nil {
		t.Fatalf("base resolution failure selected shared fallback %T", prov)
	}
}

func TestProvisionerForShape_EphemeralSelectsTmpdirProvisioner(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	workerInputEnvironment(&inputs, "HOME", t.TempDir())
	prov, selectErr := provisionerForShape(workerlabels.ShapeEphemeralSandbox, "", inputs)
	if selectErr != nil {
		t.Fatal(selectErr)
	}
	if prov == nil {
		t.Fatal("provisioner is nil")
	}
	// We don't depend on the concrete type name (it's unexported in core/executor)
	// but we do require that Provision creates a fresh tmp directory rather than
	// returning some pre-existing path. That's the contract for remote-worker.
	// A pool tmpdir worker allocates each bound lease at its own path.
	ws, err := prov.Provision(context.Background(), executor.ProvisionOpts{RunID: "fixture-run", TaskID: "t1", Lease: executor.LeaseRef{Token: "fixture-row", Generation: "1"}})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	t.Cleanup(func() { _ = prov.Cleanup(context.Background(), ws) })
	if ws.RootDir == "" {
		t.Fatal("ephemeral provisioner returned empty RootDir")
	}
	info, err := os.Stat(ws.RootDir)
	if err != nil {
		t.Fatalf("stat workspace: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("workspace %s is not a directory", ws.RootDir)
	}
	// Must be a fresh dir under the worker's private tmpdir allocation root,
	// which the worker registers so acquisition records each run's allocation.
	layout, err := inputs.Paths.Layout()
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.EvalSymlinks(ws.RootDir)
	allocations, _ := filepath.EvalSymlinks(layout.TmpdirAllocations())
	rel, err := filepath.Rel(allocations, abs)
	if err != nil || rel == "" || rel[0] == '.' {
		t.Fatalf("ephemeral workspace %q is not under the allocation root %q (rel=%q err=%v)", abs, allocations, rel, err)
	}
}

func TestProvisionerForShape_PersistentRequiresProjectRoot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, root := range []string{"", filepath.Join(t.TempDir(), "missing"), t.TempDir()} {
		if prov, err := provisionerForShape(workerlabels.ShapePersistentProject, root); prov != nil || err == nil {
			t.Fatalf("invalid source %q selected fallback %T", root, prov)
		}
	}
}

// TestNewWorkerIdentity_AdvertisesClassAndShapeLabels covers the AC: the
// worker surfaces class+shape via Labels (a populated map, not an empty one).
// A worker rooted at a real git worktree advertises shape persistent_project;
// a worker with no usable root falls back to ephemeral_sandbox so the
// fresh-workspace behavior is preserved by default. Class is always
// self-hosted for a host-spawned worker.
func TestNewWorkerIdentity_AdvertisesClassAndShapeLabels(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("HOME", t.TempDir())
	repoDir := filepath.Join(t.TempDir(), "weft-project")
	capacityCommittedRepo(t, repoDir)

	cases := []struct {
		name      string
		root      string
		wantShape string
	}{
		{"git project_root", repoDir, workerlabels.ShapePersistentProject},
		{"empty root", "", workerlabels.ShapeEphemeralSandbox},
		{"non-existent path", "/does/not/exist", workerlabels.ShapeEphemeralSandbox},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := capacityTestIdentity(t, tc.root, "")
			if len(id.Labels) == 0 {
				t.Fatal("worker identity Labels is empty; must carry class+shape taxonomy")
			}
			if got := id.Labels[workerlabels.LabelClass]; got != workerlabels.ClassSelfHosted {
				t.Errorf("Labels[class] = %q, want %q", got, workerlabels.ClassSelfHosted)
			}
			if got := id.Labels[workerlabels.LabelShape]; got != tc.wantShape {
				t.Fatalf("Labels[shape] = %q, want %q", got, tc.wantShape)
			}
			// Sanity: labels still carry project_root so the existing
			// dispatch routing keeps working unchanged.
			if got := id.Labels[worker.ProjectRootLabel]; got != tc.root {
				t.Errorf("Labels[project_root] = %q, want %q", got, tc.root)
			}
		})
	}
}

// Sanity: the shape label written on the worker identity matches what
// workerlabels.DeriveShape computes from the same labels — if these ever drift
// the wiring would silently regress.
func TestNewWorkerIdentity_ShapeLabelMatchesDeriveShape(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("HOME", t.TempDir())
	repoDir := filepath.Join(t.TempDir(), "project")
	capacityCommittedRepo(t, repoDir)

	roots := []string{repoDir, "", "/does/not/exist"}
	for _, root := range roots {
		id := capacityTestIdentity(t, root, "")
		want := workerlabels.DeriveShape(id.Labels)
		if got := id.Labels[workerlabels.LabelShape]; !reflect.DeepEqual(got, want) {
			t.Fatalf("root %q: Labels[shape] = %q, want %q", root, got, want)
		}
	}
}

// TestNewWorkerIdentity_AdvertisesHostAndModeLabels asserts the registration
// identity self-reports host=<real hostname> and a valid launch mode, so the
// fleet view can distinguish local (this host) from remote (another host).
func TestNewWorkerIdentity_AdvertisesHostAndModeLabels(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("HOME", t.TempDir())
	realHost, err := os.Hostname()
	if err != nil || realHost == "" {
		t.Skip("os.Hostname unavailable; cannot assert real-hostname label")
	}

	repoDir := filepath.Join(t.TempDir(), "project")
	capacityCommittedRepo(t, repoDir)

	for _, root := range []string{repoDir, ""} {
		id := capacityTestIdentity(t, root, "")

		if got := id.Labels[workerlabels.LabelHost]; got != realHost {
			t.Errorf("root %q: Labels[host] = %q, want real hostname %q", root, got, realHost)
		}
		if id.Labels[workerlabels.LabelHost] == "" {
			t.Errorf("root %q: Labels[host] must be non-empty", root)
		}
		switch got := id.Labels[workerlabels.LabelMode]; got {
		case workerlabels.ModeForeground, workerlabels.ModeHeadless:
			// valid
		default:
			t.Errorf("root %q: Labels[mode] = %q, want one of {%q,%q}", root, got, workerlabels.ModeForeground, workerlabels.ModeHeadless)
		}
	}
}

func TestManagedWorktreeRuntimeBaseIsPrivate(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	workerInputEnvironment(&inputs, "WEFT_RUNTIME_DIR", "")
	realHome, err := inputs.Paths.Home, inputs.Paths.HomeErr
	if err != nil {
		t.Fatal(err)
	}
	private := t.TempDir()
	workerInputEnvironment(&inputs, "HOME", private)
	workerInputEnvironment(&inputs, "USERPROFILE", private)
	base, err := runtimeregistry.DefaultBaseDir(inputs.Paths)
	if err != nil {
		t.Fatal(err)
	}
	realBase := runtimeLayoutForTest(t, realHome, inputs.Paths).Workers()
	if filepath.Clean(base) == filepath.Clean(realBase) {
		t.Fatalf("test resolved the real user runtime base: %s", base)
	}
	if base != runtimeLayoutForTest(t, private, inputs.Paths).Workers() {
		t.Fatalf("runtime root escaped private HOME: %s", base)
	}
}
