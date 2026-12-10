package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
	"wefthq.dev/weft/internal/workerlabels"
)

func committedRuntimeSource(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "source")
	cliartifact.InitGitRepoForCLI(t, repo)
	cliWorkspaceGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "initial")
	return repo
}

func TestWorkerRuntimeConsumersAgreeUnderOverride(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	home := t.TempDir()
	workerInputEnvironment(&inputs, "HOME", home)
	workerInputEnvironment(&inputs, "WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "pool"))
	source := committedRuntimeSource(t)
	layout, err := inputs.Paths.Layout()
	if err != nil {
		t.Fatal(err)
	}
	reg, err := runtimeregistry.NewWithInputs(inputs.Paths)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := provisionerForShape(workerlabels.ShapePersistentProject, source, inputs)
	if err != nil {
		t.Fatal(err)
	}
	scoped, err := provider.(executor.LeaseWorkspaceProvisioner).ScopeManagedLease(executor.LeaseRef{Token: "lease", Generation: "1"}, time.Second, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	ws, err := scoped.Provision(context.Background(), executor.ProvisionOpts{RunID: "fixture-run", TaskID: "task", Lease: executor.LeaseRef{Token: "lease", Generation: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := scoped.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	})
	rel, err := filepath.Rel(layout.Workspaces(), ws.RootDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		t.Fatalf("workspace %s escaped %s", ws.RootDir, layout.Root)
	}
	if reg.BaseDir() != layout.Workers() || reg.RuntimeRoot() != layout.Root {
		t.Fatal("registry and allocation disagree")
	}
	if _, err := os.Stat(filepath.Join(home, ".weft")); !os.IsNotExist(err) {
		t.Fatalf("HOME polluted: %v", err)
	}
}

func TestWorkerRuntimeEntryPointsCarryRawRuntimeSpelling(t *testing.T) {
	parent := t.TempDir()
	physical := filepath.Join(parent, "physical")
	if err := os.Mkdir(physical, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(physical, link); err != nil {
		t.Fatal(err)
	}
	constructors := map[string]func(runtimepath.Inputs) (*runtimeregistry.Registry, error){
		"worker-start": newRuntimeRegistry,
		"worker-stop":  newRuntimeRegistryForCLI,
	}
	for i, raw := range []string{
		filepath.Join(link, "pool-raw"),
		link + string(filepath.Separator) + "." + string(filepath.Separator) + "pool-uncleaned",
	} {
		if err := os.Mkdir(raw, 0700); err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		inputs := runtimepath.Inputs{Home: t.TempDir(), RuntimeDir: raw}
		for name, build := range constructors {
			reg, err := build(inputs)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if !slices.Contains(reg.GeneratedPaths("worker-id"), raw) {
				t.Errorf("%s did not carry raw runtime spelling %q", name, raw)
			}
		}
	}
}

func TestWorkerRuntimeOverrideRejectsRepositoryContainment(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	for _, which := range []string{"source", "common-dir", "source-equality", "common-equality", "outside"} {
		t.Run(which, func(t *testing.T) {
			workerInputEnvironment(&inputs, "HOME", t.TempDir())
			source := committedRuntimeSource(t)
			common, err := executor.WorktreeCommonDirectory(t.Context(), source)
			if err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(source, "pool")
			if which == "common-dir" || which == "common-equality" {
				linked := filepath.Join(t.TempDir(), "linked")
				cliWorkspaceGit(t, source, "worktree", "add", "--detach", linked, "HEAD")
				original := source
				t.Cleanup(func() { cliWorkspaceGit(t, original, "worktree", "remove", "--force", linked) })
				source = linked
				root = filepath.Join(common, "pool")
			}
			switch which {
			case "source-equality":
				root = source
			case "common-equality":
				root = common
			case "outside":
				root = filepath.Join(t.TempDir(), "pool")
			}
			if which == "source-equality" || which == "common-equality" {
				if err := os.Chmod(root, 0700); err != nil {
					t.Fatal(err)
				}
			}
			workerInputEnvironment(&inputs, runtimepath.Env, root)
			p, err := provisionerForShape(workerlabels.ShapePersistentProject, source, inputs)
			if which == "outside" {
				if err != nil || p == nil {
					t.Fatalf("outside pool refused: %v", err)
				}
			} else if err == nil || p != nil || !strings.Contains(err.Error(), "outside") {
				t.Fatalf("repository pool admitted or wrong refusal: p=%T err=%v", p, err)
			}
		})
	}
}
