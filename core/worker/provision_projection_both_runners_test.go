package worker

import (
	"context"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestProvisioningProjectionBothRunners(t *testing.T) {
	for _, name := range []string{"runtime", "workflow"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
			lease := terminalLease()
			lease.Run.RunID = "projection-run"
			lease.LeaseToken, lease.LeaseGeneration, lease.TaskID = "projection-token", "projection-generation", "opaque-projection-key"
			lease.Contract.WorkspaceMode = "tarball"
			lease.Contract.RepoURL = "https://repo.example/projection"
			lease.Contract.Branch = "projection-branch"
			lease.Contract.WorkspaceURI = "https://workspace.example/projection.tar"
			lease.Contract.WorkspaceSHA256 = "workspace-projection-digest"
			lease.Contract.PatchURI = "https://patch.example/projection.diff"
			lease.Contract.PatchSHA256 = "patch-projection-digest"
			// A nonfleet provisioner ignores the descriptor; the projection still carries it.
			lease.FleetGit = &executor.FleetGitDescriptor{RepositoryID: "projection-repo", SourceEndpointID: "source", SourceRef: "refs/heads/main", BaseOID: "abababababababababababababababababababab", ResultEndpointID: "results", ResultRef: "refs/heads/weft/results/projection-run/attempt-1-g1"}
			run := lease.Run
			// Expected values remain independent of the production projection.
			want := executor.ProvisionOpts{RunID: "projection-run",
				Lease:  executor.LeaseRef{Token: "projection-token", Generation: "projection-generation"},
				TaskID: "opaque-projection-key", Mode: executor.ModeTarball,
				RepoURL: "https://repo.example/projection", Branch: "projection-branch",
				WorkspaceURI: "https://workspace.example/projection.tar", WorkspaceSHA256: "workspace-projection-digest",
				PatchURI: "https://patch.example/projection.diff", PatchSHA256: "patch-projection-digest",
				Run:      run,
				FleetGit: &executor.FleetGitDescriptor{RepositoryID: "projection-repo", SourceEndpointID: "source", SourceRef: "refs/heads/main", BaseOID: "abababababababababababababababababababab", ResultEndpointID: "results", ResultRef: "refs/heads/weft/results/projection-run/attempt-1-g1"},
			}
			prov := &workflowOptionProvisioner{wfMockProvisioner: wfMockProvisioner{rootDir: t.TempDir()}}
			backend := &wfMockBackend{}
			engine := &wfMockEngine{}
			gates := approvingGates()
			var err error
			if name == "runtime" {
				err = executor.NewRunnerRuntime(*lease, prov, engine, gates, backend).Run(context.Background())
			} else {
				runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, prov, gates)
				err = runner.RunWorkflow(context.Background(), lease)
			}
			if err != nil {
				t.Fatal(err)
			}
			if prov.provisioned != 1 {
				t.Fatalf("provision calls = %d want 1", prov.provisioned)
			}
			gotFields, wantFields := reflect.ValueOf(prov.opts), reflect.ValueOf(want)
			for i := 0; i < wantFields.NumField(); i++ {
				field := wantFields.Type().Field(i).Name
				if wantFields.Field(i).IsZero() {
					t.Errorf("provision expectation %s is unset", field)
				}
				if !reflect.DeepEqual(gotFields.Field(i).Interface(), wantFields.Field(i).Interface()) {
					t.Errorf("provision options %s = %v want %v", field, gotFields.Field(i).Interface(), wantFields.Field(i).Interface())
				}
			}
			if len(backend.completeCalls) != 1 {
				t.Errorf("completion calls = %d want 1", len(backend.completeCalls))
			}
		})
	}
}
