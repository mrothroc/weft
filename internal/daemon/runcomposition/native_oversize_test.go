//go:build unix

package runcomposition_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/executor/codex"
	"wefthq.dev/weft/internal/executor/executortest"
)

const oversizeWorkflow = `process: {name: opaque, version: "1"}
initial: alpha
states:
 - {name: alpha, executor_action: compose, execution: {model: model-a, session_affinity: alpha}}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [omega]}
gate_bindings:
 - {transition: {from: alpha, to: omega}, gate: inspect, auto: true}
gates: {inspect: {}}
`

func TestAdhocCodexOversizePreservesGate(t *testing.T) {
	for _, tc := range []struct {
		name       string
		size       string
		refuseNote bool
	}{
		{name: "below_limit", size: "1024"},
		{name: "oversize", size: "1048576"},
		{name: "diagnostic_refused", size: "1048576", refuseNote: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := nativeComposition(t, oversizeWorkflow)
			binary := filepath.Join(t.TempDir(), "codex")
			executortest.WriteFakeEngine(t, binary, `#!/bin/sh
set -eu
cat >/dev/null
printf 'committed result' > result.txt
git add result.txt
git -c commit.gpgsign=false commit -qm 'engine result'
printf '%s\n' '{"type":"thread.started","thread_id":"author-session"}'
printf '%s' '{"type":"item.completed","item":{"id":"item_0","type":"command_execution","command":"go test -v ./...","aggregated_output":"'
awk 'BEGIN { for (i = 0; i < `+tc.size+`; i++) printf "x" }'
printf '%s\n' '","exit_code":0,"status":"completed"}}' '{"type":"item.completed","item":{"type":"agent_message","text":"canonical answer"}}' '{"type":"turn.completed"}'
`)
			f.deps.Registry.RegisterAdapter("codex", codex.NewAdapterFactory(func(string) (string, error) { return binary, nil }))
			probe := &oversizeGateProbe{t: t}
			f.deps.Adhoc.Capabilities = runcomposition.Capabilities{Gates: probe, Prompts: worker.DefaultPromptContextExtractor()}
			if tc.refuseNote {
				f.deps.Adhoc.WrapSink = func(base executor.EventSink) executor.EventSink {
					return refuseOmissionSink{EventSink: base}
				}
			}

			ctx := executortest.WithForegroundProbe(t.Context())
			out, err := dispatch.NewService(f.deps).Dispatch(ctx, dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque fixture", Executor: "native"}})
			if err != nil {
				t.Fatalf("expected gate and Complete: calls=%d error=%v", probe.calls, err)
			}
			if out.Observation == nil || !out.Observation.Terminal.Confirmed ||
				out.Observation.Terminal.Kind != executor.TerminalReportComplete || probe.calls != 1 {
				t.Fatalf("expected one passing gate and Complete: calls=%d observation=%+v", probe.calls, out.Observation)
			}
			if out.Result == nil || out.Result.HeadCommit == "" || out.Result.RefName == "" {
				t.Fatalf("no retained result: %+v", out.Result)
			}
			visits := f.record(t, out.RunID).StageVisits
			if len(visits) != 1 || visits[0].Status != "complete" {
				t.Fatalf("unexpected stage visits: %+v", visits)
			}
			var stageOutput gate.StageOutput
			if err := json.Unmarshal([]byte(visits[0].Output.Content), &stageOutput); err != nil || stageOutput.Data != "canonical answer" {
				t.Fatalf("stage output=%+v error=%v", stageOutput, err)
			}
			gateReceipts, terminalReceipts, omissions := 0, 0, 0
			for _, receipt := range out.Observation.Events {
				if receipt.Event == nil {
					continue
				}
				switch receipt.Event.Kind {
				case "gate_evaluation":
					gateReceipts++
					var record executor.GateEvaluationRecord
					if err := json.Unmarshal(receipt.Event.Payload, &record); err != nil || !receipt.Accepted ||
						record.GateName != "inspect" || record.Outcome != executor.GateEvaluationOutcomePassed {
						t.Fatalf("gate receipt = %+v, record = %+v, error = %v", receipt, record, err)
					}
				case "terminal_outcome":
					terminalReceipts++
				case "native_stdout_omission":
					omissions++
					const expected = `{"count":1,"engine":"codex","event_type":"item.completed","field":"aggregated_output","item_type":"command_execution","limit_bytes":1048576}`
					if string(receipt.Event.Payload) != expected || receipt.Accepted == tc.refuseNote ||
						receipt.Event.Durability != "best-effort" {
						t.Fatalf("omission receipt = %+v, payload = %s", receipt, receipt.Event.Payload)
					}
					if tc.refuseNote && receipt.Guarantee != "delivery-unconfirmed" {
						t.Fatalf("omission receipt claimed delivery: %+v", receipt)
					}
				}
			}
			wantOmissions := 1
			if tc.size == "1024" {
				wantOmissions = 0
			}
			if gateReceipts != 1 || terminalReceipts != 1 || omissions != wantOmissions {
				t.Fatalf("gate receipts=%d terminal receipts=%d omission receipts=%d want %d", gateReceipts, terminalReceipts, omissions, wantOmissions)
			}
		})
	}
}

type oversizeGateProbe struct {
	t     *testing.T
	calls int
}

func (p *oversizeGateProbe) RunGates(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	p.calls++
	input, ok := output.Data.(worker.WorkflowGateInput)
	if !ok || input.Artifact != "canonical answer" || len(names) != 1 || names[0] != "inspect" {
		p.t.Errorf("gate received names=%v data=%+v", names, output.Data)
	}
	return &gate.RunResult{Accepted: true, Results: []gate.GateResult{{GateName: "inspect", Passed: true}}}, nil
}

type refuseOmissionSink struct{ executor.EventSink }

func (s refuseOmissionSink) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	if event.Kind == "native_stdout_omission" {
		return executor.EventReceipt{}, errors.New("fixture omission sink refusal")
	}
	return s.EventSink.Deliver(ctx, event)
}
