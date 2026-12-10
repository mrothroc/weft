//go:build unix

package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

type resultRefusingBackend struct {
	trustBackend
	cause error
}

func (b *resultRefusingBackend) Complete(ctx context.Context, token string, result executor.RunResult) error {
	_ = b.trustBackend.Complete(ctx, token, result)
	return b.cause
}
func TestWorkflowResultRefusedCompleteRetains(t *testing.T) {
	f := newTrustWorkspace(t, true)
	b := &resultRefusingBackend{cause: errors.New("completion refused")}
	var ws *executor.Workspace
	e := &trustEngine{run: func(w *executor.Workspace) {
		ws = w
		trustGit(t, w.RootDir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "result")
	}}
	factory := func(string) (executor.RuntimeEngine, error) { return e, nil }
	loop := &WorkerLoop{reporter: b, provisioner: f.provider, engineFactory: factory, workflowRunner: NewWorkflowRunner(b, factory, f.provider, approvingGates())}
	err := loop.runTaskBody(withTrustFixtureGrant(context.Background(), f.lease), f.lease)
	var refused *executor.TerminalReportError
	if !errors.As(err, &refused) || !errors.Is(err, b.cause) || len(b.results) != 1 || b.results[0].WorkspaceResultRef == nil || len(b.reasons) != 0 {
		t.Fatalf("refusal lost named result or reported twice: %v results=%v fails=%v", err, b.results, b.reasons)
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatalf("refused Complete lost root: %v", err)
	}
	if err := executor.ValidateWorkspaceResultRef(context.Background(), b.results[0].WorkspaceResultRef); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.provider.Cleanup(context.Background(), ws) })
}
func TestWorkflowResultRecoveryRetains(t *testing.T) {
	for _, fault := range []string{"dirty", "detached", "moved_ref", "missing_record", "wrong_common", "unreadable_base", "unreadable_head", "ancestry"} {
		t.Run(fault, func(t *testing.T) {
			f := newTrustWorkspace(t, true)
			b := &trustBackend{}
			var ws *executor.Workspace
			e := &trustEngine{run: func(w *executor.Workspace) {
				ws = w
				switch fault {
				case "dirty":
					if err := os.WriteFile(filepath.Join(w.RootDir, "answer.txt"), []byte("dirty"), 0600); err != nil {
						t.Fatal(err)
					}
				case "detached":
					trustGit(t, w.RootDir, "checkout", "--detach")
				case "moved_ref":
					if err := os.WriteFile(filepath.Join(w.RootDir, "answer.txt"), []byte("moved"), 0600); err != nil {
						t.Fatal(err)
					}
					trustGit(t, w.RootDir, "add", "answer.txt")
					trustCommit(t, w.RootDir, "result before ref movement")
					trustGit(t, w.RootDir, "update-ref", w.ManagedIdentity.Branch, w.ManagedIdentity.BaseCommit)
				case "unreadable_head":
					path := filepath.Join(w.ManagedIdentity.RepositoryCommonDir, filepath.FromSlash(w.ManagedIdentity.Branch))
					if err := os.WriteFile(path, []byte("1111111111111111111111111111111111111111\n"), 0600); err != nil {
						t.Fatal(err)
					}
				case "missing_record":
					if err := os.Remove(filepath.Join(filepath.Dir(w.RootDir), "record.json")); err != nil {
						t.Fatal(err)
					}
				case "wrong_common":
					copy := *w.ManagedIdentity
					copy.RepositoryCommonDir = t.TempDir()
					w.ManagedIdentity = &copy
				case "unreadable_base":
					common := w.ManagedIdentity.RepositoryCommonDir
					base := w.ManagedIdentity.BaseCommit
					object := filepath.Join(common, "objects", base[:2], base[2:])
					if err := os.Rename(object, object+".hidden"); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Rename(object+".hidden", object) })
				case "ancestry":
					tree := trustGit(t, w.RootDir, "rev-parse", "HEAD^{tree}")
					head := trustGit(t, w.RootDir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit-tree", tree, "-m", "unrelated")
					trustGit(t, w.RootDir, "reset", "--hard", head)
				}
			}}
			err := trustRun(t, f, b, e, f.provider, approvingGates())
			var recovery *executor.WorkspaceResultRecoveryError
			if !errors.As(err, &recovery) || len(b.results) != 0 || len(b.reasons) != 0 || trustHasState(b.states, "delivered") {
				t.Fatalf("%s did not hold before Complete/entry, or fallback destroyed it: err=%v complete=%v fail=%v states=%v", fault, err, b.results, b.reasons, b.states)
			}
			if _, err := os.Stat(ws.RootDir); err != nil {
				t.Fatalf("%s lost recovery root: %v", fault, err)
			}
		})
	}
}

func TestWorkerCompleteRefusalNoFallback(t *testing.T) {
	for _, verified := range []bool{true, false} {
		name := "unknown"
		cause := error(errors.New("completion refused"))
		if verified {
			name, cause = "rejected", daemonproto.DecodeWorkerCompleteDeliveryError(daemonproto.EncodeWorkerCompleteRefusal("invalid_evidence"))
		}
		t.Run(name, func(t *testing.T) {
			original := rrLease("task-completion", "lease-completion")
			original.Workflow = &executor.WorkflowSpec{ProcessYAML: trustWorkflow}
			b := &resultRefusingBackend{cause: cause}
			factory := func(string) (executor.RuntimeEngine, error) { return &trustEngine{}, nil }
			loop := newTestWorkerLoop(nil, b, nil, factory, &wfMockProvisioner{rootDir: t.TempDir()}, approvingGates(), WorkerIdentity{}, 1, 0, 0)
			lease, h, err := loop.captureExecution(t.Context(), &original, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer loop.retireExecution(h)
			err = loop.executionLoop(h).runTaskBody(h.Context(), lease)
			var unknown *executor.TerminalReportError
			var unsubmitted interface{ TerminalReportUnsubmitted() bool }
			if errors.As(err, &unknown) == verified || errors.As(err, &unsubmitted) != verified {
				t.Fatalf("delivery classification: got %T %v, verified=%t", err, err, verified)
			}
			if len(b.results) != 1 || len(b.reasons) != 0 || len(b.escalateCalls) != 0 {
				t.Fatalf("terminal calls: complete=%d fail=%d escalate=%d", len(b.results), len(b.reasons), len(b.escalateCalls))
			}
			notified := 0
			loop.SetTerminalRejectionObserver(func(task, reason string) error {
				notified++
				if task != original.TaskID || reason != "invalid_evidence" {
					t.Errorf("escalation got %q, %q", task, reason)
				}
				return nil
			})
			if err := loop.observeTerminalReport(original.TaskID, err); err != nil {
				t.Fatal(err)
			}
			if (notified == 1) != verified {
				t.Fatalf("operator escalations = %d, verified=%t", notified, verified)
			}
		})
	}
}
