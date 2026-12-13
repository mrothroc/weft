package executor

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParkEvidence(t *testing.T) {
	f := NewRunFinalizer(t.Context(), RunFinalizerConfig{})
	_, _, cancel, got, err := f.prepare(t.Context(), Finalization{Payload: TerminalPayload{Kind: TerminalReportEscalate, Event: EscalationEvent{Metadata: map[string]string{"park_v1": "forged"}}}}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if _, ok := got.Payload.Event.Metadata["park_v1"]; ok {
		t.Fatal("finalizer retained forged evidence")
	}
}

func TestManagedParkedStart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	provider, repo, base := managedWorktreeFixture(t)
	ctx := t.Context()
	lease := managedTestLease()
	opts := ProvisionOpts{TaskID: "task", RunID: "original", Lease: lease.Ref, RepoURL: repo}
	ws, err := provider.Provision(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	managedCommit(t, ws.RootDir, "parked")
	ref, err := CaptureWorkspaceResult(ctx, ws, lease.Ref)
	if err != nil {
		t.Fatal(err)
	}
	managedCommit(t, repo, "later")
	original, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base, SourceRoot: repo})
	if err != nil {
		t.Fatal(err)
	}
	factory := original.(ManagedStartProvisioner)
	fork, err := factory.WithManagedStart(*ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fork.(ManagedStartProvisioner).WithManagedStart(*ref); err == nil {
		t.Fatal("accepted conflicting start")
	}
	if _, err := provider.(ManagedStartProvisioner).WithManagedStart(*ref); err == nil {
		t.Fatal("accepted scoped provider")
	}
	type acquired struct {
		ws  *Workspace
		err error
	}
	allocate := func(p LeaseWorkspaceProvisioner, run string) acquired {
		local := opts
		local.RunID = run
		local.Lease = LeaseRef{Token: run, Generation: run}
		scoped, err := p.ScopeManagedLease(local.Lease, lease.HeartbeatInterval, time.Now().UTC())
		if err != nil {
			return acquired{nil, err}
		}
		result, err := scoped.Provision(ctx, local)
		return acquired{result, err}
	}
	done := make(chan acquired, 1)
	go func() { done <- allocate(factory, "ordinary") }()
	parked := allocate(fork, "resumed")
	plain := <-done
	if parked.err != nil || plain.err != nil {
		t.Fatal(parked.err, plain.err)
	}
	id := parked.ws.ManagedIdentity
	if id.BaseCommit != ref.HeadCommit || id.Branch == ref.Branch || plain.ws.ManagedIdentity.BaseCommit != worktreeCharacterizationGit(t, repo, "rev-parse", "HEAD") || ref.BaseCommit == ref.HeadCommit {
		t.Fatal("incorrect or shared managed base")
	}
	if _, err := os.Stat(filepath.Join(parked.ws.RootDir, "parked")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(parked.ws.RootDir, "later")); !os.IsNotExist(err) {
		t.Fatal("default HEAD leaked")
	}
	if err := ValidateManagedStartResult(ctx, repo, ref); err != nil {
		t.Fatal(err)
	}
	worktreeCharacterizationGit(t, repo, "update-ref", "refs/heads/retained", ref.HeadCommit)
	worktreeCharacterizationGit(t, repo, "update-ref", "-d", ref.Branch)
	var recovery *WorkspaceResultRecoveryError
	if err := allocate(fork, "missing").err; !errors.As(err, &recovery) {
		t.Fatalf("missing branch did not refuse with recovery: %v", err)
	}
}

func TestParkEvidenceManaged(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	provider, repo, _ := managedWorktreeFixture(t)
	ref := managedTestLease().Ref
	ws, err := provider.Provision(t.Context(), ProvisionOpts{TaskID: "task", RunID: "source", Lease: ref, RepoURL: repo})
	if err != nil {
		t.Fatal(err)
	}
	l := TaskLease{CapturePark: true, TaskID: "task", ExecutionID: "exec", Run: RunBinding{RunID: "source", Placement: "adhoc", Lease: ref, Attempt: 1, DispatchedAt: time.Now().UTC()}, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, Workflow: &WorkflowSpec{ProcessYAML: "name: frozen"}}
	req := Finalization{Payload: TerminalPayload{Kind: TerminalReportEscalate, Event: EscalationEvent{TaskID: l.TaskID, Reason: EscalationReasonHumanReviewRequest, Question: "Continue?", Metadata: map[string]string{"origin_stage": "work", "workflow_state": "work", "park_v1": "forged"}}}}
	for _, name := range []string{"clean", "old", "held", "inspection", "diagnostic", "unknown", "unobserved", "snapshot", "mismatch", "dirty"} {
		t.Run(name, func(t *testing.T) {
			lease, request := l, req
			switch name {
			case "old":
				lease.CapturePark = false
			case "held":
				request.RetainCheckpoint = true
			case "inspection":
				request.InspectionRequired = true
			case "diagnostic":
				request.Diagnostic = &FailureDiagnostic{Reason: "failure"}
			case "mismatch":
				lease.Run.RunID = "elsewhere"
			case "dirty":
				if err := os.WriteFile(filepath.Join(ws.RootDir, "untracked"), []byte("dirty"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx := t.Context()
			if name != "unobserved" {
				ctx = withFleetPublicationDrain(t, ctx, name != "unknown")
			}
			f := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: lease})
			f.SetWorkspace(ws)
			if name == "snapshot" {
				f.snapshot = &SnapshotObservation{Status: SnapshotClean}
			}
			_, _, cancel, frozen, err := f.prepare(ctx, request, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			defer cancel()
			m := frozen.Payload.Event.Metadata
			if frozen.Payload.Kind != TerminalReportEscalate || m["lease_head"] == "" {
				t.Fatal("lost original escalation", m)
			}
			value := m[ParkEvidenceKey]
			if name != "clean" {
				if value != "" {
					t.Fatal("certified unsafe observation")
				}
				return
			}
			got, err := ParseParkEvidence(value)
			if err != nil || got.RunID != l.Run.RunID || got.Generation != ref.Generation || got.DefinitionSHA256 != parkHash(l.Workflow.ProcessYAML) || got.CommonSHA256 != parkHash(ws.ManagedIdentity.RepositoryCommonDir) || strings.Contains(value, ref.Token) {
				t.Fatal("invalid evidence", got, err)
			}
			if _, err := ParseParkEvidence(value + " "); err == nil {
				t.Fatal("accepted noncanonical evidence")
			}
		})
	}
	l.ParkedStart = &ParkedStart{AuthorizationDigest: "private"}
	encoded, _ := json.Marshal(l)
	if strings.Contains(string(encoded), "private") || strings.Contains(string(encoded), "CapturePark") {
		t.Fatal("private lease extensions serialized")
	}
}
