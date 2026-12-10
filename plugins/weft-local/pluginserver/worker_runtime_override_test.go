package pluginserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

func TestWorkerPruneUsesRuntimeOverride(t *testing.T) {
	f := newWorkspacePruneFixture(t)
	home := os.Getenv("HOME")
	root := filepath.Join(t.TempDir(), "pool")
	t.Setenv(runtimepath.Env, root)
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	f.runtime, f.base = layout.Root, layout.Workspaces()
	// Inspection material must be retained and cause a new report this run.
	ws := f.acquire(t, executor.LeaseRef{Token: "inspection", Generation: "1"}, "ready", executor.WorktreeInspectionOnly)
	t.Cleanup(func() { pruneGit(t, f.source, "worktree", "remove", "--force", ws.RootDir) })
	if _, err := os.Stat(f.reportPath()); !os.IsNotExist(err) {
		t.Fatalf("report present before start: %v", err)
	}
	f.start(t)
	data, err := os.ReadFile(f.reportPath())
	if err != nil {
		t.Fatal(err)
	}
	var report worktreePruneReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Source != filepath.ToSlash(f.source) || len(report.Retained) != 1 {
		t.Fatalf("report = %+v", report)
	}
	reg, err := runtimeregistry.NewWithInputs(runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	if reg.BaseDir() != layout.Workers() || reg.RuntimeRoot() != layout.Root {
		t.Fatal("registry and prune disagree")
	}
	if f.reportPath() != filepath.Join(layout.PruneReports(), fmtHash(f.source)+".json") {
		t.Fatal("report escaped selected pool")
	}
	if _, err := os.Stat(filepath.Join(home, ".weft")); !os.IsNotExist(err) { // #nosec G703 -- HOME is the private t.TempDir supplied by newWorkspacePruneFixture.
		t.Fatalf("prune wrote HOME: %v", err)
	}
}

func TestWorkerPruneRefusesAliasedRuntimeChildren(t *testing.T) {
	for _, child := range []string{"workers", "cache", "workspaces", "worktree-prune-reports"} {
		t.Run(child, func(t *testing.T) {
			f := newWorkspacePruneFixture(t)
			root, target := t.TempDir(), t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(root, child)); err != nil {
				t.Fatal(err)
			}
			if err := pruneWorkerWorkspaces(t.Context(), f.store, f.source, root, time.Now().UTC()); err == nil {
				t.Fatal("prune accepted child alias")
			}
			entries, err := os.ReadDir(target)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatal("prune modified alias target")
			}
		})
	}
}

// The detached sentinel fixture uses these public provisioner APIs to guarantee
// retention. A successful empty scan deliberately has no report to observe.
func TestWorkerPruneInspectionAPICreatesFreshReport(t *testing.T) {
	f := newWorkspacePruneFixture(t)
	root := filepath.Join(t.TempDir(), "pool")
	t.Setenv(runtimepath.Env, root)
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	f.runtime, f.base = layout.Root, layout.Workspaces()
	ref := executor.LeaseRef{Token: "inspection-api", Generation: "1"}
	provisioner, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
		BaseDir: f.base, SourceRoot: f.source,
		Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC().Add(-time.Hour)},
	})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := provisioner.Provision(t.Context(), executor.ProvisionOpts{RunID: "fixture-run", TaskID: "inspection-api", Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pruneGit(t, f.source, "worktree", "remove", "--force", ws.RootDir) })
	recorder, ok := provisioner.(executor.WorkspaceDispositionRecorder)
	if !ok {
		t.Fatal("managed provisioner cannot record retention")
	}
	if err := recorder.RecordWorkspaceDisposition(t.Context(), ws, executor.WorktreeInspectionOnly); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.reportPath()); !os.IsNotExist(err) {
		t.Fatalf("seed prewrote report: %v", err)
	}
	started := time.Now().UTC()
	f.start(t)
	data, err := os.ReadFile(f.reportPath())
	if err != nil {
		t.Fatal(err)
	}
	var report worktreePruneReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if !report.Complete || report.ScannedAt.Before(started) || len(report.Retained) != 1 || report.Retained[0].RootPath != ws.RootDir || report.Retained[0].Task == nil || *report.Retained[0].Task != ws.TaskID {
		t.Fatalf("public inspection seed did not cause a fresh complete retention report: %+v", report)
	}
}
