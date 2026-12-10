package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

func runDesignFeedbackWitness(t *testing.T, requireFeedback, abort bool, legacy ...bool) {
	t.Helper()
	if !executor.ArtifactPlatformSupported {
		t.Skip("artifact collection requires Linux or Darwin")
	}

	f := newCoordFixture(t)
	if len(legacy) > 0 && legacy[0] {
		call := f.adapter.Call
		f.adapter.Call = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			result, err := call(ctx, method, raw)
			if err == nil && method == daemonproto.MethodArtifactHookContract {
				contract, e := daemonproto.DecodeArtifactHookContract(result)
				if e != nil {
					return nil, e
				}
				extensions := contract.Extensions[:0]
				for _, extension := range contract.Extensions {
					if extension != "artifact-findings-v1" {
						extensions = append(extensions, extension)
					}
				}
				contract.Extensions = extensions
				return json.Marshal(contract)
			}
			return result, err
		}
	}
	ctx := context.Background()
	raw := sdlccontract.MustRead("software-engineering")
	if err := os.Remove(filepath.Join(f.root, ".weft", "process.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, ".weft", "workflows"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, ".weft", "workflows", "default.yaml"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	f.reserve(t)
	if err := f.adapter.Activate(ctx); err != nil {
		t.Fatal(err)
	}
	def, err := process.ParseProcessYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	g := f.adapter.Grant
	b := f.adapter.Binding
	writer, err := runstate.NewAdhocWriter(ctx, runstate.New(filepath.Join(f.root, ".weft", "daemon.db")), f.host, g, &b, executor.RunStateWorkflow{Name: def.Name, Version: def.Version, SHA256: executor.ArtifactDigest(string(raw))}, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	var prompts []string
	factory := func(string) (executor.RuntimeEngine, error) {
		return executor.NewExecutorEngine(func(ctx context.Context, lease executor.TaskLease, root string) (<-chan executor.AdapterEvent, error) {
			calls++
			var quest iexecutor.Quest
			if err := json.Unmarshal(lease.TaskSpec, &quest); err != nil {
				t.Fatal(err)
			}
			prompt := cliexec.BuildQuestPrompt(&quest)
			prompts = append(prompts, prompt)
			if abort {
				return nil, &executor.EscalationError{Question: "Choose the next action"}
			}
			repair := calls > 1
			if repair && (lease.StageExecution.Session.Resume == nil || lease.StageExecution.Session.Resume.SessionID != "author-session") {
				t.Error("revision did not resume the author session")
			}
			if repair && requireFeedback {
				for _, want := range []string{"MEDIUM", "proposed_solution is missing alternatives_considered or it is empty", "implementation_plan is missing phases or it is empty"} {
					if !strings.Contains(prompt, want) {
						t.Errorf("visit-2 engine input dropped %q: %s", want, prompt)
						repair = false
					}
				}
			}
			if repair && requireFeedback {
				rows, e := f.store.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: f.task})
				if e != nil {
					t.Fatal(e)
				}
				actual := renderedReviewFindings(t, prompt)
				compared := 0
				for _, row := range rows {
					if row.Verdict != "needs_revision" {
						continue
					}
					var expected []iexecutor.GateFinding
					if e := json.Unmarshal([]byte(row.FindingsJSON), &expected); e != nil {
						t.Fatal(e)
					}
					for _, finding := range expected {
						compared++
						found := false
						for _, got := range actual {
							if got.Message == finding.Message && got.Severity == finding.Severity {
								found = true
							}
						}
						if !found {
							t.Errorf("engine feedback differs from persisted finding: %+v actual=%+v", finding, actual)
							repair = false
						}
					}
				}
				if compared == 0 {
					t.Fatal("fixture did not persist structural rejection findings")
				}
			}
			if calls > 2 {
				return nil, errors.New("feedback repair did not converge")
			}
			for _, out := range def.States["needs_design"].Outputs {
				content := "Reasoned artifact content with objective verification."
				if repair && out.Name == "proposed_solution" {
					content += "<alternatives_considered>Reuse the existing boundary.</alternatives_considered>"
				}
				if repair && out.Name == "implementation_plan" {
					content += "<phases>Write the negative control, then repair the boundary.</phases>"
				}
				if err := os.WriteFile(filepath.Join(root, out.Path), []byte(content), 0600); err != nil {
					return nil, err
				}
			}

			session := lease.StageExecution.Session
			events := make(chan executor.AdapterEvent, 2)
			events <- executor.AdapterEvent{Type: "native_session", Session: &executor.AffinitySession{Engine: lease.RequiredEngine, SessionID: "author-session", Principal: session.Principal, PortabilityScope: session.PortabilityScope}}
			events <- executor.AdapterEvent{Type: "complete"}
			close(events)
			return events, nil
		}), nil
	}
	reporter := f.host.NewReporter(g, func(string, string) bool { return true })
	runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{ExecutionSettingsVersion: 1, RunStates: writer, Artifacts: taskcoord.ArtifactHooks{Adapter: f.adapter, Declared: func(context.Context) error { return nil }}, Reporter: reporter, Provisioner: artifactStageProvider{root: t.TempDir()}, EngineFactory: factory})
	lease := executor.TaskLease{LeaseTimeout: g.TTL, Run: g.Run, LeaseToken: g.Run.Lease.Token, LeaseGeneration: g.Run.Lease.Generation, ExecutionID: g.OwnerID, TaskID: f.task, RequiredEngine: "fixture", TaskSpec: json.RawMessage(`{"task":{"title":"fixture"}}`), Workflow: &executor.WorkflowSpec{ProcessYAML: string(raw), StartState: "needs_design", TargetState: "design_ready"}, Contract: executor.TaskContract{ExecutionSettingsVersion: 1, RevisionBudget: 2, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "codex", Model: "fixture-model"}}}}
	_, err = runner.RunOnce(ctx, worker.RunInput{Lease: lease, Authority: f.host.Authority(g), RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
	var handled *executor.HandledRunError
	if err != nil && !errors.As(err, &handled) {
		t.Fatal(err)
	}
	state, err := writer.Load(ctx, g.Run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if abort {
		if len(state.StageVisits) != 1 || state.StageVisits[0].Status != "aborted" {
			t.Fatalf("terminal run retained in-flight visit: %+v", state.StageVisits)
		}
		return
	}
	if calls != 2 || len(prompts) != 2 {
		t.Fatalf("want one author revision, calls=%d", calls)
	}
	if prompts[0] == prompts[1] {
		t.Error("hook revision sent byte-identical native input")
	}

	saved, err := f.store.GetDesignByTaskID(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || saved.Author != b.ActorID || saved.Author == g.OwnerID {
		t.Fatalf("executing binding was not the author: calls=%d design=%+v grant=%s", calls, saved, g.OwnerID)
	}
	reviews, err := f.store.ListReviewResults(ctx, storage.ReviewResultFilter{TaskID: f.task})
	if err != nil || len(reviews) == 0 {
		t.Fatalf("runner did not record review: %v", err)
	}
	task, err := f.store.GetTask(ctx, f.task)
	if err != nil || string(task.Status) != "design_ready" {
		t.Fatalf("repair did not reach design_ready: %+v %v", task, err)
	}
	state, err = writer.Load(ctx, g.Run.RunID)
	if err != nil || len(state.StageVisits) != 2 || state.StageVisits[0].Status != "complete" || !strings.Contains(state.StageVisits[0].Output.Content, "artifact_receipt") {
		t.Fatalf("completed visit acknowledgment absent: %+v %v", state, err)
	}
}

func TestDesignHookRevisionFeedback(t *testing.T) {
	t.Parallel()
	runDesignFeedbackWitness(t, true, false)
}
func TestDesignHookRevisionInputChanges(t *testing.T) {
	t.Parallel()
	runDesignFeedbackWitness(t, false, false)
}
func TestDesignTerminalVisitClosed(t *testing.T) {
	t.Parallel()
	runDesignFeedbackWitness(t, false, true)
}

// The common renderer's body is compact JSON; do not accept a message merely
// appearing elsewhere in the task prose as proof of typed feedback delivery.
func renderedReviewFindings(t *testing.T, prompt string) []iexecutor.GateFinding {
	t.Helper()
	for _, line := range strings.Split(prompt, "\n") {
		var body struct {
			Revision *iexecutor.RevisionInfo `json:"revision"`
		}
		if json.Unmarshal([]byte(line), &body) == nil && body.Revision != nil {
			return body.Revision.Findings
		}
	}
	t.Error("no rendered structured revision data in engine prompt")
	return nil
}

func TestDesignHookLegacyRevisionInputChanges(t *testing.T) {
	t.Parallel()
	runDesignFeedbackWitness(t, false, false, true)
}
