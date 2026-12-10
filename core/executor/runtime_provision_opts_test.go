package executor

import (
	"context"
	"testing"
)

type optionRecordingProvisioner struct {
	root  string
	opts  ProvisionOpts
	calls int
}

func (p *optionRecordingProvisioner) Provision(_ context.Context, opts ProvisionOpts) (*Workspace, error) {
	p.opts = opts
	p.calls++
	return &Workspace{RootDir: p.root, TaskID: opts.TaskID, Mode: opts.Mode}, nil
}

func (*optionRecordingProvisioner) Cleanup(context.Context, *Workspace) error { return nil }

// Only this success fixture gains audit capability; the shared stub remains
// recorder-less for deliberate missing-capability controls.
type optionRecordingTaskSource struct {
	stubTaskSource
	records []GateEvaluationRecord
}

func (s *optionRecordingTaskSource) RecordGateEvaluation(_ context.Context, record GateEvaluationRecord) error {
	s.records = append(s.records, record)
	return nil
}

func TestRunnerRuntimePassesLeaseProvisionOptions(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	lease := newTestLease()
	lease.LeaseGeneration = "generation"
	lease.Contract.WorkspaceURI = "https://workspace.example/archive"
	lease.Contract.WorkspaceSHA256 = "workspace-digest"
	lease.Contract.PatchURI = "https://patch.example/diff"
	lease.Contract.PatchSHA256 = "patch-digest"
	prov := &optionRecordingProvisioner{root: t.TempDir()}
	runner := NewRunnerRuntime(lease, prov, &stubEngine{}, &stubGateRunner{}, &optionRecordingTaskSource{})
	if err := runner.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := ProvisionOpts{
		Lease:  LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration},
		TaskID: lease.TaskID, Mode: WorkspaceMode(lease.Contract.WorkspaceMode),
		RepoURL: lease.Contract.RepoURL, Branch: lease.Contract.Branch,
		WorkspaceURI: lease.Contract.WorkspaceURI, WorkspaceSHA256: lease.Contract.WorkspaceSHA256,
		PatchURI: lease.Contract.PatchURI, PatchSHA256: lease.Contract.PatchSHA256,
	}
	if prov.calls != 1 || !prov.opts.Equal(want) {
		t.Errorf("provision calls=%d options=%#v, want %#v", prov.calls, prov.opts, want)
	}
}
