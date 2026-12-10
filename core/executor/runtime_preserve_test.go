package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/gate"
)

// escalationWorkspaceProvisioner inherits a Cleanup that really removes the root.
// A no-op cleanup would hide deletion of the workspace named by an escalation.
type escalationWorkspaceProvisioner struct {
	removedRootProvisioner
	rootDir string
}

func (p *escalationWorkspaceProvisioner) Provision(_ context.Context, opts ProvisionOpts) (*Workspace, error) {
	if err := os.Mkdir(p.rootDir, 0o700); err != nil {
		return nil, err
	}
	return &Workspace{RootDir: p.rootDir, Mode: opts.Mode, TaskID: opts.TaskID}, nil
}

func TestRunnerRuntime_EscalationPreservesWorkspace(t *testing.T) {
	for _, reason := range []string{EscalationReasonHumanReviewRequest, EscalationReasonBudgetExhausted} {
		t.Run(reason, func(t *testing.T) {
			prov := &escalationWorkspaceProvisioner{rootDir: filepath.Join(t.TempDir(), "workspace")}
			lease := newTestLease()
			lease.Contract.RevisionBudget = 0
			result := gate.RunResult{
				Accepted:       false,
				GateFamilyName: "verification",
				Violations:     []gate.Violation{{Type: "correctness", Description: "review the output"}},
			}
			if reason == EscalationReasonHumanReviewRequest {
				result.Annotations = []any{stubEscalationPolicy{question: "Which result should be used?"}}
			}
			source := &optionRecordingTaskSource{}
			rt := NewRunnerRuntime(lease, prov, &stubEngine{}, &stubGateRunner{results: []gate.RunResult{result}}, source)
			if reason == EscalationReasonHumanReviewRequest {
				rt.SetEscalationClassifier(stubEscalationClassifier{})
			}

			err := rt.Run(context.Background())
			var handled *HandledRunError
			if !errors.As(err, &handled) || handled.Reason != reason {
				t.Fatalf("Run error = %v, want HandledRunError with reason %s", err, reason)
			}
			if source.lastEscalation == nil || source.lastEscalation.Reason != reason {
				t.Fatalf("escalation = %+v, want reason %s", source.lastEscalation, reason)
			}
			path := source.lastEscalation.Metadata["worktree_path"]
			if path != prov.rootDir {
				t.Fatalf("worktree_path = %q, want provisioned root %q", path, prov.rootDir)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("escalation workspace must exist after Run returns: %v", err)
			}
			if !info.IsDir() {
				t.Fatalf("escalation workspace %q is not a directory", path)
			}
			if rt.State() != StateReport {
				t.Fatalf("preserving escalation state = %q, want %q", rt.State(), StateReport)
			}
		})
	}
}
