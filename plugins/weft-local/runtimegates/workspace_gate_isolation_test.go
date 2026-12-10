package runtimegates_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli/workergates"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
)

func isolationGit(root string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}
func isolationSource(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "pkg"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"go.mod": "module example.invalid/isolation\n\ngo 1.24\n", "pkg/a.go": "package isolation\nconst A = 0\n", "pkg/b.go": "package isolation\nconst B = 0\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "initial"}} {
		if out, err := isolationGit(root, args...); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	return root
}

type isolationEngine struct {
	file   string
	broken bool
}

func (e isolationEngine) Execute(_ context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	body := "package isolation\nconst " + strings.ToUpper(strings.TrimSuffix(filepath.Base(e.file), ".go")) + " = 1\n"
	if e.broken {
		body = "package isolation\nthis does not compile\n"
	}
	if err := os.WriteFile(filepath.Join(ws.RootDir, e.file), []byte(body), 0600); err != nil {
		return gate.StageOutput{}, err
	}
	for _, args := range [][]string{{"add", "--", e.file}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "fixture edit"}} {
		if out, err := isolationGit(ws.RootDir, args...); err != nil {
			return gate.StageOutput{}, fmt.Errorf("commit fixture edit: %w: %s", err, out)
		}
	}
	return gate.StageOutput{Stage: "execute", Data: "original engine artifact", Artifacts: []string{e.file}}, nil
}

type isolationPromptExtractor struct{}

func (isolationPromptExtractor) Extract(raw []byte) coreworker.PromptFields {
	var spec struct {
		Task struct {
			Title      string `json:"title"`
			Acceptance string `json:"acceptance"`
		} `json:"task"`
	}
	_ = json.Unmarshal(raw, &spec)
	return coreworker.PromptFields{Title: spec.Task.Title, Acceptance: spec.Task.Acceptance}
}
func (isolationPromptExtractor) Augment(raw []byte, _, _, _ string) []byte { return raw }

type isolationBarrier struct {
	mu    sync.Mutex
	count int
	ready chan struct{}
}

func (b *isolationBarrier) wait(ctx context.Context) error {
	b.mu.Lock()
	b.count++
	if b.count == 2 {
		close(b.ready)
	}
	b.mu.Unlock()
	select {
	case <-b.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type isolationObservation struct {
	root, diff, artifact     string
	verification, acceptance bool
	err                      error
}
type isolationGates struct {
	baseCommit   string
	barrier      *isolationBarrier
	once         sync.Once
	adapter      *workergates.PluginGateRunnerAdapter
	mu           sync.Mutex
	observations []isolationObservation
}

func (g *isolationGates) RunGates(ctx context.Context, _ []string, output gate.StageOutput) (*gate.RunResult, error) {
	var barrierErr error
	g.once.Do(func() { barrierErr = g.barrier.wait(ctx) })
	if barrierErr != nil {
		return nil, barrierErr
	}
	input, ok := output.Data.(coreworker.WorkflowGateInput)
	observation := isolationObservation{root: input.Root}
	if !ok || input.Root == "" {
		observation.err = fmt.Errorf("missing lease gate root: %T", output.Data)
	} else {
		observation.diff, observation.err = isolationGit(input.Root, "diff", "--name-only", g.baseCommit+"...HEAD")
		raw, _ := json.Marshal(input)
		var evidence map[string]any
		_ = json.Unmarshal(raw, &evidence)
		observation.artifact, _ = evidence["artifact"].(string)
	}
	var result *gate.RunResult
	if observation.err == nil {
		result, observation.err = g.adapter.RunGates(ctx, []string{"verification", "acceptance_check"}, output)
		if observation.err == nil && len(result.Results) == 2 {
			observation.verification = result.Results[0].Passed
			observation.acceptance = result.Results[1].Passed
		}
	}
	g.mu.Lock()
	g.observations = append(g.observations, observation)
	g.mu.Unlock()
	return result, observation.err
}

// Both worker runner paths must evaluate the tree belonging to this acquisition,
// even when another lease changes and evaluates the same source repository.
func TestManagedLeaseGateIsolationBothRunners(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GOWORK", "off")
	if runtime.GOOS == "windows" {
		t.Skip("managed worktree serialization requires unix")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip(err)
	}
	for _, runner := range []string{"workflow", "runtime"} {
		for _, fault := range []string{"build-a", "build-b", "acceptance-a", "acceptance-b"} {
			t.Run(runner+"/"+fault, func(t *testing.T) {
				source := isolationSource(t)
				baseCommit, err := isolationGit(source, "rev-parse", "HEAD")
				if err != nil {
					t.Fatal(err)
				}
				provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: filepath.Join(t.TempDir(), "managed"), SourceRoot: source})
				if err != nil {
					t.Fatal(err)
				}
				barrier := &isolationBarrier{ready: make(chan struct{})}
				var gates [2]*isolationGates
				var backends [2]*verifWorkflowBackend
				var cancels [2]context.CancelFunc
				var stopped [2]chan error
				for i, id := range []string{"a", "b"} {
					acceptance := "pkg/" + id + ".go"
					if fault == "acceptance-"+id {
						acceptance = "pkg/missing-" + id + ".go"
					}
					spec := json.RawMessage(fmt.Sprintf(`{"task":{"title":%q,"acceptance":%q}}`, id, "Update `"+acceptance+"`"))
					backend := newVerificationWorkflowBackend(spec, "lease-"+id, "task-"+id, "")
					backend.registerResp.HeartbeatInterval = time.Second
					lease := backend.leases[0]
					lease.Contract.RevisionBudget = 1
					lease.Contract.GateNames = []string{"lease-isolation"}
					if runner == "runtime" {
						lease.Workflow = nil
					} else {
						lease.Workflow = &executor.WorkflowSpec{StartState: "work", TargetState: "done", ProcessName: "isolation", ProcessYAML: `process: {name: isolation}
initial: work
states:
 - {name: work, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: work, to: [done]}
gates: {lease-isolation: {}}
gate_bindings:
 - {transition: {from: work, to: done}, gate: lease-isolation, auto: true}
`}
					}
					adapter := workergates.NewPluginGateRunnerAdapter(nil)
					adapter.RegisterLocalGate("verification", runtimegates.NewVerificationGateRunner(source))
					adapter.RegisterLocalGate("acceptance_check", runtimegates.NewAcceptanceCheckGateRunner(source))
					gates[i] = &isolationGates{baseCommit: baseCommit, barrier: barrier, adapter: adapter}
					engine := isolationEngine{file: "pkg/" + id + ".go", broken: fault == "build-"+id}
					loop := coreworker.NewWorkerLoop(backend, backend, backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, provider, gates[i], coreworker.WorkerIdentity{WorkerID: "worker-" + id, MaxParallel: 1, Engines: []string{"test-engine"}}, 1, 10*time.Millisecond, time.Second)
					loop.SetPromptContextExtractor(isolationPromptExtractor{})
					ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
					cancels[i] = cancel
					t.Cleanup(cancel)
					stopped[i] = make(chan error, 1)
					backends[i] = backend
					go func() { stopped[i] <- loop.Run(ctx) }()
				}
				for i := range backends {
					select {
					case <-backends[i].doneCh:
					case <-time.After(30 * time.Second):
						t.Fatal("runner did not reach terminal acknowledgment")
					}
				}
				for i := range cancels {
					cancels[i]()
					if err := <-stopped[i]; err != nil {
						t.Errorf("worker loop: %v", err)
					}
				}
				var roots [2]string
				for i, id := range []string{"a", "b"} {
					gates[i].mu.Lock()
					observations := append([]isolationObservation(nil), gates[i].observations...)
					gates[i].mu.Unlock()
					if len(observations) == 0 {
						t.Fatal("gate never evaluated")
					}
					first := observations[0]
					roots[i] = first.root
					if first.err != nil {
						t.Errorf("%s gate: %v", id, first.err)
						continue
					}
					if first.diff != "pkg/"+id+".go" {
						t.Errorf("%s gate saw diff %q", id, first.diff)
					}
					if first.verification != (fault != "build-"+id) || first.acceptance != (fault != "acceptance-"+id) {
						t.Errorf("%s leaked outcome: verification=%v acceptance=%v fault=%s", id, first.verification, first.acceptance, fault)
					}
					if runner == "runtime" && first.artifact != "original engine artifact" {
						t.Errorf("engine artifact lost: %q", first.artifact)
					}
				}
				if roots[0] == roots[1] || roots[0] == source || roots[1] == source {
					t.Errorf("lease gate roots not isolated: %q %q source=%q", roots[0], roots[1], source)
				}
				if status, err := isolationGit(source, "status", "--porcelain"); err != nil || status != "" {
					t.Errorf("source changed: %s %v", status, err)
				}
			})
		}
	}
}
