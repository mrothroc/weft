//go:build darwin || linux

package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/workerlabels"
)

func TestPoolWorkspaceOwnerRegistrationAndParentCleanup(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workerInputEnvironment(&inputs, "HOME", home)
	workerInputEnvironment(&inputs, runtimepath.Env, "")
	source := committedRuntimeSource(t)
	layout, err := inputs.Paths.Layout()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := provisionerForShape(workerlabels.ShapePersistentProject, source, inputs)
	if err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: "owner-fixture", Generation: "1"}
	scoped, err := provider.(executor.LeaseWorkspaceProvisioner).ScopeManagedLease(ref, time.Second, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ws, err := scoped.Provision(t.Context(), executor.ProvisionOpts{RunID: "owner-fixture", TaskID: "task", Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := provider.Cleanup(context.Background(), ws); err != nil {
			t.Error(err)
		}
	})
	records, err := runtimepath.ReadOwners(layout)
	if err != nil || len(records) != 1 {
		t.Fatalf("pool workspace has no creator registration: %v %v", records, err)
	}
	target, err := filepath.Rel(layout.Root, filepath.Dir(ws.RootDir))
	if err != nil {
		t.Fatal(err)
	}
	record := records[0].Record
	if record.Owner.PID != os.Getpid() || len(record.Targets) != 1 || record.Targets[0].Path != filepath.ToSlash(target) {
		t.Fatalf("wrong pool ownership: %+v", record)
	}
	if err := provider.Cleanup(t.Context(), ws); err != nil {
		t.Fatal(err)
	}
	records, err = runtimepath.ReadOwners(layout)
	if err != nil || len(records) != 0 {
		t.Fatalf("parent cleanup retained ownership: %v %v", records, err)
	}
	if _, err := os.Lstat(ws.RootDir); !os.IsNotExist(err) {
		t.Fatalf("workspace survived cleanup: %v", err)
	}
}
