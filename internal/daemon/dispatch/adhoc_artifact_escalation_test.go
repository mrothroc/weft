//go:build unix

package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
)

const questionWorkflow = `process: {name: opaque-baseline}
initial: alpha
states:
 - name: alpha
   executor_action: compose
   outputs: [{name: report, path: .weft/artifacts/report.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [done]}
gate_bindings:
 - {transition: {from: alpha, to: done}, gate: fixture_content, auto: true}
gates: {fixture_content: {}}
`

type reviewWriter struct{ *adhoctest.Engine }

func (e reviewWriter) Execute(_ context.Context, _ executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
	e.RecordRoot(w.RootDir)
	return gate.StageOutput{Data: "review"}, os.WriteFile(filepath.Join(w.RootDir, ".weft/artifacts/report.md"), []byte("review"), 0600)
}

func TestAdhocArtifactEscalationPending(t *testing.T) {
	for _, mode := range []string{"question", "plain"} {
		t.Run(mode, func(t *testing.T) { runQuestionDispatch(t, mode) })
	}
}

func TestAdhocArtifactEscalationDelivery(t *testing.T) {
	for _, mode := range []string{"refuse", "lost"} {
		t.Run(mode, func(t *testing.T) { runQuestionDispatch(t, mode) })
	}
}

func runQuestionDispatch(t *testing.T, mode string) {
	ctx := t.Context()
	gates := &adhoctest.RefusingRangeGate{}
	deps, engine, policy := adhoctest.Ranged(t, questionWorkflow, gates)
	a := deps.Adhoc
	deps.BootConfig.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return reviewWriter{engine}, nil }
	a.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
	a.Capabilities = runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor(), ArtifactContract: func(context.Context) error { return nil }}
	path := filepath.Join(t.TempDir(), "daemon.db")
	inbox, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if inbox != nil {
			_ = inbox.Close()
		}
	}()
	var keys map[string]daemonproto.AdhocVerificationKey
	bootstrap := a.ReferenceBootstrap
	a.ReferenceBootstrap = func(ctx context.Context, s *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
		b, err := bootstrap(ctx, s)
		keys = b.Keys
		return b, err
	}
	scope := daemonproto.AdhocAttachmentScope{Audience: "fixture-owner", ProviderNamespace: "namespace", StoreID: "fixture-store", ProviderPartition: "partition", SourceRoot: policy.Root}
	want := executor.EscalationEvent{TaskID: "item", Question: "Which period?", Options: []string{"30 days", "90 days"}, Reason: executor.EscalationReasonHumanReviewRequest, Metadata: map[string]string{"review_session_id": "review-42"}}
	var terminals, attempts []string
	var runID string
	var selected, echo bool
	publishes := 0
	policy.Driver = adhocpolicy.New(scope, func(ctx context.Context, p daemonproto.AdhocEffectParams) (string, error) {
		op := p.Operation
		if _, err := daemonproto.AuthenticateAdhocEffectReference(p, daemonproto.AdhocEffectTrust{Scope: scope.Task("item", "lifetime", "1"), Keys: keys}); err != nil {
			return "", err
		}
		policy.Calls = append(policy.Calls, op.Kind)
		switch op.Kind {
		case "reserve":
			runID = op.Run.RunID
			return "reserved", nil
		case "release":
			return "closed", nil
		case "complete", "fail", "escalate":
			terminals = append(terminals, op.Kind)
			if op.Kind == "escalate" {
				cmd, err := daemonproto.DecodeAdhocOperationCommand(op)
				if err != nil {
					return "", err
				}
				e := cmd.Event
				if e == nil || op.Run.RunID != runID || e.TaskID != "item" || e.Reason != want.Reason || cmd.Message != want.Reason || e.Metadata["origin_stage"] != "alpha" || e.Metadata["workflow_state"] != "alpha" {
					return "", errors.New("bad terminal binding")
				}
				if mode == "refuse" {
					return "", errors.New("terminal refused")
				}
				e.Metadata["run_id"] = runID
				if _, err = inbox.CreateEscalation(ctx, &escalation.Escalation{TaskID: e.TaskID, Question: e.Question, Options: e.Options, Metadata: e.Metadata}); err != nil {
					return "", err
				}
			}
			return "closing", nil
		}
		return "active", nil
	})
	policy.Driver.Artifact = func(p daemonproto.AdhocEffectParams, r *daemonproto.AdhocEffectReceipt) error {
		c, err := daemonproto.DecodeAdhocOperationCommand(p.Operation)
		if err != nil {
			return err
		}
		req := c.Artifact
		if req.Phase == "prepare" && c.ArtifactEscalationVersion == 0 {
			r.Artifact = &executor.ArtifactAck{Version: 1, Phase: req.Phase, Binding: req.Binding, InputDigest: req.InputDigest, OperationKey: req.OperationKey}
			return nil
		}
		if req.Phase != "publish" || len(req.Files) != 1 {
			return errors.New("expected one publication")
		}
		publishes++
		selected = c.ArtifactEscalationVersion == 1
		r.Phase, r.Refusal, r.ArtifactReason = "refused", "review stopped", "ARTIFACT_HOOK_FAILED"
		if mode != "plain" && selected {
			r.Event = &want
		}
		return nil
	}
	a.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodArtifactHookContract {
			return json.Marshal(daemonproto.ArtifactHookContract{Version: 1, Supported: true, Handlers: []string{"opaque"}, Extensions: []string{"adhoc-artifact-escalation-v1"}})
		}
		p, decodeErr := daemonproto.DecodeAdhocEffectRequest(method, raw)
		if decodeErr == nil && method != daemonproto.MethodTaskAdhocInspect {
			switch p.Operation.Kind {
			case "escalate", "fail", "complete":
				attempts = append(attempts, p.Operation.Kind)
			}
		}
		result, err := policy.Call(ctx, method, raw)
		if decodeErr == nil && p.Operation.Kind == "escalate" && method != daemonproto.MethodTaskAdhocInspect {
			if mode == "lost" {
				return nil, errors.New("lost reply")
			}
			got, e := daemonproto.DecodeAdhocEffectResult(result, p)
			echo = e == nil && got.Receipt.Phase == "closing" && got.Receipt.Event != nil
		}
		return result, err
	}
	out, err := dispatch.NewService(deps).Dispatch(ctx, taskInput())
	outcome, code := dispatch.ClassifyOutcome(out, err)
	if publishes != 1 || len(engine.Roots()) != 1 || len(gates.Calls) != 0 || out.Observation == nil {
		t.Fatalf("publish=%d calls=%v outcome=%s err=%v", publishes, policy.Calls, outcome, err)
	}
	if !selected {
		t.Fatalf("publish did not select escalation: terminal=%v outcome=%s err=%v", terminals, outcome, err)
	}
	terminal := "escalate"
	if mode == "plain" {
		var failure *executor.ArtifactError
		if !errors.As(err, &failure) || failure.Reason != "ARTIFACT_HOOK_FAILED" {
			t.Fatalf("wrong ordinary refusal: %v", err)
		}
		terminal = "fail"
	}
	if !slices.Equal(terminals, []string{terminal}) || !slices.Equal(attempts, terminals) {
		t.Fatalf("terminal=%v attempts=%v err=%v", terminals, attempts, err)
	}
	confirmed := mode == "question" || mode == "plain"
	if confirmed != out.Observation.Terminal.Confirmed || confirmed != slices.Contains(policy.Calls, "release") {
		t.Fatalf("confirmation mismatch: %v %v", policy.Calls, err)
	}
	if !confirmed && code != 8 || mode == "question" && (!echo || code != 3 || outcome != "escalated") {
		t.Fatalf("outcome=%s code=%d echo=%v err=%v", outcome, code, echo, err)
	}
	state := adhoctest.ReadRunState(t, policy.Root, runID)
	if len(state.StageVisits) != 1 {
		t.Fatal("unexpected visit count")
	}
	v := state.StageVisits[0]
	if v.Status != "aborted" || v.Termination == nil || string(v.Termination.Kind) != terminal || terminal == "escalate" && v.Termination.Reason != want.Reason {
		t.Fatalf("visit=%+v", v)
	}
	if err = inbox.Close(); err != nil {
		t.Fatal(err)
	}
	inbox, err = escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	reader := escalation.NewPendingReader(inbox, nil, nil)
	read := func(n int) []escalation.PendingRecord {
		report, e := reader.Read(ctx)
		if e != nil || len(report.Escalations) != n {
			t.Fatalf("pending=%d want=%d err=%v", len(report.Escalations), n, e)
		}
		return report.Escalations
	}
	if mode == "plain" || mode == "refuse" {
		read(0)
		return
	}
	row := read(1)[0]
	if row.ID != read(1)[0].ID || row.RunID != runID || row.TaskID != want.TaskID || row.Question != want.Question || !slices.Equal(row.Options, want.Options) || row.Metadata["review_session_id"] != "review-42" {
		t.Fatal("lost review request")
	}
	if mode == "question" {
		if _, err = inbox.ResolveEscalation(ctx, row.ID, "30 days", "operator"); err != nil {
			t.Fatal(err)
		}
		read(0)
		saved, e := inbox.GetEscalation(ctx, row.ID)
		if e != nil || saved.Answer != "30 days" || len(engine.Roots()) != 1 {
			t.Fatal("answer not retained")
		}
	}
}
