//go:build unix

package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	hostprocess "wefthq.dev/weft/internal/process"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/workflow"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

type attestationPrompts struct{ worker.PromptContextExtractor }

func (attestationPrompts) ObservePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error) {
	return map[string][]string{"daemon": {"execution:artifact-hooks-v1", "review:design-attestation-v1", daemonproto.ArtifactFindingIdentityCapability}}, func(context.Context) error { return nil }, nil
}

type attestationGates struct {
	rejectDesign bool
}

var resumeFinding = gate.Violation{Type: "fixture", Severity: "HIGH", Description: "Explain how the author verifies the approved revision"}

func (g attestationGates) RunGates(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	r := &gate.RunResult{Accepted: true}
	for _, n := range names {
		result := gate.GateResult{GateName: n, Passed: true}
		if g.rejectDesign && n == "design_review" {
			input, ok := output.Data.(worker.WorkflowGateInput)
			if !ok {
				return nil, fmt.Errorf("expected workflow gate input, got %T", output.Data)
			}
			artifact, ok := input.Artifact.(executor.ArtifactStageOutput)
			if !ok || artifact.Receipt.Review != "approved" || !artifact.Receipt.LifecycleAcknowledged ||
				!artifact.Receipt.LifecycleSatisfied || len(artifact.Inputs) != 1 ||
				artifact.Inputs[0].StoredRef != artifact.Receipt.StoredRef || artifact.Inputs[0].Revision == artifact.Receipt.Revision {
				return nil, fmt.Errorf("review gate did not receive an approved replacement of the pinned revision")
			}
			result.Passed = false
			result.Violations = []gate.Violation{resumeFinding}
		}
		r.Merge(result)
	}
	return r, nil
}

type designResumeTrace struct {
	request *executor.ArtifactRequest
	receipt daemonproto.AdhocEffectReceipt
	gate    *executor.GateEvaluationRecord
}

func observeDesignResume(call taskcoord.Call, trace *[]designResumeTrace, beforeArtifact func(context.Context, *executor.ArtifactRequest) error) taskcoord.Call {
	return func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != daemonproto.MethodTaskAdhocApply {
			return call(ctx, method, raw)
		}
		params, err := daemonproto.DecodeAdhocEffectRequest(method, raw)
		if err != nil {
			return nil, err
		}
		command, err := daemonproto.DecodeTaskAdhocCommand(params.Operation.Command)
		if err != nil {
			return nil, err
		}
		if beforeArtifact != nil && command.Artifact != nil {
			if err := beforeArtifact(ctx, command.Artifact); err != nil {
				return nil, err
			}
		}
		reply, err := call(ctx, method, raw)
		if err != nil || (command.Artifact == nil && command.Gate == nil) {
			return reply, err
		}
		result, err := daemonproto.DecodeAdhocEffectResult(reply, params)
		if err != nil {
			return nil, err
		}
		*trace = append(*trace, designResumeTrace{request: command.Artifact, receipt: result.Receipt, gate: command.Gate})
		return reply, nil
	}
}

func assertDesignResumeRefusal(t *testing.T, outcome dispatch.DispatchOutcome, runErr error, trace []designResumeTrace) {
	t.Helper()
	var approved *executor.ArtifactAck
	var pinned executor.ArtifactInput
	gates := 0
	for _, event := range trace {
		if r := event.request; r != nil && r.Binding.Stage == "design_ready" {
			t.Logf("hook phase=%s visit=%d workflow=%s operation=%s expected=%s result=%s reason=%s",
				r.Phase, r.Binding.Visit, r.Binding.WorkflowDigest, r.OperationKey, r.ExpectedRevision, event.receipt.Phase, event.receipt.ArtifactReason)
			if r.Phase == "publish" && event.receipt.Artifact != nil && len(r.Inputs) == 1 {
				pinned, approved = r.Inputs[0], event.receipt.Artifact
				t.Logf("approved receipt=%s input_revision=%s approved_revision=%s", approved.Receipt, pinned.Revision, approved.Revision)
			}
			if gates != 0 {
				if approved == nil || r.Phase != "read" || r.Binding.Visit != approved.Binding.Visit+1 ||
					r.StoredRef != pinned.StoredRef || r.ExpectedRevision != pinned.Revision ||
					r.OperationKey == approved.OperationKey || event.receipt.ArtifactReason != "ARTIFACT_REVISION_CONFLICT" {
					t.Fatalf("unexpected artifact request after rejection: phase=%s visit=%d reason=%s", r.Phase, r.Binding.Visit, event.receipt.ArtifactReason)
				}
			}
		}
		if g := event.gate; g != nil {
			gates++
			t.Logf("edge=%s->%s attempt=%d outcome=%s policy=%s audit=%s", g.FromState, g.ToState, g.Attempt, g.Outcome, g.PolicyAction, event.receipt.Phase)
			if approved == nil || approved.Review != "approved" || g.GateName != "design_review" ||
				g.FromState != "design_ready" || g.ToState != "design_resume" || g.Attempt != 1 ||
				g.Outcome != "rejected" || event.receipt.Phase == "refused" || len(g.Violations) != 1 || g.Violations[0] != resumeFinding {
				t.Fatalf("expected a persisted rejection after approval: %+v", g)
			}
		}
	}
	if gates != 1 {
		t.Fatalf("expected one rejection, got %d: %v", gates, runErr)
	}
	status, code := dispatch.ClassifyOutcome(outcome, runErr)
	if status != "gate_refused" || code != 1 || outcome.Observation == nil ||
		!outcome.Observation.Terminal.Confirmed || outcome.Observation.Terminal.Kind != executor.TerminalReportFail {
		t.Fatalf("expected handled gate_refused exit 1, got %s exit %d: %v", status, code, runErr)
	}
	if trace[len(trace)-1].gate == nil || trace[len(trace)-1].gate.PolicyAction != "fail" {
		t.Fatal("rejection did not end the artifact operation sequence with fail policy")
	}
	terminals := 0
	for _, receipt := range outcome.Observation.Events {
		if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
			terminals++
		}
	}
	if terminals != 1 {
		t.Fatalf("terminal reports = %d, want one", terminals)
	}
}

type designDispatchCase struct {
	name                                                       string
	revise, unavailable, collision, stale, exhausted, repeated bool
	invalidAt                                                  int
}

func TestAdhocReviewResumeRejectsChangedDraft(t *testing.T) {
	runDesignDispatchCases(t, []designDispatchCase{{name: "review-crash-drift"}})
}

func TestAdhocReviewResumeCrashLimit(t *testing.T) {
	runDesignDispatchCases(t, []designDispatchCase{{name: "review-crash-repeat"}})
}
func TestIndependentDesignDispatchRunState(t *testing.T) {
	runDesignDispatchCases(t, []designDispatchCase{{name: "rewrite-revision", revise: true, invalidAt: 1}, {name: "rewrite-repeated", repeated: true, invalidAt: 2}, {name: "approved"}, {name: "revision", revise: true}, {name: "unavailable", unavailable: true}, {name: "collision", collision: true}, {name: "stale", stale: true}, {name: "budget", exhausted: true}, {name: "repeated", repeated: true}, {name: "resume-rejected"}, {name: "approved-reset"}, {name: "implement-failed"}, {name: "missing-design"}, {name: "concurrent-revision"}})
}

func runDesignDispatchCases(t *testing.T, cases []designDispatchCase) {
	slots := make(chan struct{}, 4)
	for _, tc := range cases {
		repeatCrash := strings.HasPrefix(tc.name, "review-crash-repeat")
		revise := tc.revise
		extraReview := 0
		if tc.invalidAt != 0 {
			extraReview = 1
		}
		rejectResume := tc.name == "resume-rejected" || tc.name == "approved-reset"
		concurrentRevision := tc.name == "concurrent-revision"
		runDesignCase(t, tc.name, slots, func(t *testing.T) {
			f := newCoordFixture(t)
			old := f.request(t, "reserve")
			if err := f.host.RecordIntent(t.Context(), f.adapter.Grant, taskcoord.Operation(old), adhoclease.Acquiring); err != nil {
				t.Fatal(err)
			}
			if err := f.host.Fence(t.Context(), f.adapter.Grant); err != nil {
				t.Fatal(err)
			}
			if err := f.host.AbandonUnadmitted(t.Context(), f.adapter.Grant, f.adapter.Binding, taskcoord.Operation(old)); err != nil {
				t.Fatal(err)
			}
			workflowYAML := string(sdlccontract.MustRead("software-engineering"))
			if tc.invalidAt == 1 {
				workflowYAML = strings.Replace(workflowYAML, "max_revision_rounds: 5", "max_revision_rounds: 2", 1)
			}
			if tc.exhausted {
				workflowYAML = strings.Replace(workflowYAML, ", max_revision_rounds: 5", "", 1)
			}
			installDesignWorkflow(t, f, workflowYAML)
			svc := newArtifactTaskService(f.store, f.root)
			if _, err := svc.TransitionTask(t.Context(), f.task, service.TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Force: true, SkipAudit: tc.name != "missing-design"}); err != nil {
				t.Fatal(err)
			}
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", f.root}, args...)...)
				cmd.Env = f.environ(t)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("fixture git: %s %v", out, err)
				}
			}
			git("init", "-q")
			if err := os.WriteFile(filepath.Join(f.root, ".gitignore"), []byte(".weft/\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.root, "seed.txt"), []byte("initial"), 0600); err != nil {
				t.Fatal(err)
			}
			git("add", ".gitignore", "seed.txt")
			git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
			plugin, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.root), weftlocal.WithRuntimeInputs(f.runtimeInputs(t)))
			if err != nil {
				t.Fatal(err)
			}
			cache := "WEFT_BUNDLED_PLUGIN_CACHE=" + os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE")
			if !slices.Contains(f.runtimeInputs(t).Environment, cache) || !slices.Contains(plugin.RuntimeInputs().Environment, cache) || !slices.Contains(f.environ(t), cache) {
				t.Fatal("design fixture did not propagate its private cache")
			}
			backend, err := newDaemonDispatchMCPBackend(plugin)
			if err != nil {
				t.Fatal(err)
			}
			reads := adhocReadPorts{backend}
			resolver, err := hostprocess.NewProcessResolver(t.Context(), f.root, nil)
			if err != nil {
				t.Fatal(err)
			}
			authorCalls, reviewCalls, implementCalls := 0, 0, 0
			var resumes []string
			var approvedContent, approvedRevision string
			factory := func(string) (executor.RuntimeEngine, error) {
				return executor.NewExecutorEngine(func(ctx context.Context, lease executor.TaskLease, root string) (<-chan executor.AdapterEvent, error) {
					if rejectResume && lease.Contract.RevisionBudget <= 0 {
						return nil, errors.New("resume rejection fixture requires a positive revision budget")
					}
					if !json.Valid(lease.TaskSpec) {
						return nil, errors.New("runner broke native JSON task envelope")
					}
					session := lease.StageExecution.Session
					if session == nil {
						return nil, errors.New("missing native session")
					}
					var sid string
					review := strings.Contains(string(lease.TaskSpec), "Independently review the exact stored design")
					implementation := strings.Contains(string(lease.TaskSpec), "Commit your changes locally") || strings.Contains(string(lease.TaskSpec), "Complete the task in the assigned workspace")
					if review {
						reviewCalls++
						if strings.HasPrefix(tc.name, "review-crash") && (reviewCalls == 1 || repeatCrash) {
							return nil, &executor.EngineExitError{Diagnostic: executor.FailureDiagnostic{Reason: executor.EscalationReasonEngineCrash}}
						}
						if tc.unavailable {
							return nil, &os.PathError{Op: "fork/exec", Path: "reviewer", Err: os.ErrNotExist}
						}
						sid = fmt.Sprintf("review-session-%d", reviewCalls)
						if tc.collision {
							sid = "author-session"
						}
					} else {
						sid = "author-session"
						if session.Resume != nil {
							sid = session.Resume.SessionID
						}
						resumes = append(resumes, sid)
					}
					if review {
						d, e := f.store.GetDesignByTaskID(ctx, f.task)
						if e != nil {
							return nil, e
						}
						rows, e := f.store.ListReviewResults(ctx, storageFilter(f.task))
						if e != nil {
							return nil, e
						}
						approval, approvalErr := designapproval.ResolveCurrent(ctx, designapproval.PortsFromStore(f.store), f.task)
						if approvalErr != nil || approval.ApprovalValid {
							return nil, fmt.Errorf("review visit already approved current revision: %+v %v", approval, approvalErr)
						}
						if len(rows) == 0 {
							return nil, errors.New("missing structural review")
						}
						receipt := rows[len(rows)-1].ID
						// The supplied context pins the receipt, rather than selecting a different
						// review by engine assertion. Find the exact input metadata in the prompt.
						var inputID string
						text := string(lease.TaskSpec)
						for _, row := range rows {
							if strings.Contains(text, row.ID) {
								inputID = row.ID
							}
						}
						if inputID != "" {
							receipt = inputID
						}
						verdict := "APPROVED"
						findings := []map[string]string{}
						if (revise && authorCalls == 1) || tc.exhausted || tc.repeated {
							verdict = "NEEDS_REVISION"
							findings = append(findings, map[string]string{"message": "Strengthen objective verification", "severity": "MEDIUM"})
						}
						if tc.repeated {
							if !strings.Contains(string(lease.TaskSpec), "stable rule_id or category and a target_anchor") {
								return nil, errors.New("negotiated provider did not receive identity prompt")
							}
							if authorCalls > 2 || reviewCalls > 3 {
								return nil, errors.New("review launched after repeated findings")
							}
							findings[0]["rule_id"], findings[0]["target_anchor"] = "objective-proof", "Testing strategy"
							findings[0]["message"] = fmt.Sprintf("Strengthen proof, review %d", authorCalls)
						}
						if reviewCalls == tc.invalidAt {
							findings[0]["severity"] = "major"
						}
						payload := map[string]any{"version": 1, "stored_ref": d.ID, "revision": serviceRevision(d), "structural_review_id": receipt, "verdict": verdict, "findings": findings}
						if tc.stale {
							payload["revision"] = "earlier-revision"
						}
						data, _ := json.Marshal(payload)
						if e = os.WriteFile(filepath.Join(root, ".weft", "artifacts", "design-verdict.json"), data, 0600); e != nil {
							return nil, e
						}
					} else if implementation {
						implementCalls++
						if tc.name == "implement-failed" && implementCalls == 1 {
							return nil, errors.New("fixture implementation failure")
						}
						if approvedContent != "" {
							var quest iexecutor.Quest
							if session.Resume != nil || lease.Workflow == nil || lease.Workflow.StartState != "todo" || json.Unmarshal(lease.TaskSpec, &quest) != nil {
								return nil, errors.New("fresh implementation missing approved design or using old session")
							}
							prompt := cliexec.BuildQuestPrompt(&quest)
							if strings.Count(prompt, approvedContent) != 1 || !strings.Contains(prompt, approvedRevision) || !strings.Contains(prompt, "Design is complete and approved. This is the implementation stage.") {
								return nil, errors.New("fresh implementation must receive its assignment and exactly one approved revision")
							}
						} else if strings.Contains(string(lease.TaskSpec), "Design is complete and approved.") {
							return nil, errors.New("continued implementation received a fresh-stage prompt")
						}
						assertProjectedPublicTaskReads(t, plugin, f.task, model.TaskStatusInProgress)
						d, e := f.store.GetDesignByTaskID(ctx, f.task)
						if e != nil {
							return nil, e
						}
						a, e := f.store.GetLatestDesignAttestation(ctx, d.ID)
						if e != nil {
							return nil, e
						}
						task, e := f.store.GetTask(ctx, f.task)
						if e != nil {
							return nil, e
						}
						if a.Verdict != "APPROVED" || a.ReviewerID == d.Author || a.ReviewerID == task.ClaimedBy {
							return nil, errors.New("implementation before independent approval")
						}
						if e = os.WriteFile(filepath.Join(root, "seed.txt"), []byte("implemented"), 0600); e != nil {
							return nil, e
						}
						cmd := exec.CommandContext(ctx, "git", "-C", root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qam", "implemented")
						cmd.Env = f.environ(t)
						if out, e := cmd.CombinedOutput(); e != nil {
							return nil, fmt.Errorf("fixture commit: %s %w", out, e)
						}
					} else {
						authorCalls++
						for _, name := range []string{"problem_analysis", "proposed_solution", "implementation_plan", "technical_decisions", "testing_strategy", "risk_assessment"} {
							if e := os.WriteFile(filepath.Join(root, ".weft", "artifacts", name+".md"), []byte("<alternatives_considered>Existing service versus a new service; reuse preserves transactional policy.</alternatives_considered>\n<phases>Phase 1: tests; Phase 2: implementation; Phase 3: verification.</phases>\n"+strings.Repeat(fmt.Sprintf("Reasoning, security constraints and objective mutation verification revision %d. ", authorCalls), 35)), 0600); e != nil {
								return nil, e
							}
						}
					}
					ch := make(chan executor.AdapterEvent, 2)
					ch <- executor.AdapterEvent{Type: "native_session", Session: &executor.AffinitySession{Engine: lease.RequiredEngine, SessionID: sid, Principal: session.Principal, PortabilityScope: session.PortabilityScope}}
					ch <- executor.AdapterEvent{Type: "complete"}
					close(ch)
					return ch, nil
				}), nil
			}
			// A codex stage runs in a native session, so dispatch requires a resolved
			// model (ADR 0022 section 4); the configured default supplies it.
			var trace []designResumeTrace
			var beforeArtifact func(context.Context, *executor.ArtifactRequest) error
			if concurrentRevision {
				beforeArtifact = func(ctx context.Context, r *executor.ArtifactRequest) error {
					if r.Binding.Stage != "design_ready" || r.Phase != "prepare" {
						return nil
					}
					design, err := f.store.GetDesignByTaskID(ctx, f.task)
					if err != nil {
						return err
					}
					if serviceRevision(design) != r.ExpectedRevision {
						return errors.New("prepare did not pin the draft before the intervening update")
					}
					content := design.Content + "\nConcurrent author edit."
					saved, err := service.NewDesignService(f.store).Update(ctx, design.ID, model.UpdateDesign{
						Content: &content, ExpectedUpdatedAt: &design.UpdatedAt,
					})
					if err != nil {
						return err
					}
					if saved.Author != design.Author || serviceRevision(saved) == r.ExpectedRevision {
						return errors.New("intervening draft update did not advance the same author's revision")
					}
					return nil
				}
			}
			call := f.adapter.Call
			if rejectResume || concurrentRevision || tc.name == "implement-failed" {
				call = observeDesignResume(call, &trace, beforeArtifact)
			}
			caps := runcomposition.Capabilities{Gates: attestationGates{rejectDesign: rejectResume}, Prompts: attestationPrompts{workflow.NewPromptContextExtractor()}, ArtifactContract: func(context.Context) error { return nil }}
			deps := dispatch.Deps{ProjectRoot: f.root, ProcessResolver: resolver, WorkflowStartStateResolver: reads, Hydration: &dispatch.DispatchDeps{Lifecycle: reads, Hydrator: reads}, PrerequisitePolicy: func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
				return dispatch.PrerequisiteResult{MayBegin: true}, nil
			}, BootConfig: dispatch.ConfigSnapshot{ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "codex", Model: "fixture-model"}}}, Adhoc: &dispatch.AdhocDeps{ClaimReporting: true, RuntimeInputs: f.runtimeInputs(t), ExecutionSettingsVersion: 1, Capabilities: caps, EngineFactory: factory, TaskOwner: "weft-local", TaskCall: call, ReferenceBootstrap: func(context.Context, *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
				return f.adapter.Bootstrap, nil
			}}}
			input := dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: f.task, Executor: "fixture"}}
			if tc.name == "missing-design" {
				if _, err = svc.TransitionTask(t.Context(), f.task, service.TaskTransitionCommand{Status: model.TaskStatusTodo, DesignClear: &service.TaskDesignClear{Actor: "fixture", Reason: "handoff"}}); err != nil {
					t.Fatal(err)
				}
				assertEntryDeclined(t, f, deps, input, "")
				return
			}
			runner := dispatch.NewService(deps)
			outcome, err := runner.Dispatch(t.Context(), input)
			if strings.HasPrefix(tc.name, "review-crash") {
				if err == nil || !strings.Contains(err.Error(), executor.EscalationReasonEngineCrash) || reviewCalls != 1 || authorCalls != 1 || outcome.Observation == nil || !outcome.Observation.Terminal.Confirmed {
					t.Fatalf("first dispatch: %+v %v", outcome, err)
				}
				assertProjectedPublicTaskReads(t, plugin, f.task, model.TaskStatusBlocked)
				if tc.name == "review-crash-drift" {
					ctx := t.Context()
					prepared, e := runner.PrepareDispatch(ctx, input, deps.BootConfig)
					if e != nil {
						t.Fatal(e)
					}
					defer prepared.FinalizeSession(ctx)
					d, e := f.store.GetDesignByTaskID(ctx, f.task)
					if e != nil {
						t.Fatal(e)
					}
					content := d.Content + "\nChanged after preparation."
					if _, e = service.NewDesignService(f.store).Update(ctx, d.ID, model.UpdateDesign{Content: &content, ExpectedUpdatedAt: &d.UpdatedAt}); e != nil {
						t.Fatal(e)
					}
					if _, e = prepared.Submit(ctx); e == nil || reviewCalls != 1 || authorCalls != 1 || implementCalls != 0 {
						t.Fatalf("changed draft was admitted: %v", e)
					}
					assertProjectedPublicTaskReads(t, plugin, f.task, model.TaskStatusBlocked)
					return
				}
				outcome, err = dispatch.NewService(deps).Dispatch(t.Context(), input)
				if err == nil || !strings.Contains(err.Error(), "STAGE_ENGINE_CRASH_REPEATED") || outcome.Observation == nil || !outcome.Observation.Terminal.Confirmed || outcome.Observation.Terminal.Kind != executor.TerminalReportFail || implementCalls != 0 {
					t.Fatalf("second crash: %v", err)
				}
				if _, e := runner.Dispatch(t.Context(), input); e == nil || reviewCalls != 2 || authorCalls != 1 {
					t.Fatalf("third run: %v", e)
				}
				return
			}
			if rejectResume {
				if authorCalls != 1 || reviewCalls != 1 || implementCalls != 0 {
					t.Fatalf("expected one author and one reviewer visit, got %d/%d/%d: %v", authorCalls, reviewCalls, implementCalls, err)
				}
				assertDesignResumeRefusal(t, outcome, err, trace)

				history, readErr := svc.ListGateEvaluations(t.Context(), f.task)
				if readErr != nil || len(history.Records) != 1 || len(history.Records[0].Violations) != 1 ||
					history.Records[0].Violations[0] != resumeFinding {
					t.Fatalf("expected the original finding in the persisted audit: %+v, %v", history, readErr)
				}
			}
			if rejectResume || tc.name == "implement-failed" {
				if outcome.Observation == nil || !outcome.Observation.Terminal.Confirmed || outcome.Observation.Terminal.Kind != executor.TerminalReportFail {
					t.Fatalf("expected confirmed failure: %v", err)
				}
				if tc.name == "approved-reset" {
					if _, err = svc.TransitionTask(t.Context(), f.task, service.TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Force: true}); err != nil {
						t.Fatal(err)
					}
				} else {
					assertProjectedPublicTaskReads(t, plugin, f.task, model.TaskStatusReadyForImplementation)
				}
				task, e := f.store.GetTask(t.Context(), f.task)
				proof := readApprovedProof(t, f)
				if e != nil || task.ClaimedBy != "" || task.LockedBy != "" || f.count(t, "adhoc_task_guards") != 0 {
					t.Fatalf("failure left ownership: task=%+v err=%v", task, e)
				}
				assertApprovedEntryDecline(t, f, proof.revision, workflowYAML)
				assertEntryDeclined(t, f, deps, input, proof.revision)
				approvedContent, approvedRevision = proof.content, proof.revision
				trace = nil
				attempts := implementCalls
				next, e := runner.Dispatch(t.Context(), input)
				if e != nil || next.RunID == outcome.RunID || next.Observation == nil || next.Observation.Terminal.Kind != executor.TerminalReportComplete || !next.Observation.Terminal.Confirmed || authorCalls != 1 || reviewCalls != 1 || implementCalls != attempts+1 {
					t.Fatalf("fresh dispatch: %v, visits=%d/%d/%d", e, authorCalls, reviewCalls, implementCalls)
				}
				var phases []string
				for _, event := range trace {
					if r := event.request; r != nil {
						if r.Hook.Handler != executor.StageInputHandler || r.Binding.Stage != "in_progress" || r.Binding.RunID != next.RunID || r.Phase == "read" && r.ExpectedRevision != proof.revision {
							t.Fatalf("unexpected artifact input on redispatch: %s %s revision %s", r.Hook.Handler, r.Phase, r.ExpectedRevision)
						}
						phases = append(phases, r.Phase)
					}
				}
				if strings.Join(phases, ",") != "prepare,read" {
					t.Fatalf("fresh input phases %v", phases)
				}
				if readApprovedProof(t, f) != proof {
					t.Fatal("redispatch replaced approved evidence")
				}
				assertProjectedPublicTaskReads(t, plugin, f.task, model.TaskStatusCompleted)
				return
			}
			if concurrentRevision {
				status, code := dispatch.ClassifyOutcome(outcome, err)
				var conflict *executor.ArtifactError
				if status != "infrastructure_error" || code != 2 || !errors.As(err, &conflict) ||
					conflict.Reason != "ARTIFACT_REVISION_CONFLICT" || reviewCalls != 0 || implementCalls != 0 {
					t.Fatalf("genuine revision conflict: outcome=%s exit=%d review=%d implement=%d: %v", status, code, reviewCalls, implementCalls, err)
				}
				last := trace[len(trace)-1]
				if last.request == nil || last.request.Phase != "prepare" || last.receipt.ArtifactReason != conflict.Reason {
					t.Fatalf("expected a provider prepare conflict: %+v", last)
				}
				for _, event := range trace {
					if event.gate != nil {
						t.Fatalf("unexpected gate after revision conflict: %+v", event.gate)
					}
				}
				assertProjectedPublicTaskReads(t, plugin, f.task, model.TaskStatusBlocked)
				t.Logf("genuine prepare conflict: outcome=%s exit=%d reason=%s", status, code, conflict.Reason)
				return
			}
			if tc.unavailable || tc.collision || tc.exhausted || tc.repeated {
				if err == nil || outcome.Observation == nil || outcome.Observation.Terminal.Kind != executor.TerminalReportEscalate || implementCalls != 0 {
					t.Fatalf("unavailable reviewer did not escalate: err=%v implementation=%d terminal=%+v", err, implementCalls, outcome.Observation)
				}
				reason := "STAGE_ENGINE_UNAVAILABLE"
				if tc.collision {
					reason = "STAGE_IDENTITY_COLLISION"
				}
				if tc.exhausted {
					reason = "BUDGET_EXHAUSTED"
					if authorCalls != 11 || reviewCalls != 11 {
						t.Fatalf("budget reset or charged twice: author=%d review=%d", authorCalls, reviewCalls)
					}
				}
				if tc.repeated {
					reason = "STAGE_REVISION_FINDINGS_REPEATED"
					if authorCalls != 2 || reviewCalls != 2+extraReview {
						t.Fatalf("unexpected visits: author=%d review=%d", authorCalls, reviewCalls)
					}
					assertProjectedPublicTaskReads(t, plugin, f.task, model.TaskStatusEscalated)
					rows, e := plugin.PendingEscalations(t.Context(), f.task)
					if e != nil || len(rows) != 1 || !strings.Contains(rows[0].Question, "Strengthen proof, review 2") ||
						rows[0].Metadata["artifact_revision"] == "" || rows[0].Metadata["round_count"] != "2" {
						t.Fatalf("missing inbox evidence: %+v %v", rows, e)
					}
					if _, e := os.Stat(rows[0].WorktreePath); e != nil {
						t.Fatalf("escalated workspace not retained: %v", e)
					}
				}
				terminals := 0
				found := false
				for _, receipt := range outcome.Observation.Events {
					if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
						terminals++
						found = strings.Contains(string(receipt.Event.Payload), reason)
					}
				}
				if terminals != 1 || !found {
					t.Fatalf("missing typed %s terminal: %+v", reason, outcome.Observation.Events)
				}
				return
			}
			if tc.stale {
				if err == nil || reviewCalls != 1 || implementCalls != 0 || !strings.Contains(err.Error(), "ARTIFACT_VERDICT_INVALID") {
					t.Fatalf("stale verdict authorized implementation: %v calls=%d", err, implementCalls)
				}
				return
			}
			if err != nil {
				for _, r := range outcome.Observation.Events {
					if r.Event != nil && r.Event.Kind == "terminal_outcome" {
						t.Logf("terminal: %s", r.Event.Payload)
					}
				}
				t.Fatalf("dispatch: %v author=%d review=%d implement=%d", err, authorCalls, reviewCalls, implementCalls)
			}
			assertProjectedPublicTaskReads(t, plugin, f.task, model.TaskStatusCompleted)
			db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var data []byte
			if err = db.QueryRow("SELECT state_json FROM run_states WHERE run_id=?", outcome.RunID).Scan(&data); err != nil {
				t.Fatal(err)
			}
			var state executor.RunState
			if err = json.Unmarshal(data, &state); err != nil {
				t.Fatal(err)
			}
			expected := 1
			if revise {
				expected = 2
			}
			if extraReview != 0 {
				used := -1
				for _, r := range outcome.Observation.Events {
					if r.Event != nil && r.Event.Kind == "terminal_outcome" {
						var final executor.TerminalPayload
						if e := json.Unmarshal(r.Event.Payload, &final); e != nil {
							t.Fatal(e)
						}
						used = final.Result.RevisionCount
					}
				}
				if used != 2 {
					t.Fatalf("rewrite and author revision consumed %d credits, want two", used)
				}
			}
			if authorCalls != expected || reviewCalls != expected+extraReview || implementCalls != 1 {
				t.Fatalf("visits author=%d reviewer=%d implement=%d", authorCalls, reviewCalls, implementCalls)
			}
			progress, readErr := f.store.ListTaskProgress(t.Context(), storage.TaskProgressFilter{TaskID: f.task})
			if readErr != nil {
				t.Fatal(readErr)
			}
			visited := map[string]bool{}
			for _, row := range progress {
				var entry struct{ Kind, State, After string }
				if json.Unmarshal([]byte(row.Notes), &entry) == nil && entry.Kind == "workflow_state_entry" {
					visited[entry.State] = true
					if entry.After == "design_resume" || entry.After == "design_claimed" || entry.After == "implement_design" {
						t.Fatalf("route leaked to persisted status: %s", row.Notes)
					}
				}
			}
			for _, route := range []string{"design_resume", "design_claimed", "implement_design"} {
				if !visited[route] {
					t.Fatalf("route %s was not traversed", route)
				}
			}
			if state.AffinitySessions["needs_design"].SessionID != "author-session" {
				t.Fatal("reviewer replaced author affinity")
			}
			for _, v := range state.StageVisits {
				if v.Stage == "needs_design" || v.Stage == "implement_design" {
					if v.Session.SessionID != "author-session" || v.Anchor != "needs_design" {
						t.Fatalf("wrong durable author session: %+v", v)
					}
				}
				if v.Stage == "design_ready" && (v.Session.SessionID == "author-session" || v.Session.Principal == state.Context.AuthorRef) {
					t.Fatal("self review")
				}
			}
			for _, sid := range resumes {
				if sid != "author-session" {
					t.Fatalf("resumed previous-stage reviewer: %q", sid)
				}
			}
		})
	}
}

func storageFilter(id string) storage.ReviewResultFilter {
	return storage.ReviewResultFilter{TaskID: id}
}
func serviceRevision(d *model.Design) string {
	return executor.ArtifactDigest([]string{d.ID, timefmt.Format(d.UpdatedAt), d.Content, d.Author, d.Status})
}

func installDesignWorkflow(t *testing.T, f *coordFixture, workflowYAML string) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.root, ".weft", "process.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, ".weft", "workflows"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"default", "coordination-fixture"} {
		if err := os.WriteFile(filepath.Join(f.root, ".weft", "workflows", name+".yaml"), []byte(workflowYAML), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
