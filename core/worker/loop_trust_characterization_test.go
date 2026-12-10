//go:build unix

package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// Keep the factory capability through per-acquisition scoping; otherwise this
// fixture would accidentally characterize the unmanaged branch.
type poolTrustFault struct {
	executor.LeaseWorkspaceProvisioner
	fault    string
	material *poolTrustMaterial
}
type poolTrustMaterial struct {
	root   string
	marker []byte
}

func (p poolTrustFault) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, now time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, cadence, now)
	if err != nil {
		return nil, err
	}
	p.LeaseWorkspaceProvisioner = scoped
	return p, nil
}
func (p poolTrustFault) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.LeaseWorkspaceProvisioner.Provision(ctx, opts)
	if err != nil {
		return ws, err
	}
	p.material.root = ws.RootDir
	if p.fault == "partial" {
		return ws, errors.New("partially allocated workspace refused")
	}
	if p.fault == "invalid" {
		p.material.marker, err = os.ReadFile(filepath.Join(ws.RootDir, ".git"))
		if err == nil {
			err = os.Remove(filepath.Join(ws.RootDir, ".git"))
		}
	}
	return ws, err
}

func TestWorkerLoopTrustCharacterization(t *testing.T) {
	for _, fault := range []string{"result", "partial", "invalid", "unreachable", "unavailable", "unavailable_default", "gate_error"} {
		for _, override := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/runtime_override_%t", fault, override), func(t *testing.T) {
				f := newTrustWorkspace(t, override)
				f.lease.LeaseTimeout = 5 * time.Minute
				f.lease.Workflow.ProcessYAML = poolEffectWorkflow
				material := &poolTrustMaterial{}
				provider := poolTrustFault{LeaseWorkspaceProvisioner: f.provider, fault: fault, material: material}
				b := &poolEffectBackend{lease: f.lease, polled: make(chan struct{})}
				var root, branch, head string
				engine := &trustEngine{run: func(ws *executor.Workspace) {
					root = ws.RootDir
					branch = trustGit(t, root, "symbolic-ref", "HEAD")
					if err := os.WriteFile(filepath.Join(root, "answer.txt"), []byte("pool result\n"), 0600); err != nil {
						t.Error(err)
						return
					}
					trustGit(t, root, "add", "answer.txt")
					trustCommit(t, root, "pool result")
					head = trustGit(t, root, "rev-parse", "HEAD")
					if fault == "unreachable" {
						trustGit(t, f.repo, "update-ref", "-d", branch)
					}
				}}
				gates := approvingGates()
				if fault == "unavailable" || fault == "unavailable_default" || fault == "gate_error" {
					f.lease.Workflow.ProcessYAML += "   allow_unresolved: fixture evaluator absent\n"
					if fault != "unavailable_default" {
						f.lease.Workflow.ProcessYAML += "   on_unavailable: allow_if_unresolved\n"
					}
					gates = &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
						// Match the upstream trust reproduction's structured reason.
						// An unknown reason is ineligible even with an unresolved class.
						reason := "provider_unavailable"
						if fault == "gate_error" {
							reason = "fixture evaluator absent"
						}
						return nil, &gate.EvaluationError{Reason: reason, Class: gate.UnavailabilityUnresolved}
					}}
				}
				t.Cleanup(func() {
					if fault == "unreachable" && head != "" {
						trustGit(t, f.repo, "update-ref", branch, head)
					}
					if fault == "invalid" && material.root != "" && len(material.marker) > 0 {
						if _, err := os.Stat(material.root); err == nil {
							if err = os.WriteFile(filepath.Join(material.root, ".git"), material.marker, 0600); err != nil {
								t.Error(err)
							}
						}
					}
					path := material.root
					if path == "" {
						path = root
					}
					if path != "" {
						_ = f.provider.Cleanup(context.Background(), &executor.Workspace{ID: filepath.Base(filepath.Dir(path)), RootDir: path, RepoURL: f.repo})
					}
				})
				runPoolEffects(t, b, provider, engine, gates)
				ops := b.trace.snapshot()
				switch fault {
				case "gate_error", "unavailable_default", "unavailable":
					terminal, outcome, policy := "fail", "error", "none"
					switch fault {
					case "unavailable_default":
						terminal, outcome, policy = "escalate", "unavailable", "escalate"
					case "unavailable":
						terminal, outcome, policy = "escalate", "unavailable", "pass"
					}
					if engine.calls != 1 || len(b.results) != 0 || stringsCount(ops, terminal) != 1 || slices.Contains(ops, "complete") || slices.Contains(ops, "state:delivered") {
						t.Fatalf("gate failure crossed success boundary: trace=%v engine=%d", ops, engine.calls)
					}
					if len(b.records) != 1 || b.records[0].Outcome != outcome || b.records[0].PolicyAction != policy || b.records[0].Passed {
						t.Fatalf("gate failure audit=%+v", b.records)
					}
					effectBefore(t, ops, "audit:ack", terminal)
					if terminal == "escalate" {
						if slices.Contains(ops, "fail") {
							t.Fatalf("default unavailability added a Fail: %v", ops)
						}
						if _, err := os.Stat(root); err != nil {
							t.Fatalf("escalation lost inspection workspace: %v", err)
						}
					} else if slices.Contains(ops, "escalate") {
						t.Fatalf("ineligible gate error escalated: %v", ops)
					}
				case "partial", "invalid":
					if engine.calls != 0 || stringsCount(ops, "fail") != 1 || len(b.results) != 0 {
						t.Fatalf("workspace refusal crossed execution/success boundary: trace=%v engine=%d", ops, engine.calls)
					}
				case "unreachable":
					if engine.calls != 1 || len(b.results) != 0 || slices.Contains(ops, "fail") || slices.Contains(ops, "state:delivered") {
						t.Fatalf("unreachable result authorized terminal effect: %v", ops)
					}
					if _, err := os.Stat(root); err != nil {
						t.Fatalf("result recovery lost workspace: %v", err)
					}
				default:
					if engine.calls != 1 || len(b.results) != 1 {
						t.Fatalf("managed result not delivered once: engine=%d trace=%v", engine.calls, ops)
					}
					ref, ok := trustResultJSON(t, b.results[0])["workspace_result_ref"].(map[string]any)
					if !ok || ref["branch"] != branch || ref["head_commit"] != head || ref["base_commit"] != f.base {
						t.Fatalf("named result reference=%v branch=%s head=%s base=%s", ref, branch, head, f.base)
					}
					if got := trustGit(t, f.repo, "rev-parse", branch); got != head {
						t.Fatalf("result branch not retained: %s", got)
					}
					if _, err := os.Stat(root); !os.IsNotExist(err) {
						t.Fatalf("confirmed result worktree not cleaned: %v", err)
					}
				}
				if got, err := os.ReadFile(filepath.Join(f.repo, "answer.txt")); err != nil || string(got) != "base\n" {
					t.Fatalf("source checkout changed: %q %v", got, err)
				}
			})
		}
	}
}
