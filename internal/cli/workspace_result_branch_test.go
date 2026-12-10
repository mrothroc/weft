package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type resultBranchFixture struct {
	*recoveryCommandFixture
	grant adhoclease.Grant
	ref   executor.WorkspaceResultRef
	tree  string
}

func newResultBranchFixture(t *testing.T, taskBacked, retained bool, trailer string) resultBranchFixture {
	t.Helper()
	f := newRecoveryCommandFixture(t)
	ctx := t.Context()
	journal := admissionstore.New(filepath.Join(f.source, ".weft", "daemon.db"))
	admitted, _, err := journal.Resolve(ctx, admissionstore.Candidate{
		Scope: "result", Kind: "enqueue", Key: "result", Digest: "result", Placement: "adhoc", FrozenRequest: []byte("{}"),
	}, func() string { return "result-run" })
	if err != nil {
		t.Fatal(err)
	}
	admission, err := journal.Stamp(ctx, admitted, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	taskRef := ""
	if taskBacked {
		taskRef = "fixture-task"
	}
	grant, err := f.host.Acquire(ctx, adhoclease.GrantRequest{
		Admission: admission, SourceRoot: f.source, TaskRef: taskRef, TTL: time.Minute, Cadence: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx = executor.WithLeaseBinding(ctx, grant.Binding())
	var issuedComplete func(executor.RunResult)
	if taskBacked {
		issuedComplete = prepareIssuedResultBranchFixture(t, f, grant)
	}
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
		SourceRoot: f.source, BaseDir: f.layout.Workspaces(),
		Lease: &executor.ManagedWorktreeLease{Ref: grant.Run.Lease, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()},
	})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := provider.Provision(ctx, executor.ProvisionOpts{RunID: grant.Run.RunID, TaskID: taskRef, Lease: grant.Run.Lease})
	if err != nil {
		t.Fatal(err)
	}
	observer := f.host.NewProcessObserver(grant)
	if err := observer.BeforeStart(ctx, "fixture-launch"); err != nil {
		t.Fatal(err)
	}
	if err := observer.Finished(ctx, execproc.ProcessEvidence{Nonce: "fixture-launch", Joined: true, DrainKnown: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.RootDir, "result.txt"), []byte("integrate this result\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cliWorkspaceGit(t, ws.RootDir, "add", "result.txt")
	args := []string{"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-m", "result"}
	if trailer != "" {
		args = append(args, "-m", trailer)
	}
	cliWorkspaceGit(t, ws.RootDir, args...)
	// The capture checks delivery on ordinary results. Marker cases supply an
	// archived receipt to exercise independent readback of the exact history.
	ref := executor.WorkspaceResultRef{
		RepositoryCommonDir: ws.ManagedIdentity.RepositoryCommonDir, Branch: ws.ManagedIdentity.Branch,
		BaseCommit: ws.ManagedIdentity.BaseCommit, HeadCommit: cliWorkspaceGit(t, ws.RootDir, "rev-parse", "HEAD"),
	}
	if trailer == "" {
		captured, err := executor.CaptureWorkspaceResult(ctx, ws, grant.Run.Lease)
		if err != nil || captured == nil || *captured != ref {
			t.Fatalf("capture: %+v, %v", captured, err)
		}
	}
	result := executor.RunResult{Success: true, WorkspaceResultRef: &ref}
	if issuedComplete != nil {
		issuedComplete(result)
	} else if err := f.host.NewReporter(grant, nil).Complete(ctx, grant.Run.Lease.Token, result); err != nil {
		t.Fatal(err)
	}
	if !retained {
		if err := provider.Cleanup(ctx, ws); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.host.Fence(ctx, grant); err != nil {
		t.Fatal(err)
	}
	return resultBranchFixture{f, grant, ref, ws.RootDir}
}

func prepareIssuedResultBranchFixture(t *testing.T, f *recoveryCommandFixture, grant adhoclease.Grant) func(executor.RunResult) {
	t.Helper()
	ctx := t.Context()
	binding, err := f.host.RequestTaskBinding(ctx, grant, "provider", "store", "operator")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := f.host.ReferenceKeys(ctx, "provider")
	if err != nil {
		t.Fatal(err)
	}
	scope := daemonproto.AdhocEffectScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", TaskRef: grant.TaskRef, TaskLifetime: "lifetime", TaskGeneration: "1", SourceRoot: grant.SourceRoot}
	effect := func(kind, phase string, command daemonproto.TaskAdhocCommand) {
		t.Helper()
		raw, err := json.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		issued, err := f.host.IssueTaskEffect(ctx, grant, binding, adhoclease.TaskEffectRequest{
			Scope: scope, VerificationKeys: keys, OperationID: kind + "-operation", Kind: kind, Command: raw,
		})
		if err != nil {
			t.Fatal(err)
		}
		receipt, err := daemonproto.NewAdhocEffectReceipt(issued, phase, "")
		if err != nil {
			t.Fatal(err)
		}
		raw, err = json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: receipt})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.host.ResolveTaskEffect(ctx, grant, issued, raw); err != nil {
			t.Fatal(err)
		}
	}
	effect("reserve", "reserved", daemonproto.TaskAdhocCommand{})
	if err := f.host.ActivateTaskBinding(ctx, grant, binding); err != nil {
		t.Fatal(err)
	}
	return func(result executor.RunResult) {
		effect("complete", "closing", daemonproto.TaskAdhocCommand{Result: &result})
		if err := f.host.Fence(ctx, grant); err != nil {
			t.Fatal(err)
		}
		effect("release", "closed", daemonproto.TaskAdhocCommand{})
	}
}

type resultBranchOutput struct {
	LeaseRef          string  `json:"lease_ref"`
	LeaseTip          string  `json:"lease_tip"`
	SnapshotOID       *string `json:"snapshot_oid"`
	ResultKind        string  `json:"result_kind"`
	Target            string  `json:"integration_target"`
	TargetOID         string  `json:"target_oid"`
	TargetCommit      string  `json:"target_commit"`
	Refusal           string  `json:"refusal_reason"`
	Eligible, Removed bool
}

func (f resultBranchFixture) invoke(t *testing.T, target, tip, targetOID string, remove bool) (resultBranchOutput, error) {
	t.Helper()
	cmd := recoveryCommand(t, "result-branch")
	removeArg := "--remove=false"
	if remove {
		removeArg = "--remove=true"
	}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetContext(t.Context())
	defer func() { cmd.SetOut(nil); cmd.SetErr(nil); cmd.SetContext(context.Background()) }()
	restore := newInvocation().bind(rootCmd)
	defer restore()
	if err := cmd.ParseFlags([]string{"--root", f.source, "--run-id", f.grant.Run.RunID, "--integration-target", target,
		removeArg, "--expected-tip=" + tip, "--expected-target=" + targetOID}); err != nil {
		t.Fatal(err)
	}
	err := cmd.RunE(cmd, nil)
	var result resultBranchOutput
	if decodeErr := json.Unmarshal(out.Bytes(), &result); decodeErr != nil {
		t.Fatalf("result branch response %q, error %v: %v", out.String(), err, decodeErr)
	}
	return result, err
}

func (f resultBranchFixture) assertLeaseRef(t *testing.T, want string) {
	t.Helper()
	got := cliWorkspaceGit(t, f.source, "for-each-ref", "--format=%(objectname)", f.ref.Branch)
	if got != want {
		t.Fatalf("lease ref = %q, want %q", got, want)
	}
}

func (f resultBranchFixture) terminalReceipt(t *testing.T) string {
	t.Helper()
	var receipt string
	if err := f.settledBindingDB(t).QueryRow("SELECT receipt FROM adhoc_operations WHERE run_id=? AND kind='complete'", f.grant.Run.RunID).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	return receipt
}

func TestAdhocResultBranchRemoval(t *testing.T) {
	recoveryCommand(t, "result-branch")
	for _, route := range []string{"squash", "merge", "annotated-tag-issued", "marked"} {
		t.Run(route, func(t *testing.T) {
			trailer := ""
			if route == "marked" {
				trailer = "Weft-Result-Kind: uncommitted_snapshot/v1"
			}
			f := newResultBranchFixture(t, route == "annotated-tag-issued", false, trailer)
			before := f.terminalReceipt(t)
			if _, err := os.Stat(f.tree); !os.IsNotExist(err) {
				t.Fatalf("fixture should have cleaned the worktree: %v", err)
			}
			target := cliWorkspaceGit(t, f.source, "symbolic-ref", "HEAD")
			switch route {
			case "squash":
				cliWorkspaceGit(t, f.source, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "merge", "--squash", f.ref.Branch)
				cliWorkspaceGit(t, f.source, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-m", "squashed")
			case "merge":
				cliWorkspaceGit(t, f.source, "merge", "--ff-only", f.ref.Branch)
			case "annotated-tag-issued":
				cliWorkspaceGit(t, f.source, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "tag.gpgSign=false", "tag", "-a", "integrated", "-m", "pin", f.ref.HeadCommit)
				target = "refs/tags/integrated"
			case "marked":
				cliWorkspaceGit(t, f.source, "tag", "integrated", f.ref.HeadCommit)
				target = "refs/tags/integrated"
			}
			rawTarget := cliWorkspaceGit(t, f.source, "rev-parse", target)
			preview, err := f.invoke(t, target, "", "", false)
			wantEligible := route != "squash"
			if (err == nil) != wantEligible || preview.Eligible != wantEligible || preview.Removed ||
				preview.LeaseRef != f.ref.Branch || preview.LeaseTip != f.ref.HeadCommit || preview.Target != target ||
				preview.TargetOID != rawTarget || preview.TargetCommit != cliWorkspaceGit(t, f.source, "rev-parse", target+"^{commit}") {
				t.Errorf("preview = %+v, %v", preview, err)
			}
			if route == "marked" {
				if preview.SnapshotOID == nil || *preview.SnapshotOID != f.ref.HeadCommit || preview.ResultKind != "uncommitted_snapshot" {
					t.Fatalf("preview lost marker: %+v", preview)
				}
			} else if preview.SnapshotOID != nil {
				t.Fatalf("unexpected snapshot marker: %v", preview.SnapshotOID)
			}
			f.assertLeaseRef(t, f.ref.HeadCommit)
			if route == "merge" {
				readOnly, err := f.invoke(t, target, f.ref.HeadCommit, rawTarget, false)
				if err != nil || readOnly.Removed {
					t.Errorf("preview with both OIDs = %+v, %v", readOnly, err)
				}
				f.assertLeaseRef(t, f.ref.HeadCommit)
			}
			out, err := f.invoke(t, target, f.ref.HeadCommit, rawTarget, true)
			if route == "squash" {
				if err == nil || out.Removed || out.Refusal != "tip_unreachable" {
					t.Errorf("squash result = %+v, %v", out, err)
				}
				f.assertLeaseRef(t, f.ref.HeadCommit)
			} else {
				if err != nil || !out.Removed {
					t.Fatalf("removal = %+v, %v", out, err)
				}
				f.assertLeaseRef(t, "")
			}
			if before != f.terminalReceipt(t) || cliWorkspaceGit(t, f.source, "rev-parse", target) != rawTarget {
				t.Fatal("removal changed the terminal receipt or target")
			}
			inspect := cobra.Command{}
			inspect.Flags().String("root", f.source, "")
			inspect.Flags().String("run-id", f.grant.Run.RunID, "")
			var data bytes.Buffer
			inspect.SetOut(&data)
			inspect.SetContext(t.Context())
			if err := runInspect(&inspect, nil, runtimepath.CaptureProcess()); err != nil || !strings.Contains(data.String(), `"terminal_confirmed":true`) {
				t.Fatalf("run inspect = %q, %v", data.String(), err)
			}
		})
	}
}

func TestAdhocResultBranchRefusals(t *testing.T) {
	recoveryCommand(t, "result-branch")
	for _, tc := range []struct{ name, reason string }{
		{"live", "run_not_settled"},
		{"held-slot", "workspace_retained"},
		{"checked-out", "branch_in_use"},
		{"rebase-in-progress", "branch_in_use"},
		{"corrupt-receipt", "terminal_evidence_unavailable"},
		{"unproven-drain", "run_not_settled"},
		{"malformed-drain", "run_not_settled"},
		{"unknown-marker", "snapshot_evidence_unavailable"},
		{"range-seal", "range_handoff_retained"},
		{"changed-tip", "lease_ref_changed"},
		{"wrong-expected-target", "integration_target_changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trailer := ""
			if tc.name == "unknown-marker" {
				trailer = "Weft-Result-Kind: unknown"
			}
			f := newResultBranchFixture(t, false, tc.name == "held-slot", trailer)
			db := f.settledBindingDB(t)
			alter := func(query string, args ...any) {
				t.Helper()
				res, err := db.Exec(query, args...)
				if err != nil {
					t.Fatal(err)
				}
				if count, err := res.RowsAffected(); err != nil || count != 1 {
					t.Fatalf("fixture mutation changed %d rows: %v", count, err)
				}
			}
			const target = "refs/tags/integrated"
			cliWorkspaceGit(t, f.source, "tag", "integrated", f.ref.HeadCommit)
			wantTip, expectedTarget := f.ref.HeadCommit, f.ref.HeadCommit
			switch tc.name {
			case "live":
				alter("UPDATE adhoc_grants SET state='active' WHERE lease_token=?", f.grant.Run.Lease.Token)
			case "checked-out":
				tree := filepath.Join(t.TempDir(), "linked")
				cliWorkspaceGit(t, f.source, "worktree", "add", tree, strings.TrimPrefix(f.ref.Branch, "refs/heads/"))
				cliWorkspaceGit(t, f.source, "worktree", "lock", tree)
			case "rebase-in-progress":
				startResultBranchRebase(t, f)
			case "corrupt-receipt":
				alter("UPDATE adhoc_operations SET receipt='{}' WHERE run_id=? AND kind='complete'", f.grant.Run.RunID)
			case "unproven-drain":
				alter("UPDATE adhoc_execution_drains SET phase='unknown' WHERE lease_token=?", f.grant.Run.Lease.Token)
			case "malformed-drain":
				alter("UPDATE adhoc_execution_drains SET drain_receipt='{}' WHERE lease_token=?", f.grant.Run.Lease.Token)
			case "range-seal":
				if err := runstate.New(filepath.Join(f.source, ".weft", "daemon.db")).Initialize(t.Context()); err != nil {
					t.Fatal(err)
				}
				seal, err := json.Marshal(runstate.RangeHandoff{Version: 1, RunID: f.grant.Run.RunID, Result: f.ref, Phase: "sealed"})
				if err != nil {
					t.Fatal(err)
				}
				alter(`INSERT INTO run_states
					(run_id,schema_version,revision,scope_id,subject_owner,subject_store,author_ref,workflow_name,workflow_version,workflow_sha256,state_json,updated_at,handoff_json)
					VALUES (?,2,1,'scope','owner','store','author','workflow','1','hash','{}','fixture',?)`, f.grant.Run.RunID, seal)
			case "changed-tip":
				cliWorkspaceGit(t, f.source, "update-ref", f.ref.Branch, f.ref.BaseCommit, f.ref.HeadCommit)
				wantTip = f.ref.BaseCommit
			case "wrong-expected-target":
				expectedTarget = f.ref.BaseCommit
			}
			out, err := f.invoke(t, target, f.ref.HeadCommit, expectedTarget, true)
			if err == nil || out.Removed || out.Refusal != tc.reason {
				t.Errorf("refusal = %+v, %v, want %s", out, err, tc.reason)
			}
			f.assertLeaseRef(t, wantTip)
		})
	}
}

func startResultBranchRebase(t *testing.T, f resultBranchFixture) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.source, "result.txt"), []byte("conflicting result\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cliWorkspaceGit(t, f.source, "add", "result.txt")
	cliWorkspaceGit(t, f.source, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-m", "conflicting history")
	onto := cliWorkspaceGit(t, f.source, "rev-parse", "HEAD")
	tree := filepath.Join(t.TempDir(), "linked")
	cliWorkspaceGit(t, f.source, "worktree", "add", tree, strings.TrimPrefix(f.ref.Branch, "refs/heads/"))
	git := exec.CommandContext(t.Context(), "git", "-C", tree, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "rebase", "--onto", onto, f.ref.BaseCommit)
	if out, err := git.CombinedOutput(); err == nil || !strings.Contains(string(out), "CONFLICT") {
		t.Fatalf("fixture should stop mid-rebase: %s (%v)", out, err)
	}
	if listing := cliWorkspaceGit(t, f.source, "worktree", "list", "--porcelain"); !strings.Contains(listing, "detached") || strings.Contains(listing, "branch "+f.ref.Branch) {
		t.Fatalf("fixture should detach the lease checkout: %s", listing)
	}
}

func TestAdhocResultBranchTransactionRaces(t *testing.T) {
	recoveryCommand(t, "result-branch")
	for _, race := range []string{"target", "lease", "symbolic-target", "checkout"} {
		t.Run(race, func(t *testing.T) {
			f := newResultBranchFixture(t, false, false, "")
			const target = "refs/tags/integrated"
			cliWorkspaceGit(t, f.source, "tag", "integrated", f.ref.HeadCommit)
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			mutate, value, operation := target, f.ref.BaseCommit, "update-ref"
			wantTip := f.ref.HeadCommit
			if race == "lease" {
				mutate, wantTip = f.ref.Branch, f.ref.BaseCommit
			}
			if race == "symbolic-target" {
				cliWorkspaceGit(t, f.source, "tag", "equivalent", f.ref.HeadCommit)
				operation, value = "symbolic-ref", "refs/tags/equivalent"
			}
			if race == "checkout" {
				operation, mutate, value = "worktree", filepath.Join(t.TempDir(), "racing-checkout"), strings.TrimPrefix(f.ref.Branch, "refs/heads/")
			}
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte(`#!/bin/sh
for arg do
	if [ "$arg" = "--stdin" ]; then
		if [ "$WEFT_FIXTURE_OPERATION" = worktree ]; then
			"$WEFT_FIXTURE_GIT" -C "$WEFT_FIXTURE_ROOT" worktree add "$WEFT_FIXTURE_REF" "$WEFT_FIXTURE_VALUE" >&2 || exit
		else
			"$WEFT_FIXTURE_GIT" -C "$WEFT_FIXTURE_ROOT" "$WEFT_FIXTURE_OPERATION" "$WEFT_FIXTURE_REF" "$WEFT_FIXTURE_VALUE" || exit
		fi
		break
	fi
done
exec "$WEFT_FIXTURE_GIT" "$@"
`), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("WEFT_FIXTURE_GIT", git)
			t.Setenv("WEFT_FIXTURE_ROOT", f.source)
			t.Setenv("WEFT_FIXTURE_OPERATION", operation)
			t.Setenv("WEFT_FIXTURE_REF", mutate)
			t.Setenv("WEFT_FIXTURE_VALUE", value)
			out, err := f.invoke(t, target, f.ref.HeadCommit, f.ref.HeadCommit, true)
			if err == nil || out.Removed {
				t.Errorf("race admitted: %+v, %v", out, err)
			}
			if race == "checkout" && out.Refusal != "branch_in_use" {
				t.Errorf("checkout race = %+v, %v", out, err)
			}
			f.assertLeaseRef(t, wantTip)
		})
	}
}
