package taskcoord

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func activeCompleteFixture(t *testing.T) (*Adapter, *adhoclease.EffectAttachment) {
	t.Helper()
	a, attachment := transportFixture(t)
	a.Call = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != daemonproto.MethodTaskAdhocReserve && method != daemonproto.MethodTaskAdhocApply {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_invalid")
		}
		p, err := daemonproto.DecodeAdhocEffectParams(raw)
		if err != nil {
			return nil, err
		}
		receipt, err := daemonproto.NewAdhocEffectReceipt(p, "reserved", "")
		if err != nil {
			return nil, err
		}
		return json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: receipt})
	}
	reserve, err := a.Request("reserve", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Execute(t.Context(), reserve); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if err = a.Authority.ActivateTaskBinding(t.Context(), a.Grant, a.Binding); err != nil {
		t.Fatalf("activate task binding: %v", err)
	}
	return a, attachment
}

func TestCompleteRefusalIsUnsubmittedWithProviderReason(t *testing.T) {
	a, _ := activeCompleteFixture(t)
	const reason = "provider rejected completion: acceptance evidence missing"
	request, err := a.Request("complete", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	a.Call = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != daemonproto.MethodTaskAdhocApply {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_invalid")
		}
		p, err := daemonproto.DecodeAdhocEffectParams(raw)
		if err != nil {
			return nil, err
		}
		receipt, err := daemonproto.NewAdhocEffectReceipt(p, "refused", reason)
		if err != nil {
			return nil, err
		}
		return json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: receipt})
	}
	receipt, err := a.Execute(t.Context(), request)
	if err == nil || receipt.Version == 0 || receipt.Phase != "refused" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	if !executor.TerminalReportWasUnsubmitted(err) {
		t.Fatalf("complete refusal is not unsubmitted: %v", err)
	}
	got, ok := executor.TerminalReportRejection(err)
	if !ok || got != reason {
		t.Fatalf("rejection reason=%q ok=%t err=%v", got, ok, err)
	}
	if _, reportErr := executor.TerminalReportFailure(executor.TerminalReportComplete, err).(*executor.TerminalReportError); reportErr {
		t.Fatalf("unsubmitted refusal became delivery-unconfirmed error: %v", err)
	}
}

func TestCompleteRefusalJournalFailureIsNotConfirmedRefusal(t *testing.T) {
	a, attachment := activeCompleteFixture(t)
	const reason = "provider rejected completion: journal test"
	request, err := a.Request("complete", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	a.Call = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != daemonproto.MethodTaskAdhocApply {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_invalid")
		}
		p, err := daemonproto.DecodeAdhocEffectParams(raw)
		if err != nil {
			return nil, err
		}
		receipt, err := daemonproto.NewAdhocEffectReceipt(p, "refused", reason)
		if err != nil {
			return nil, err
		}
		return json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: receipt})
	}
	db, err := sql.Open("sqlite", attachment.Locator())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.ExecContext(t.Context(), `CREATE TRIGGER reject_complete_refusal_journal
BEFORE UPDATE OF outcome ON adhoc_issued_references
WHEN NEW.outcome IS NOT NULL
BEGIN
  SELECT RAISE(ABORT, 'refusal journal unavailable');
END`); err != nil {
		t.Fatal(err)
	}
	receipt, err := a.Execute(t.Context(), request)
	if err == nil || receipt.Phase != "refused" || receipt.Version == 0 {
		t.Fatalf("journal write failure lost: receipt=%+v err=%v", receipt, err)
	}
	if !strings.Contains(err.Error(), "refusal journal unavailable") {
		t.Fatalf("journal error hidden: %v", err)
	}
	if executor.TerminalReportWasUnsubmitted(err) {
		t.Fatalf("journal write failure reported as confirmed refusal: %v", err)
	}
	if _, ok := executor.TerminalReportRejection(err); ok {
		t.Fatalf("journal write failure carried a confirmed rejection reason: %v", err)
	}
	report := executor.TerminalReportFailure(executor.TerminalReportComplete, err)
	if _, ok := report.(*executor.TerminalReportError); !ok {
		t.Fatalf("journal write failure should require delivery-unconfirmed recovery: %T %v", report, report)
	}
}
