//go:build unix

package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type guardTestProvisioner struct {
	ws    *executor.Workspace
	cause error
}

func (p guardTestProvisioner) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return p.ws, p.cause
}
func (guardTestProvisioner) Cleanup(context.Context, *executor.Workspace) error { return nil }

type guardFailureBackend struct {
	trustBackend
	refusal error
}

func (b *guardFailureBackend) Fail(ctx context.Context, token, reason string) error {
	_ = b.trustBackend.Fail(ctx, token, reason)
	return b.refusal
}
func TestWorkflowWorkspaceGuardFailures(t *testing.T) {
	for _, kind := range []string{"nil_error", "partial_error", "nil_success", "blank_success"} {
		for _, refused := range []bool{false, true} {
			label := "accepted"
			if refused {
				label = "refused"
			}
			t.Run(kind+"/"+label, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				cause := errors.New("provision refused")
				refusal := errors.New("terminal refused")
				p := guardTestProvisioner{}
				switch kind {
				case "nil_error":
					p.cause = cause
				case "partial_error":
					p.ws = &executor.Workspace{RootDir: t.TempDir()}
					p.cause = cause
				case "blank_success":
					p.ws = &executor.Workspace{RootDir: "  "}
				}
				b := &guardFailureBackend{}
				if refused {
					b.refusal = refusal
				}
				e := &trustEngine{}
				factory := func(string) (executor.RuntimeEngine, error) { return e, nil }
				lease := &executor.TaskLease{TaskID: "guard-fixture", LeaseToken: "guard-token", LeaseGeneration: "1", RequiredEngine: "fixture", Workflow: &executor.WorkflowSpec{ProcessYAML: trustWorkflow}}
				w := &WorkerLoop{reporter: b, provisioner: p, engineFactory: factory, workflowRunner: NewWorkflowRunner(b, factory, p, approvingGates())}
				err := w.runTaskBody(context.Background(), lease)
				var workspace *executor.WorkspaceProvisionError
				if !errors.As(err, &workspace) || e.calls != 0 || len(b.reasons) != 1 || !strings.HasPrefix(b.reasons[0], "WORKSPACE_FAILURE:") || len(b.results) != 0 {
					t.Fatalf("%s class/report/admission wrong: err=%v calls=%d reasons=%v", kind, err, e.calls, b.reasons)
				}
				if p.cause != nil && !errors.Is(err, cause) {
					t.Fatalf("original provision cause lost: %v", err)
				}
				if refused {
					var terminal *executor.TerminalReportError
					if !errors.As(err, &terminal) || !errors.Is(err, refusal) {
						t.Fatalf("terminal refusal lost: %v", err)
					}
				} else {
					var handled *executor.HandledRunError
					if !errors.As(err, &handled) {
						t.Fatalf("handled outcome lost: %v", err)
					}
				}
			})
		}
	}
}
func TestWorkflowWorkspaceGuardBeforeRevision(t *testing.T) {
	f := newTrustWorkspace(t, true)
	f.lease.Contract.RevisionBudget = 1
	f.lease.Workflow.ProcessYAML += "gates:\n  fixture_gate: {}\ngate_bindings:\n - transition: {from: working, to: delivered}\n   gate: fixture_gate\n"
	b := &trustBackend{}
	var root string
	e := &trustEngine{run: func(ws *executor.Workspace) { root = ws.RootDir }}
	gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		if err := os.Remove(filepath.Join(root, ".git")); err != nil {
			t.Fatal(err)
		}
		return &gate.RunResult{Accepted: false, Violations: []gate.Violation{{Type: "fixture", Description: "retry"}}}, nil
	}}
	err := trustRun(t, f, b, e, f.provider, gates)
	var workspace *executor.WorkspaceProvisionError
	if !errors.As(err, &workspace) || e.calls != 1 || len(b.results) != 0 || len(b.reasons) != 1 || !strings.HasPrefix(b.reasons[0], "WORKSPACE_FAILURE:") {
		t.Fatalf("invalidated checkout reached revision: calls=%d err=%v reasons=%v", e.calls, err, b.reasons)
	}
}

type missingRecordGuardProvider struct {
	executor.LeaseWorkspaceProvisioner
}

func (p missingRecordGuardProvider) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.LeaseWorkspaceProvisioner.Provision(ctx, opts)
	if err != nil {
		return ws, err
	}
	return ws, os.Remove(filepath.Join(filepath.Dir(ws.RootDir), "record.json"))
}
func TestWorkflowWorkspaceGuardScopedMissingIdentity(t *testing.T) {
	f := newTrustWorkspace(t, true)
	ref := executor.ProvisionOptsFromLease(*f.lease).Lease
	p := &leaseWorkspaceProvisioner{provider: missingRecordGuardProvider{f.provider}, handle: &LeaseHandle{binding: executor.LeaseBinding{Lease: ref, TaskID: f.lease.TaskID}}}
	ws, err := p.Provision(context.Background(), executor.ProvisionOptsFromLease(*f.lease))
	if err == nil || ws == nil {
		t.Fatalf("scoped wrapper admitted missing record identity: ws=%v err=%v", ws, err)
	}
}
