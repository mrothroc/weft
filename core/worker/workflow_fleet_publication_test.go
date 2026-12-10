//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type fleetWorkflowFixture struct {
	lease    *executor.TaskLease
	provider executor.LeaseWorkspaceProvisioner
	results  string
	checkout string
}

// newFleetWorkflowFixture admits a workflow lease whose Git inputs reach the
// provisioner only through TaskLease.FleetGit.
func newFleetWorkflowFixture(t *testing.T, beforeAdapter ...func(*testing.T)) fleetWorkflowFixture {
	t.Helper()
	f := newTrustWorkspace(t, true)
	root := t.TempDir()
	source, results := filepath.Join(root, "source.git"), filepath.Join(root, "results.git")
	trustGit(t, root, "init", "-q", "--bare", source)
	trustGit(t, root, "init", "-q", "--bare", results)
	trustGit(t, f.repo, "push", "-q", source, "HEAD:refs/heads/source")
	run := f.lease.Run
	f.lease.Contract.RepoURL = ""
	f.lease.FleetGit = &executor.FleetGitDescriptor{
		RepositoryID: "project", SourceEndpointID: "source", SourceRef: "refs/heads/source", BaseOID: f.base,
		ResultEndpointID: "results", ResultRef: fmt.Sprintf("refs/heads/weft/results/%s/attempt-%d-g%s", run.RunID, run.Attempt, run.Lease.Generation),
	}
	fileURL := func(path string) string { return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String() }
	for _, hook := range beforeAdapter {
		hook(t)
	}
	provider, err := executor.NewFleetGitWorktreeProvisioner(filepath.Join(root, "workspaces"), executor.FleetGitConfig{
		CacheRoot: filepath.Join(root, "cache"),
		Endpoints: map[string]string{"source": fileURL(source), "results": fileURL(results)},
		Transfer: executor.FleetGitTransferConfig{
			TransferTimeout: 10 * time.Second, VerifyTimeout: 5 * time.Second, Attempts: 2,
			OperationTimeout: 30 * time.Second, RetryBackoff: time.Millisecond,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	scoped, err := provider.ScopeManagedLease(run.Lease, time.Second, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	f.lease.Run = run
	return fleetWorkflowFixture{lease: f.lease, provider: scoped, results: results, checkout: f.repo}
}

func (f fleetWorkflowFixture) run(t *testing.T, b *trustBackend, e *trustEngine, gates ...executor.GateRunnerIface) error {
	t.Helper()
	runner := executor.GateRunnerIface(approvingGates())
	if len(gates) == 1 {
		runner = gates[0]
	}
	ctx := executor.WithAttemptDrain(withTrustFixtureGrant(t.Context(), f.lease))
	drain := executor.AttemptDrainFromContext(ctx)
	const nonce = "fleet-workflow-engine"
	if err := drain.Register(ctx, nonce); err != nil {
		t.Fatal(err)
	}
	if err := drain.Finished(ctx, execproc.ProcessEvidence{Nonce: nonce, DrainKnown: true, Joined: true}); err != nil {
		t.Fatal(err)
	}
	factory := func(string) (executor.RuntimeEngine, error) { return e, nil }
	loop := &WorkerLoop{reporter: b, provisioner: f.provider, engineFactory: factory, workflowRunner: NewWorkflowRunner(b, factory, f.provider, runner)}
	return loop.runTaskBody(ctx, f.lease)
}

func committingTrustEngine(t *testing.T, ws **executor.Workspace, head *string) *trustEngine {
	calls := 0
	return &trustEngine{run: func(w *executor.Workspace) {
		*ws = w
		calls++
		if err := os.WriteFile(filepath.Join(w.RootDir, "answer.txt"), []byte(fmt.Sprintf("fleet %d\n", calls)), 0600); err != nil {
			t.Fatal(err)
		}
		trustGit(t, w.RootDir, "add", "answer.txt")
		trustCommit(t, w.RootDir, "fleet result")
		*head = trustGit(t, w.RootDir, "rev-parse", "HEAD")
	}}
}

func TestWorkflowFleetPublishesResult(t *testing.T) {
	f := newFleetWorkflowFixture(t)
	b := &trustBackend{}
	var ws *executor.Workspace
	var head string
	err := f.run(t, b, committingTrustEngine(t, &ws, &head))
	if err != nil || len(b.results) != 1 || len(b.reasons) != 0 {
		t.Fatalf("fleet workflow did not complete once: err=%v completes=%d fails=%v", err, len(b.results), b.reasons)
	}
	d := f.lease.FleetGit
	want := executor.FleetGitResultRef{RepositoryID: d.RepositoryID, ResultEndpointID: d.ResultEndpointID, Ref: d.ResultRef, HeadOID: head, BaseOID: d.BaseOID}
	if got := b.results[0].FleetResult; got == nil || *got != want {
		t.Fatalf("workflow Complete fleet result=%+v want %+v", got, want)
	}
	if remote := trustGit(t, f.results, "rev-parse", d.ResultRef); remote != head {
		t.Fatalf("result endpoint ref=%s want %s", remote, head)
	}
}

func TestWorkflowFleetPublicationRefusalFails(t *testing.T) {
	f := newFleetWorkflowFixture(t)
	d := f.lease.FleetGit
	// The reserved ref already exists, so this run cannot create it.
	trustGit(t, f.checkout, "push", "-q", f.results, d.BaseOID+":"+d.ResultRef)
	b := &trustBackend{}
	var ws *executor.Workspace
	var head string
	err := f.run(t, b, committingTrustEngine(t, &ws, &head))
	var handled *executor.HandledRunError
	if len(b.results) != 0 || len(b.reasons) != 1 || !errors.As(err, &handled) {
		t.Fatalf("definite publication failure: err=%v completes=%d fails=%v", err, len(b.results), b.reasons)
	}
	if want := executor.FleetGitResultRefRefused + ": push"; b.reasons[0] != want {
		t.Fatalf("workflow Fail reason=%q want %q", b.reasons[0], want)
	}
	var typed *executor.FleetGitError
	if !errors.As(err, &typed) || typed.Code != executor.FleetGitResultRefRefused {
		t.Fatalf("accepted Fail lost its typed cause: %v", err)
	}
	if remote := trustGit(t, f.results, "rev-parse", d.ResultRef); remote != d.BaseOID || strings.Contains(remote, head) {
		t.Fatalf("refused publication moved the existing ref: %s", remote)
	}
	if _, statErr := os.Stat(ws.RootDir); !os.IsNotExist(statErr) {
		t.Fatalf("definite Fail did not release the workspace: %v", statErr)
	}
}

const fleetGatedWorkflow = `process: {name: fleet-gated}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: delivered, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [delivered]}
gate_bindings:
 - transition: {from: working, to: delivered}
   gate: inspect
`

// A run whose gate never passes must publish nothing: the reserved ref is the
// coordinator's evidence of an accepted result.
func TestWorkflowFleetGateRejectionPublishesNothing(t *testing.T) {
	f := newFleetWorkflowFixture(t)
	f.lease.Workflow.ProcessYAML = fleetGatedWorkflow
	f.lease.Contract.GateNames = []string{"inspect"}
	f.lease.Contract.RevisionBudget = 1
	rejecting := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return rejectResult(names[0], "not accepted"), nil
	}}
	b := &trustBackend{}
	var ws *executor.Workspace
	var head string
	err := f.run(t, b, committingTrustEngine(t, &ws, &head), rejecting)
	if len(rejecting.calls) == 0 || len(b.results) != 0 || len(b.escalateCalls)+len(b.reasons) == 0 {
		t.Fatalf("gate rejection did not end without Complete: err=%v gates=%v completes=%d fails=%v escalations=%d", err, rejecting.calls, len(b.results), b.reasons, len(b.escalateCalls))
	}
	if refs := trustGit(t, f.results, "for-each-ref", "--format=%(refname)"); refs != "" {
		t.Fatalf("gate-rejected run published %q", refs)
	}
}

// A gate-only resume on a fleet worker has no lease Git binding, so it must
// retain rather than Complete an unpublished result.
func TestCheckpointResumeOnFleetWorkerRetains(t *testing.T) {
	f := newFleetWorkflowFixture(t)
	loop := &WorkerLoop{provisioner: f.provider}
	ref, err := loop.checkpointWorkspaceResult(t.Context(), &executor.GateCheckpoint{TaskID: "fleet-resume", WorkspacePath: t.TempDir()})
	var recovery *executor.WorkspaceResultRecoveryError
	if ref != nil || !errors.As(err, &recovery) || !errors.Is(err, executor.ErrFleetResultUnpublished) {
		t.Fatalf("fleet resume did not retain: ref=%+v err=%v", ref, err)
	}
}

// Both faults leave the same remote ref. Only a successful create followed
// by an unreadable verification can leave a trustworthy local create receipt.
func TestWorkflowCheckpointReconcilesFleetPublication(t *testing.T) {
	for _, tc := range []struct {
		name, phase string
		script      string
	}{
		{
			name: "create_receipt", phase: "verify",
			script: `for arg do
    if [ "$arg" = push ]; then
        "$git" "$@" || exit $?
        touch "$drop"
        exit 0
    fi
    if [ "$arg" = ls-remote ] && [ -f "$drop" ]; then exit 1; fi
done`,
		},
		{
			name: "lost_create_reply", phase: "push",
			script: `for arg do
    [ "$arg" = push ] || continue
    "$git" "$@" >/dev/null || exit $?
    exit 1
done`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			drop := filepath.Join(dir, "drop-verify")
			f := newFleetWorkflowFixture(t, func(t *testing.T) {
				installFleetWorkflowGitFault(t, dir, drop, tc.script)
			})
			var ws *executor.Workspace
			var head string
			b := &trustBackend{}
			engine := committingTrustEngine(t, &ws, &head)
			err := f.run(t, b, engine)
			var gitErr *executor.FleetGitError
			var recovery *executor.WorkspaceResultRecoveryError
			if !errors.As(err, &recovery) || !errors.As(err, &gitErr) || gitErr.Code != executor.FleetGitPushUnconfirmed || gitErr.Phase != tc.phase ||
				len(b.results)+len(b.reasons)+len(b.escalateCalls) != 0 {
				t.Fatalf("fault did not leave an unreported publication: err=%v completes=%d fails=%v escalations=%d", err, len(b.results), b.reasons, len(b.escalateCalls))
			}
			d := *f.lease.FleetGit
			if got := trustGit(t, f.results, "rev-parse", d.ResultRef); got != head {
				t.Fatalf("fixture did not create the intended ref: %s", got)
			}
			if err := os.Remove(drop); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}

			// Gate-only settlement has the checkpoint and the configured
			// provisioner. It receives neither the lease descriptor nor the
			// original Workspace object.
			cp := &executor.GateCheckpoint{
				TaskID: f.lease.TaskID, LeaseToken: f.lease.LeaseToken,
				LeaseGeneration: f.lease.LeaseGeneration, WorkspacePath: ws.RootDir,
			}
			resumed := &trustBackend{}
			loop := &WorkerLoop{
				reporter: resumed, provisioner: f.provider,
				leaseWorkspace: &leaseWorkspaceProvisioner{provider: f.provider},
			}
			if err := executor.CheckCheckpointExternalEffects(t.Context(), cp, true); err != nil {
				t.Fatalf("publication uncertainty contaminated the settled engine observation: %v", err)
			}
			err = loop.settleCheckpointGates(t.Context(), cp, nil, false, false)
			if tc.phase == "verify" {
				if err != nil || len(resumed.results) != 1 || len(resumed.reasons)+len(resumed.escalateCalls) != 0 {
					t.Fatalf("checkpoint failed to adopt equal ref with a create receipt: err=%v completes=%d fails=%v", err, len(resumed.results), resumed.reasons)
				}
				want := executor.FleetGitResultRef{RepositoryID: d.RepositoryID, ResultEndpointID: d.ResultEndpointID, Ref: d.ResultRef, HeadOID: head, BaseOID: d.BaseOID}
				if got := resumed.results[0].FleetResult; got == nil || *got != want {
					t.Errorf("checkpoint Complete fleet result = %+v, want %+v", got, want)
				}
			} else {
				if len(resumed.results)+len(resumed.reasons)+len(resumed.escalateCalls) != 0 || !errors.As(err, &recovery) {
					t.Fatalf("checkpoint accepted equal ref without a create receipt: err=%v completes=%d fails=%v", err, len(resumed.results), resumed.reasons)
				}
				record, readErr := os.ReadFile(filepath.Join(filepath.Dir(cp.WorkspacePath), "record.json"))
				if readErr != nil {
					t.Fatal(readErr)
				}
				var retained struct {
					RetentionReason string `json:"fleet_retention_reason"`
				}
				if err := json.Unmarshal(record, &retained); err != nil {
					t.Fatal(err)
				}
				if retained.RetentionReason != "git_publication_unconfirmed" || errors.Is(err, executor.ErrFleetResultUnpublished) {
					t.Errorf("checkpoint did not classify persisted unconfirmed publication: err=%v reason=%q", err, retained.RetentionReason)
				}
				if _, err := os.Stat(cp.WorkspacePath); err != nil {
					t.Errorf("unconfirmed publication lost its recovery tree: %v", err)
				}
			}
			if engine.calls != 1 {
				t.Errorf("checkpoint reopened the engine: calls=%d", engine.calls)
			}
			attempts, err := os.ReadFile(filepath.Join(dir, "pushes"))
			if err != nil || string(attempts) != "push\n" {
				t.Errorf("checkpoint retried the publication write: attempts=%q err=%v", attempts, err)
			}
			if got := trustGit(t, f.results, "rev-parse", d.ResultRef); got != head {
				t.Errorf("reconciliation changed the remote ref: %s", got)
			}
		})
	}
}

func installFleetWorkflowGitFault(t *testing.T, dir, drop, fault string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ngit=" + strconv.Quote(git) + "\ndrop=" + strconv.Quote(drop) +
		"\nfor arg do\n    if [ \"$arg\" = push ]; then echo push >> " + strconv.Quote(filepath.Join(dir, "pushes")) + "; break; fi\ndone\n" +
		fault + "\nexec \"$git\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Simulate losing the worker between selection of a definite publication
// failure and the outer worker's Fail report. An absent ref alone would not
// be enough to select this path on replay.
func TestWorkflowCheckpointReconcilesDefiniteFailure(t *testing.T) {
	dir := t.TempDir()
	f := newFleetWorkflowFixture(t, func(t *testing.T) {
		installFleetWorkflowGitFault(t, dir, filepath.Join(dir, "drop-verify"), `for arg do
    if [ "$arg" = push ]; then exit 1; fi
done`)
	})
	var ws *executor.Workspace
	var head string
	initial := &trustBackend{}
	engine := committingTrustEngine(t, &ws, &head)
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	runner := NewWorkflowRunner(initial, factory, f.provider, approvingGates())
	ctx := withTrustFixtureGrant(t.Context(), f.lease)
	err := runner.RunWorkflow(ctx, f.lease)
	var publication *executor.FleetGitPublicationError
	if !errors.As(err, &publication) || publication.Err.Code != executor.FleetGitPushFailed ||
		len(initial.results)+len(initial.reasons)+len(initial.escalateCalls) != 0 {
		t.Fatalf("fixture did not stop before reporting the definite failure: err=%v completes=%d fails=%v", err, len(initial.results), initial.reasons)
	}
	cp := &executor.GateCheckpoint{
		TaskID: f.lease.TaskID, LeaseToken: f.lease.LeaseToken,
		LeaseGeneration: f.lease.LeaseGeneration, WorkspacePath: ws.RootDir,
	}
	resumed := &trustBackend{}
	loop := &WorkerLoop{
		reporter: resumed, provisioner: f.provider,
		leaseWorkspace: &leaseWorkspaceProvisioner{provider: f.provider},
	}
	err = loop.settleCheckpointGates(t.Context(), cp, nil, false, false)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || len(resumed.reasons) != 1 || resumed.reasons[0] != publication.Reason() ||
		len(resumed.results)+len(resumed.escalateCalls) != 0 {
		t.Errorf("absent ref with a definite prior failure did not report the typed Fail: err=%v completes=%d fails=%v",
			err, len(resumed.results), resumed.reasons)
	}
	attempts, err := os.ReadFile(filepath.Join(dir, "pushes"))
	if err != nil || string(attempts) != "push\n" {
		t.Errorf("checkpoint retried a definite publication failure: attempts=%q err=%v", attempts, err)
	}
	if refs := trustGit(t, f.results, "for-each-ref", "--format=%(refname)"); refs != "" {
		t.Errorf("reconciliation created a ref after a definite failure: %s", refs)
	}
}
