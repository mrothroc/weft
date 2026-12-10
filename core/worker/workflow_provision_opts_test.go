package worker

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/executor"
)

type workflowOptionProvisioner struct {
	wfMockProvisioner
	opts executor.ProvisionOpts
}

func (p *workflowOptionProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	p.opts = opts
	return p.wfMockProvisioner.Provision(ctx, opts)
}

func TestWorkflowRunnerPassesLeaseProvisionOptions(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	lease := terminalLease()
	lease.Contract.WorkspaceMode = "tarball"
	lease.Contract.RepoURL, lease.Contract.Branch = "https://repo.example/source", "branch"
	lease.Contract.WorkspaceURI = "https://workspace.example/archive"
	lease.Contract.WorkspaceSHA256 = "workspace-digest"
	lease.Contract.PatchURI = "https://patch.example/diff"
	lease.Contract.PatchSHA256 = "patch-digest"
	prov := &workflowOptionProvisioner{wfMockProvisioner: wfMockProvisioner{rootDir: t.TempDir()}}
	backend := &wfMockBackend{}
	runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, prov, approvingGates())
	if err := runner.RunWorkflow(context.Background(), lease); err != nil {
		t.Fatal(err)
	}
	want := executor.ProvisionOpts{
		RunID:  lease.Run.RunID,
		Lease:  executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration},
		TaskID: lease.TaskID, Mode: executor.WorkspaceMode(lease.Contract.WorkspaceMode),
		RepoURL: lease.Contract.RepoURL, Branch: lease.Contract.Branch,
		WorkspaceURI: lease.Contract.WorkspaceURI, WorkspaceSHA256: lease.Contract.WorkspaceSHA256,
		PatchURI: lease.Contract.PatchURI, PatchSHA256: lease.Contract.PatchSHA256,
		Run: lease.Run,
	}
	if prov.provisioned != 1 || !prov.opts.Equal(want) {
		t.Errorf("provision calls=%d options=%#v, want %#v", prov.provisioned, prov.opts, want)
	}
	if len(backend.completeCalls) != 1 {
		t.Error("workflow did not confirm completion")
	}
}
