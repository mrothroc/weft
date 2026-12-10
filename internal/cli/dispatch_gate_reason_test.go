//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/cli/workergates"
	"wefthq.dev/weft/internal/plugin"
)

type gateReasonEngine struct{}

func (gateReasonEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{Data: map[string]string{}}, nil
}

type gateReasonAudit struct {
	legacyWorkflowReporter
	records []executor.GateEvaluationRecord
}

func (a *gateReasonAudit) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	a.records = append(a.records, record)
	return nil
}

func (*gateReasonAudit) Escalate(context.Context, string, executor.EscalationEvent) error {
	return nil
}

func TestDispatchPluginGateReason(t *testing.T) {
	for _, tc := range []struct {
		name, reply, outcome, quoted string
	}{
		{"reason_only_rejection", `{"passed":false,"gate_name":"design_review","reason":"design needs a threat model","violations":[]}`, "rejected", `"design needs a threat model"`},
		{"empty_pass", `{"passed":true,"gate_name":"design_review","violations":[]}`, "passed", `""`},
		{"empty_rejection", `{"passed":false,"gate_name":"design_review","violations":[]}`, "rejected", `""`},
		{"quotes_and_spaces", `{"passed":false,"gate_name":"design_review","reason":"needs \"threat model\" review","violations":[]}`, "rejected", `"needs \"threat model\" review"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := plugin.NewEmbeddedTransport()
			if err := tr.RegisterHandler("review", "evaluate", func(context.Context, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(tc.reply), nil
			}); err != nil {
				t.Fatal(err)
			}
			pm := plugin.NewPluginManager()
			pm.InsertTestPlugin("fixture-review", &plugin.ManagedPlugin{
				Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "fixture-review", Components: plugin.NewComponentMap(map[string]*plugin.Component{"review": {Enabled: true, Config: map[string]any{"review_kind_by_type": map[string][]string{"design_review": {"change"}}}}})}, Source: plugin.SourceProject},
				State:      plugin.StateActive, Transport: tr, ActiveComps: map[string]bool{"review": true},
			})
			gates := workergates.NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(plugin.NewComponentRouter(pm)))

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var out bytes.Buffer
			display, err := newDispatchOutput(ctx, &out, cancel)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := display.Close(); err != nil {
					t.Error(err)
				}
			}()
			finished := false
			defer func() {
				if !finished {
					display.finish()
				}
			}()
			ref := executor.LeaseRef{Token: "gate-fixture-token", Generation: "1"}
			run := executor.RunBinding{RunID: "gate-fixture", Attempt: 1, Placement: "adhoc", DispatchedAt: time.Now().UTC(), Lease: ref}
			binding := executor.LeaseBinding{Run: run, Lease: ref, TaskID: "fixture"}
			audit := &gateReasonAudit{}
			session, err := executor.NewRunEventSession(binding, display.wrap(executor.NewLegacyEventSink(binding, executor.LegacyEventPorts{Source: audit})), 1)
			if err != nil {
				t.Fatal(err)
			}
			lease := executor.TaskLease{TaskID: "fixture", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, Run: run, Contract: executor.TaskContract{GateNames: []string{"design_review"}}}
			runner := executor.NewRunnerRuntime(lease, &legacyWorkflowProvisioner{root: t.TempDir()}, gateReasonEngine{}, gates, executor.NewSinkTaskSource(session, audit))
			runErr := runner.Run(ctx)
			if len(audit.records) != 1 || audit.records[0].Outcome != tc.outcome || len(audit.records[0].Violations) != 0 {
				t.Fatalf("expected one acknowledged %s verdict without violations, got %+v (run error: %v)", tc.outcome, audit.records, runErr)
			}
			// Join the foreground writer before inspecting the buffer.
			display.finish()
			finished = true
			const prefix = `gate="design_review" provider="fixture-review" edge="gate->accept" evaluation_attempt=1 outcome=`
			want := prefix + tc.outcome + ` policy=none audit=confirmed class="" error_class="" reason="" diagnostic="" gate_reason=` + tc.quoted
			_, got, found := strings.Cut(out.String(), prefix)
			got, _, _ = strings.Cut(got, "\n")
			if !found || prefix+got != want || strings.Contains(out.String(), "\nfinding ") {
				t.Fatalf("dispatch gate line: got %q, want suffix %q", out.String(), want)
			}
			t.Logf("acknowledged dispatch gate line: %s", want)
		})
	}
}

func TestDispatchGateReasonEscaping(t *testing.T) {
	const explanation = "refused \"input\"\nreason=forged\x1b[31m"
	payload, err := json.Marshal(executor.GateEvaluationRecord{
		GateName: "fixture", Outcome: "rejected", GateReason: explanation,
		UnavailableReason: "unavailability sentinel", Diagnostic: "diagnostic sentinel",
	})
	if err != nil {
		t.Fatal(err)
	}
	line, err := dispatchEventText(dispatchDisplayEvent{event: executor.RunEvent{Kind: "gate_evaluation", Payload: payload}, confirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	const suffix = ` reason="unavailability sentinel" diagnostic="diagnostic sentinel" gate_reason="refused \"input\"\nreason=forged\x1b[31m"`
	if !strings.HasSuffix(line, suffix+"\n") || strings.Count(line, "\n") != 1 || strings.ContainsRune(line, '\x1b') {
		t.Fatalf("reason fields lost their values or escaped the gate line: %q", line)
	}
}
