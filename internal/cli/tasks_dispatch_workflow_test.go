//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const cliFixtureWorkflow = `process: {name: cli-fixture}
initial: first
states:
 - {name: first, executor_action: implement}
 - {name: second, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: first, to: [second]}
 - {from: second, to: [done]}
gate_bindings:
 - {transition: {from: first, to: second}, gate: fixture_check, auto: true, on_unavailable: fail}
 - {transition: {from: second, to: done}, gate: fixture_check, auto: true, on_unavailable: fail}
gates: {fixture_check: {}}
`

type cliFixtureEngine struct {
	calls         int
	roots, models []string
	second        chan struct{}
	outcome       string
	cancel        context.CancelFunc
}

func (e *cliFixtureEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	e.roots = append(e.roots, ws.RootDir)
	e.models = append(e.models, lease.Contract.Model)
	if e.calls == 2 && e.second != nil {
		select {
		case <-e.second:
		case <-ctx.Done():
			return gate.StageOutput{}, ctx.Err()
		}
	}
	switch e.outcome {
	case "failed":
		return gate.StageOutput{}, errors.New("fixture engine failure")
	case "escalated":
		return gate.StageOutput{}, &executor.EscalationError{Question: "fixture human decision"}
	case "interrupted":
		e.cancel()
		return gate.StageOutput{}, ctx.Err()
	}
	r := execproc.Run(ctx, execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", `i=0; while [ "$i" -lt 100000 ]; do i=$((i+1)); done; printf 'fixture stage\n' >> result.txt; exec git -c maintenance.auto=false -c commit.gpgsign=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam fixture`}, Dir: ws.RootDir, Timeout: 10 * time.Second, WaitDelay: time.Second})
	return gate.StageOutput{Stage: "work", Data: "fixture committed"}, r.Err
}

type cliFixtureGate struct {
	calls       int
	unavailable bool
}

func (g *cliFixtureGate) RunGates(_ context.Context, names []string, out gate.StageOutput) (*gate.RunResult, error) {
	g.calls++
	input, ok := out.Data.(worker.WorkflowGateInput)
	if !ok || !input.WorkspaceManaged || input.WorkspaceSnapshot == nil {
		return nil, errors.New("fixture gate missing managed input")
	}
	if g.unavailable {
		return nil, &gate.EvaluationError{Reason: "provider_unavailable"}
	}
	r := &gate.RunResult{Accepted: true}
	for _, name := range names {
		if name != "fixture_check" {
			return nil, errors.New("unexpected production gate")
		}
		r.Merge(gate.GateResult{GateName: name, Passed: true, Violations: []gate.Violation{{Type: "fixture_finding", Severity: "INFO", Description: "fixture observation"}}})
	}
	return r, nil
}
func cliFixtureGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", append([]string{"-c", "commit.gpgsign=false", "-c", "maintenance.auto=false", "-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}
func cliWorkflowFixture(t *testing.T) (string, *cliFixtureEngine, *cliFixtureGate, *dispatch.AdhocDeps, mcp.DaemonToolDeps) {
	t.Helper()
	singleShotCommandFixture(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cliFixtureGit(t, root, "init", "-q", "-b", "main")
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"result.txt": "", ".gitignore": ".weft/daemon.db*\n", ".weft/project-root": "", ".weft/process.yaml": cliFixtureWorkflow} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cliFixtureGit(t, root, "add", ".")
	cliFixtureGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	engine := &cliFixtureEngine{}
	gates := &cliFixtureGate{}
	a := &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), Capabilities: runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, LeaseTiming: &dispatch.AdhocLeaseTiming{TTL: time.Minute, RenewalCadence: 10 * time.Second}}
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	return root, engine, gates, a, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: a, ProcessResolver: resolver}
}
func installCLIFixtureTool(t *testing.T, deps mcp.DaemonToolDeps) {
	t.Helper()
	tool := mcp.NewDaemonToolWithDeps(nil, deps)
	previous := tasksDispatchInvokerFactory
	tasksDispatchInvokerFactory = func() (dispatchInvoker, error) { return tool, nil }
	t.Cleanup(func() { tasksDispatchInvokerFactory = previous })
}

type cliLiveWriter struct {
	mu   sync.Mutex
	data bytes.Buffer
	live chan struct{}
	once sync.Once
}

func (w *cliLiveWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.data.Write(p)
	if strings.Contains(w.data.String(), "gate=\"fixture_check\"") {
		w.once.Do(func() { close(w.live) })
	}
	return n, err
}
func (w *cliLiveWriter) String() string { w.mu.Lock(); defer w.mu.Unlock(); return w.data.String() }

func TestSingleShotWorkflowLiveOutput(t *testing.T) {
	root, engine, gates, _, deps := cliWorkflowFixture(t)
	before := cliFixtureGit(t, root, "rev-parse", "HEAD")
	installCLIFixtureTool(t, deps)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	engine.second = make(chan struct{})
	var release sync.Once
	out := &cliLiveWriter{live: make(chan struct{})}
	tasksDispatchCmd.SetOut(out)
	tasksDispatchCmd.SetContext(ctx)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture work", "--placement", "adhoc", "--executor", "fixture", "--model", "fixture-model", "--root", root})
	done := make(chan error, 1)
	go func() { done <- tasksDispatchCmd.Execute() }()
	var runErr error
	joined := false
	defer func() {
		cancel()
		release.Do(func() { close(engine.second) })
		if !joined {
			<-done
		}
	}()
	select {
	case <-out.live:
		if cliTerminalCount(out.String()) > 0 {
			t.Error("terminal outcome printed before run completed")
		}
	case runErr = <-done:
		joined = true
		t.Fatalf("command ended before live gate output: %v\n%s", runErr, out.String())
	case <-ctx.Done():
		t.Fatalf("live output was withheld while workflow was active: %s", out.String())
	}
	release.Do(func() { close(engine.second) })
	runErr = <-done
	joined = true
	if runErr != nil {
		t.Fatal(runErr)
	}
	text := out.String()
	previous := -1
	for _, marker := range []string{`state="first"`, `gate="fixture_check"`, `state="second"`, `state="done"`, "outcome=completed"} {
		index := strings.Index(text, marker)
		if index <= previous {
			t.Errorf("live output reordered %q: %s", marker, text)
		}
		previous = index
	}
	for _, needle := range []string{"state=\"first\"", "state=\"second\"", "state=\"done\"", "outcome=completed exit_code=0", "fixture_finding", "repository=", "base=", "head="} {
		if !strings.Contains(text, needle) {
			t.Errorf("output missing %q:\n%s", needle, text)
		}
	}
	if cliTerminalCount(text) != 1 || strings.Count(text, "gate=\"fixture_check\"") != 2 {
		t.Fatalf("duplicate/missing reporting:\n%s", text)
	}
	if engine.calls != 2 || gates.calls != 2 || engine.roots[0] == root || engine.models[0] != "fixture-model" {
		t.Fatalf("wrong workflow placement/model: %+v gates=%d", engine, gates.calls)
	}
	if cliFixtureGit(t, root, "rev-parse", "HEAD") != before {
		t.Fatal("source checkout changed")
	}
	if _, err := os.Stat(engine.roots[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful worktree not removed: %v", err)
	}
}

type cliFaultSink struct {
	executor.EventSink
	kind  string
	cause error
}

func (s *cliFaultSink) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	if e.Kind == s.kind {
		return executor.EventReceipt{}, s.cause
	}
	return s.EventSink.Deliver(ctx, e)
}
func TestSingleShotWorkflowOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		code          int
	}{
		{"failed", "failed", 5}, {"escalated", "escalated", 3}, {"interrupted", "interrupted", 130},
		{"gate-policy", "gate_refused", 1}, {"audit", "recovery_required", 7}, {"terminal-cancel", "delivery_unconfirmed", 8}, {"binding-cancel", "recovery_required", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, engine, gates, a, deps := cliWorkflowFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			engine.cancel = cancel
			tasksDispatchCmd.SetContext(ctx)
			switch tc.name {
			case "failed", "escalated", "interrupted":
				engine.outcome = tc.name
			case "gate-policy":
				gates.unavailable = true
			case "audit":
				a.WrapSink = func(base executor.EventSink) executor.EventSink {
					return &cliFaultSink{EventSink: base, kind: "gate_evaluation", cause: errors.New("fixture audit refused")}
				}
			case "terminal-cancel":
				a.WrapSink = func(base executor.EventSink) executor.EventSink {
					return &cliFaultSink{EventSink: base, kind: "terminal_outcome", cause: context.Canceled}
				}
			case "binding-cancel":
				deps.DispatchConfigSource = func() (mcp.DispatchConfigSnapshot, error) {
					return mcp.DispatchConfigSnapshot{}, &taskcoord.TaskBindingRecoveryError{BindingID: "fixture", OperationID: "fixture", Err: context.Canceled}
				}
			}
			installCLIFixtureTool(t, deps)
			var out bytes.Buffer
			tasksDispatchCmd.SetOut(&out)
			tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture work", "--placement", "adhoc", "--executor", "fixture", "--root", root})
			err := tasksDispatchCmd.Execute()
			var coded interface{ ExitCode() int }
			if !errors.As(err, &coded) || coded.ExitCode() != tc.code {
				t.Errorf("expected typed %s/%d, got %v", tc.outcome, tc.code, err)
			}
			if !strings.Contains(out.String(), "outcome="+tc.outcome+" exit_code=") || cliTerminalCount(out.String()) != 1 {
				t.Errorf("wrong/duplicate terminal observation:\n%s", out.String())
			}
			if tc.name == "gate-policy" && (!strings.Contains(out.String(), "outcome=unavailable") || !strings.Contains(out.String(), "policy=fail")) {
				t.Errorf("gate unavailability hidden:\n%s", out.String())
			}
		})
	}
}

type disputeReviewFixture struct {
	test     *testing.T
	requests []map[string]json.RawMessage
	approve  bool
}

func (r *disputeReviewFixture) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	var route struct {
		GateName string `json:"gate_name"`
		Input    struct {
			WorkspaceSnapshot *executor.WorkspaceGateSnapshot `json:"workspace_snapshot"`
		} `json:"project_data"`
	}
	if err := json.Unmarshal(req.Params, &route); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(req.Params, &fields); err != nil {
		return nil, err
	}
	if req.Component != "review" || req.Method != "evaluate" || route.GateName != "fixture_check" || route.Input.WorkspaceSnapshot == nil {
		r.test.Errorf("unexpected routed review request: %s", req.Params)
	}
	if string(fields["review_kind"]) != `"fixture-kind"` {
		r.test.Errorf("review_kind = %s, want fixture-kind", fields["review_kind"])
	}
	r.requests = append(r.requests, fields)
	body := `{"gate_name":"fixture_check","passed":false,"violations":[{"type":"fixture_finding","severity":"HIGH","description":"fixture blocking finding"}]}`
	if r.approve && len(r.requests) == 2 {
		body = `{"gate_name":"fixture_check","passed":true}`
	}
	return &plugin.Response{RequestID: req.RequestID, Result: json.RawMessage(body)}, nil
}

func (*disputeReviewFixture) Listen(context.Context) <-chan plugin.Message { return nil }
func (*disputeReviewFixture) Close() error                                 { return nil }

type cliDisputeEngine struct {
	base    *cliFixtureEngine
	records *[]json.RawMessage
	calls   int
}

func (e *cliDisputeEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	switch e.calls {
	case 1:
		return e.base.Execute(ctx, lease, ws)
	case 2:
		if len(*e.records) != 1 {
			return gate.StageOutput{}, errors.New("fixture expected original rejection audit")
		}
		var original executor.GateEvaluationRecord
		if err := json.Unmarshal((*e.records)[0], &original); err != nil {
			return gate.StageOutput{}, err
		}
		return gate.StageOutput{Data: "<weft-gate-disputes>\n" +
			`{"version":1,"disputes":[{"finding_ref":"` + original.EvaluationID + `/1","claim":"The pin validates the syntax.","evidence":[{"path":"/module/cache/config.go","line":17,"dependency":{"id":"example.org/module","revision":"v1.2.3","path":"config.go"}}]}]}` +
			"\n</weft-gate-disputes>\n"}, nil
	default:
		return gate.StageOutput{}, errors.New("fixture unexpectedly admitted another engine execution")
	}
}

type cliDisputeAuditSink struct {
	executor.EventSink
	records   *[]json.RawMessage
	terminals *[]executor.TerminalPayload
}

func (s cliDisputeAuditSink) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	receipt, err := s.EventSink.Deliver(ctx, e)
	if err != nil || !receipt.Accepted {
		return receipt, err
	}
	switch e.Kind {
	case "gate_evaluation":
		*s.records = append(*s.records, bytes.Clone(e.Payload))
	case "terminal_outcome":
		var terminal executor.TerminalPayload
		if err := json.Unmarshal(e.Payload, &terminal); err != nil {
			return receipt, err
		}
		*s.terminals = append(*s.terminals, terminal)
	}
	return receipt, nil
}

func TestSingleShotWorkflowDispute(t *testing.T) {
	for _, tc := range []struct {
		name, format string
		approve      bool
	}{
		{name: "text", format: "text"},
		{name: "json", format: "json"},
		{name: "approval_without_ack", format: "json", approve: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, base, _, a, deps := cliWorkflowFixture(t)
			var records []json.RawMessage
			var terminals []executor.TerminalPayload
			engine := &cliDisputeEngine{base: base, records: &records}
			review := &disputeReviewFixture{test: t, approve: tc.approve}
			manager := plugin.NewPluginManager()
			var manifest plugin.Manifest
			if err := json.Unmarshal([]byte(`{"name":"fixture-review-provider","components":{"review":{"enabled":true,"handles_gate_types":["fixture_check"],"config":{"review_kind_by_type":{"fixture_check":["fixture-kind"]}}}}}`), &manifest); err != nil {
				t.Fatal(err)
			}
			manager.InsertTestPlugin(manifest.Name, &plugin.ManagedPlugin{
				Discovered: plugin.DiscoveredPlugin{Manifest: &manifest, Source: plugin.SourceProject},
				Transport:  review, State: plugin.StateActive, ActiveComps: map[string]bool{"review": true},
			})
			a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return engine, nil }
			a.Capabilities = runcomposition.Capabilities{Gates: runcomposition.GateRunner(plugin.NewComponentRouter(manager)), Prompts: worker.DefaultPromptContextExtractor()}
			a.WrapSink = func(base executor.EventSink) executor.EventSink {
				return cliDisputeAuditSink{EventSink: base, records: &records, terminals: &terminals}
			}
			installCLIFixtureTool(t, deps)
			var out bytes.Buffer
			tasksDispatchCmd.SetOut(&out)
			tasksDispatchCmd.SetContext(t.Context())
			tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture dispute", "--placement", "adhoc", "--executor", "fixture", "--root", root, "--output-format", tc.format})
			err := tasksDispatchCmd.Execute()
			if len(review.requests) != 2 || len(records) != 2 {
				t.Fatalf("expected both evaluations: requests=%d audits=%d engine=%d err=%v output=%s", len(review.requests), len(records), engine.calls, err, out.String())
			}
			var first executor.GateEvaluationRecord
			if err := json.Unmarshal(records[0], &first); err != nil {
				t.Fatal(err)
			}
			wantRef := first.EvaluationID + "/1"
			disputes := review.requests[1]["disputes"]
			if _, present := review.requests[0]["disputes"]; present || !bytes.Contains(disputes, []byte(wantRef)) || !bytes.Contains(disputes, []byte("/module/cache/config.go")) {
				t.Errorf("second review request missing the dispute, got %s", disputes)
			}
			var firstInput, secondInput worker.WorkflowGateInput
			if json.Unmarshal(review.requests[0]["project_data"], &firstInput) != nil || json.Unmarshal(review.requests[1]["project_data"], &secondInput) != nil ||
				firstInput.WorkspaceSnapshot == nil || secondInput.WorkspaceSnapshot == nil ||
				firstInput.WorkspaceSnapshot.ResultRef.HeadCommit != secondInput.WorkspaceSnapshot.ResultRef.HeadCommit {
				t.Error("reviewed head changed during dispute-only revision")
			}
			if !bytes.Contains(records[1], []byte(wantRef)) || !bytes.Contains(records[1], []byte("/module/cache/config.go")) ||
				!bytes.Contains(records[1], []byte(`"evaluation_status":"not_evaluated"`)) {
				t.Errorf("second audit missing dispute references or evaluation status: %s", records[1])
			}
			var second executor.GateEvaluationRecord
			if err := json.Unmarshal(records[1], &second); err != nil {
				t.Fatal(err)
			}
			if tc.approve {
				if second.Passed || second.EvaluatedPass != nil || second.Outcome != executor.GateEvaluationOutcomeError {
					t.Errorf("unacknowledged approval permitted advance in the audit: %s", records[1])
				}
			} else if second.Passed || second.Outcome != executor.GateEvaluationOutcomeRejected || len(second.Violations) != 1 {
				t.Errorf("existing blocking finding did not stand: %s", records[1])
			}
			var coded interface{ ExitCode() int }
			if !errors.As(err, &coded) || coded.ExitCode() != 3 || len(terminals) != 1 || terminals[0].Kind != executor.TerminalReportEscalate || terminals[0].Event.RevisionCount != 1 {
				t.Errorf("expected one escalation after one revision, got %v, terminals=%+v", err, terminals)
			}
			if tc.format == "json" {
				var result struct {
					Diagnostics []struct {
						Code     string `json:"code"`
						Provider string `json:"provider_id"`
					} `json:"dispute_diagnostics"`
					Outcome string `json:"outcome"`
				}
				if json.Unmarshal(out.Bytes(), &result) != nil || result.Outcome != "escalated" || len(result.Diagnostics) != 1 ||
					result.Diagnostics[0].Code != "DISPUTE_NOT_EVALUATED" || result.Diagnostics[0].Provider != manifest.Name {
					t.Errorf("missing JSON diagnostic naming the ignoring provider: %s", out.String())
				}
			} else if !strings.Contains(out.String(), "DISPUTE_NOT_EVALUATED") || !strings.Contains(out.String(), manifest.Name) || !strings.Contains(out.String(), "The provider did not evaluate the dispute") {
				t.Errorf("missing text diagnostic naming the ignoring provider: %s", out.String())
			}
		})
	}
}

func TestCheckpointDisputeDiagnosticOutput(t *testing.T) {
	outcome := dispatchCompletedFixture()
	outcome.Result = nil
	outcome.Observation.Terminal.Kind = executor.TerminalReportEscalate
	event := &executor.RunEvent{
		Kind:    "gate_evaluation",
		Payload: json.RawMessage(`{"gate_name":"fixture_check","evaluation_id":"checkpoint-evaluation","outcome":"rejected","dispute_diagnostic":{"code":"DISPUTE_CHECKPOINT_UNSUPPORTED","message":"Gate finding disputes are unavailable for runs with checkpoint replay"}}`),
	}
	outcome.Observation.Events = []executor.EventReceipt{{Accepted: true, Event: event}}
	const code = "DISPUTE_CHECKPOINT_UNSUPPORTED"
	workerText, err := dispatchEventText(dispatchDisplayEvent{event: *event, confirmed: true})
	if err != nil || !strings.Contains(workerText, code) || !strings.Contains(workerText, "outcome=rejected") {
		t.Errorf("worker text did not disclose checkpoint dispute refusal and rejection: %s (%v)", workerText, err)
	}
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			var output bytes.Buffer
			err := renderDispatchAs(format, &output, outcome, &executor.HandledRunError{Reason: "GATE_REJECTED_ON_RESUME"})
			var coded interface{ ExitCode() int }
			if !errors.As(err, &coded) || coded.ExitCode() != 3 {
				t.Fatalf("checkpoint diagnostic changed the terminal outcome: %v", err)
			}
			if format == "text" {
				if !strings.Contains(output.String(), code) {
					t.Errorf("checkpoint refusal missing in foreground text: %s", output.String())
				}
				return
			}
			var result struct {
				Diagnostics []struct {
					Code string `json:"code"`
				} `json:"dispute_diagnostics"`
			}
			if json.Unmarshal(output.Bytes(), &result) != nil || len(result.Diagnostics) != 1 || result.Diagnostics[0].Code != code {
				t.Errorf("checkpoint refusal missing from foreground JSON: %s", output.String())
			}
		})
	}
}
