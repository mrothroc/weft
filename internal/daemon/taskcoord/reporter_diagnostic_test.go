package taskcoord

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestReporterTypedFailureDiagnosticCommand(t *testing.T) {
	for _, message := range []string{"", "operator explanation"} {
		t.Run(message, func(t *testing.T) {
			a, _ := transportFixture(t)
			ctx := t.Context()
			reserve, err := a.Request("reserve", struct{}{})
			if err != nil {
				t.Fatal(err)
			}
			op := Operation(reserve)
			if err = a.Authority.RecordIntent(ctx, a.Grant, op, adhoclease.Acquiring); err != nil {
				t.Fatal(err)
			}
			if err = a.Authority.WithGrantEffect(ctx, a.Grant, op, adhoclease.Acquiring, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			if err = a.Authority.Confirm(ctx, a.Grant, op, a.Authority.Receipt(a.Grant, op)); err != nil {
				t.Fatal(err)
			}
			if err = a.Authority.RememberTaskReservation(ctx, a.Grant, a.Binding, op, json.RawMessage(`{"fixture":"reserved"}`)); err != nil {
				t.Fatal(err)
			}
			if err = a.Authority.ActivateTaskBinding(ctx, a.Grant, a.Binding); err != nil {
				t.Fatal(err)
			}
			sentinel := errors.New("command observed")
			calls := 0
			a.Call = func(_ context.Context, _ string, raw json.RawMessage) (json.RawMessage, error) {
				calls++
				var params daemonproto.AdhocEffectParams
				if err := json.Unmarshal(raw, &params); err != nil {
					t.Fatal(err)
				}
				command, err := daemonproto.DecodeTaskAdhocCommand(params.Operation.Command)
				if err != nil {
					t.Fatal(err)
				}
				want := "stable reason"
				if command.Message != want || command.Event == nil || command.Event.Diagnostic == nil || command.Event.Diagnostic.Message != message || !command.Event.Diagnostic.MessageTruncated {
					t.Fatalf("typed command changed: %+v", command)
				}
				return nil, sentinel
			}
			reporter, err := NewReporter(a, &ackReporterSource{})
			if err != nil {
				t.Fatal(err)
			}
			ctx = executor.WithLeaseBinding(ctx, a.Grant.Binding())
			err = reporter.Escalate(ctx, a.Grant.Run.Lease.Token, executor.EscalationEvent{Reason: "stable reason", Diagnostic: &executor.FailureDiagnostic{Reason: "stable reason", Message: message, MessageTruncated: true}})
			if !errors.Is(err, sentinel) || calls != 1 {
				t.Fatal("report did not reach command boundary", err, calls)
			}
		})
	}
}
