package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func testLifecycleReceipt(t *testing.T, kind string) DispatchLifecycleReceipt {
	t.Helper()
	var binding DispatchLifecycleBinding
	if e := json.Unmarshal([]byte(lifecycleTestBinding), &binding); e != nil {
		t.Fatal(e)
	}
	if kind == "reopen" || kind == "restore" {
		binding.EscalationID = "escalation"
	}
	r := DispatchLifecycleReceipt{Version: 1, Binding: binding, EffectID: kind + "-effect", Kind: kind, CommandDigest: strings.Repeat("a", 64), AppliedGeneration: "1", Result: "applied", AcknowledgedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	if kind == "acceptance" {
		r.RequestDigest = strings.Repeat("b", 64)
		r.RunAdmission = &executor.RunAdmission{RunID: binding.RunID, DispatchedAt: r.AcknowledgedAt, Placement: "pool"}
		var e error
		r.CommandDigest, e = DispatchAcceptanceDigest(binding, r.RequestDigest)
		if e != nil {
			t.Fatal(e)
		}
	}
	if kind == "abandon" {
		r.SessionClosure = &DispatchSessionClosure{SessionID: binding.SessionID, PreparationID: binding.PreparationID, RunID: binding.RunID, PreviousStatus: "active", Status: "abandoned"}
	}
	return r
}

func TestDispatchLifecycleReceiptAndCommandAuthority(t *testing.T) {
	for _, kind := range []string{"reopen", "restore", "abandon", "seal_rejected", "acceptance"} {
		r := testLifecycleReceipt(t, kind)
		raw, _ := json.Marshal(r)
		if _, e := DecodeDispatchLifecycleReceipt(raw); e != nil {
			t.Fatal("canonical receipt refused", e)
		}
		if kind == "acceptance" {
			r.CommandDigest = strings.Repeat("f", 64)
			raw, _ = json.Marshal(r)
			if _, e := DecodeDispatchLifecycleReceipt(raw); e == nil {
				t.Fatal("acceptance receipt accepted the wrong command digest")
			}
		}
	}
	r := testLifecycleReceipt(t, "abandon")
	r.SessionClosure.RunID = "other"
	raw, _ := json.Marshal(r)
	if _, e := DecodeDispatchLifecycleReceipt(raw); e == nil {
		t.Fatal("foreign session closure admitted")
	}
	reason, actor := "reason", "actor"
	command := DispatchLifecycleCommand{Kind: "reopen", Reason: &reason, Actor: &actor}
	r.Binding.EscalationID = "escalation"
	digest, e := DispatchLifecycleCommandDigest(r.Binding, command)
	if e != nil {
		t.Fatal(e)
	}
	p := DispatchLifecycleApplyParams{Version: 1, Binding: r.Binding, Handle: DispatchLifecycleHandle{Generation: "2", ClaimID: "claim", Token: "private-wire-canary"}, EffectID: "effect", CommandDigest: digest, Command: command, ExpectedProviderNamespace: "namespace"}
	raw, _ = json.Marshal(p)
	if _, e := DecodeDispatchLifecycleApplyParams(raw); e != nil {
		t.Fatal(e)
	}
	p.Command.Kind = "restore"
	raw, _ = json.Marshal(p)
	if _, e := DecodeDispatchLifecycleApplyParams(raw); e == nil {
		t.Fatal("changed command retained original digest")
	}
}

func TestDispatchLifecycleSnapshotPhases(t *testing.T) {
	base := testLifecycleReceipt(t, "reopen")
	p := DispatchLifecycleReadResult{Version: 1, Binding: base.Binding, Handle: DispatchLifecycleHandle{Generation: "2", ClaimID: "claim", Token: "token"}, ProviderNamespace: "namespace", Phase: "open", Receipts: []DispatchLifecycleReceipt{base}}
	raw, _ := json.Marshal(p)
	if _, e := DecodeDispatchLifecycleReadResult(raw); e != nil {
		t.Fatal(e)
	}
	for _, mutate := range []func(*DispatchLifecycleReadResult){func(p *DispatchLifecycleReadResult) { p.Phase = "accepted" }, func(p *DispatchLifecycleReadResult) { p.Receipts = append(p.Receipts, p.Receipts[0]) }, func(p *DispatchLifecycleReadResult) { p.Receipts[0].AppliedGeneration = "3" }, func(p *DispatchLifecycleReadResult) { p.Receipts[0].Binding.RunID = "other" }} {
		copy := p
		copy.Receipts = append([]DispatchLifecycleReceipt(nil), p.Receipts...)
		mutate(&copy)
		raw, _ = json.Marshal(copy)
		if _, e := DecodeDispatchLifecycleReadResult(raw); e == nil {
			t.Fatal("contradictory receipt snapshot admitted")
		}
	}
}

func TestDispatchReopenRequiresEscalationIdentity(t *testing.T) {
	r := testLifecycleReceipt(t, "reopen")
	r.Binding.EscalationID = ""
	raw, _ := json.Marshal(r)
	if _, e := DecodeDispatchLifecycleReceipt(raw); e == nil {
		t.Fatal("reopen receipt admitted without redispatch occurrence identity")
	}
}

func TestDispatchReceiptUTCWireOffsets(t *testing.T) {
	r := testLifecycleReceipt(t, "abandon")
	raw, _ := json.Marshal(r)
	for _, offset := range []string{"+00:00", "+01:00"} {
		wire := strings.Replace(string(raw), "2026-10-01T00:00:00Z", "2026-10-01T00:00:00"+offset, 1)
		_, err := DecodeDispatchLifecycleReceipt([]byte(wire))
		if (err != nil) != (offset != "+00:00") {
			t.Fatal("receipt UTC validation depends on location name rather than offset")
		}
	}
}
