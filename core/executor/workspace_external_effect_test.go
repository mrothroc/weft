package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func effectLease(ws *Workspace) TaskLease {
	ref := ws.ManagedIdentity.Lease
	return TaskLease{Run: RunBinding{RunID: ws.RunID, Attempt: 1, Lease: ref}, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, TaskID: ws.TaskID}
}

// Observation fixtures stand in for a provider that confirms their exact grant.
func withEffectFixtureGrant(ctx context.Context, lease TaskLease) context.Context {
	binding := LeaseBinding{Run: lease.Run, TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: ProvisionOptsFromLease(lease).Lease}
	return WithManagedEntryCheck(WithLeaseBinding(ctx, binding), context.Cause)
}

func executeObservedFixture(runCtx, attemptCtx context.Context, engine RuntimeEngine, lease TaskLease, ws *Workspace, invocation ExternalEffectInvocation) (gate.StageOutput, error) {
	if ws != nil && ws.ManagedIdentity != nil {
		runCtx = withEffectFixtureGrant(runCtx, lease)
	}
	return ExecuteObserved(runCtx, attemptCtx, engine, lease, ws, invocation)
}

func TestConfiguredGitRefsObservation(t *testing.T) {
	for _, action := range []string{"read_only", "create", "update", "delete", "tag", "configuration", "tracking", "empty"} {
		t.Run(action, func(t *testing.T) {
			_, ws := resultFixture(t)
			remote := filepath.Join(t.TempDir(), "remote.git")
			worktreeCharacterizationGit(t, ws.RootDir, "init", "--bare", "-q", remote)
			worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
			if action != "empty" {
				worktreeCharacterizationGit(t, ws.RootDir, "push", "origin", "HEAD:refs/heads/seed")
			}
			ledger := filepath.Join(remote, "receive-ledger")
			hook := "#!/bin/sh\ncat >> '" + ledger + "'\n"
			if err := os.WriteFile(filepath.Join(remote, "hooks", "post-receive"), []byte(hook), 0700); err != nil {
				t.Fatal(err)
			}
			baselineLedger := ""
			if action == "read_only" {
				worktreeCharacterizationGit(t, ws.RootDir, "push", "origin", "HEAD:refs/heads/observation-control")
				data, err := os.ReadFile(ledger)
				if err != nil || !strings.Contains(string(data), "refs/heads/observation-control") {
					t.Fatalf("receive ledger positive control: %q %v", data, err)
				}
				baselineLedger = string(data)
			}
			before := worktreeCharacterizationGit(t, ws.RootDir, "ls-remote", "--refs", remote)
			engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				r, err := readWorktreeRecord(filepath.Join(filepath.Dir(w.RootDir), worktreeRecordFileName))
				if err != nil || r.ExternalEffect == nil || r.ExternalEffect.Status != "pending" {
					t.Fatalf("missing durable pending before engine: %+v %v", r, err)
				}
				switch action {
				case "create":
					worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "HEAD:refs/heads/created")
				case "update":
					managedCommit(t, w.RootDir, "new-head")
					worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "HEAD:refs/heads/seed")
				case "delete":
					worktreeCharacterizationGit(t, w.RootDir, "push", "origin", ":refs/heads/seed")
				case "tag":
					worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "HEAD:refs/tags/created")
				case "configuration":
					worktreeCharacterizationGit(t, w.RootDir, "remote", "remove", "origin")
				case "tracking":
					worktreeCharacterizationGit(t, w.RootDir, "update-ref", "refs/remotes/origin/local-only", "HEAD")
				}
				return gate.StageOutput{Data: "engine result"}, nil
			}}
			_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			violation := action != "read_only" && action != "tracking" && action != "empty"
			var detected *ExternalEffectViolationError
			if errors.As(err, &detected) != violation || (!violation && err != nil) {
				t.Fatalf("action=%s err=%v", action, err)
			}
			if violation {
				if !strings.Contains(err.Error(), ws.ManagedIdentity.Branch) || !strings.Contains(err.Error(), ws.RootDir) {
					t.Fatalf("operator location missing: %v", err)
				}
				return
			}
			if err := CheckExternalEffectsSettled(t.Context(), ws, ws.ManagedIdentity.Lease); err != nil {
				t.Fatal(err)
			}
			if after := worktreeCharacterizationGit(t, ws.RootDir, "ls-remote", "--refs", remote); after != before {
				t.Fatal("read-only observation wrote remote refs")
			}
			if data, err := os.ReadFile(ledger); string(data) != baselineLedger || (baselineLedger == "" && !os.IsNotExist(err)) || (baselineLedger != "" && err != nil) {
				t.Fatalf("read-only observation changed receive ledger: %q %v", data, err)
			}
		})
	}
}

func TestExternalEffectEvidenceBlocksCleanup(t *testing.T) {
	p, ws := resultFixture(t)
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		return gate.StageOutput{}, os.Remove(filepath.Join(filepath.Dir(w.RootDir), worktreeRecordFileName))
	}}
	_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var recovery *ExternalEffectRecoveryError
	if !errors.As(err, &recovery) {
		t.Fatalf("missing record should require recovery: %v", err)
	}
	if err := p.Cleanup(context.Background(), ws); err == nil {
		t.Fatal("uncertain invocation was destructively cleaned")
	}
}

func TestExternalEffectCheckOptions(t *testing.T) {
	_, ws := resultFixture(t)
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
		t.Fatal("expired baseline entered engine")
		return gate.StageOutput{}, nil
	}}
	ctx := WithExternalEffectCheckOptions(t.Context(), ExternalEffectCheckOptions{Timeout: time.Nanosecond, EndpointTimeout: time.Nanosecond})
	_, err := executeObservedFixture(ctx, ctx, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var unavailable *ExternalEffectCheckError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected bounded unavailable baseline: %v", err)
	}
	if selectEffectEndpoint(unavailable.Err) != nil || !errors.Is(unavailable.Err, context.DeadlineExceeded) {
		t.Fatalf("expected a snapshot deadline without an endpoint: %v", unavailable.Err)
	}
	if got := unavailable.Evidence.Reason; got != "baseline_unreadable" {
		t.Errorf("whole-snapshot reason = %q, want baseline_unreadable", got)
	}
	if got := unavailable.Evidence.ErrorClass; got != "deadline" {
		t.Errorf("whole-snapshot error class = %q, want deadline", got)
	}
}

func TestExternalEffectRenewalIndependentOfRepositoryLock(t *testing.T) {
	p, ws := resultFixture(t)
	unlock, err := lockWorktreeRepository(t.Context(), ws.RepoURL)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err = p.(WorkspaceRenewalRecorder).RecordWorkspaceRenewal(ctx, ws, ws.ManagedIdentity.Lease, time.Now().UTC())
	if err != nil {
		t.Fatalf("Git metadata lock blocked acknowledged renewal recording: %v", err)
	}
}
