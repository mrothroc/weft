package conformancetest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

type AdhocObservation struct {
	Effects, Slots, Cancelled int
	Progress                  int
	Guard                     bool
}
type AdhocFixture struct {
	Scope               daemonproto.AdhocEffectScope
	Invoke              func(context.Context, string, json.RawMessage) (json.RawMessage, error)
	Observe             func() AdhocObservation
	Restart             func()
	Relaunch            func(daemonproto.AdhocLaunchBootstrap)
	HostResourcesAbsent func() bool
	SetKeys             func(map[string]daemonproto.AdhocVerificationKey)
}
type AdhocFactory func(*testing.T, *AdhocIssuer) AdhocFixture

func adhocCall(t *testing.T, f AdhocFixture, method string, p daemonproto.AdhocEffectParams) daemonproto.AdhocEffectResult {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	response, err := f.Invoke(t.Context(), method, raw)
	if err != nil {
		t.Fatal(err)
	}
	r, err := daemonproto.DecodeAdhocEffectResult(response, p)
	if err != nil {
		t.Fatal(err)
	}
	if r.Receipt.Phase == "refused" {
		t.Fatalf("positive conformance operation %s was refused: %s", p.Operation.Kind, r.Receipt.Refusal)
	}
	return r
}
func adhocCancel(t *testing.T, f AdhocFixture, p daemonproto.AdhocCancelParams) daemonproto.AdhocCancelResult {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	response, err := f.Invoke(t.Context(), daemonproto.MethodTaskAdhocCancel, raw)
	if err != nil {
		t.Fatal(err)
	}
	r, err := daemonproto.DecodeAdhocCancelResult(response, p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func adhocRefusal(t *testing.T, f AdhocFixture, method string, p any, kind string) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	before := f.Observe()
	_, err = f.Invoke(t.Context(), method, raw)
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.ErrorKind() != kind {
		t.Fatalf("refusal=%v want kind=%s", err, kind)
	}
	if after := f.Observe(); after != before {
		t.Fatalf("typed refusal changed provider state: before=%+v after=%+v", before, after)
	}
}

// RunAdhocEffects exercises a provider's native atomic slot/effect implementation.
// Each case receives independent state. Required callbacks never silently skip.
func RunAdhocEffects(t *testing.T, factory AdhocFactory) {
	t.Helper()
	cases := []string{"contract-required", "issuer-authentication", "request-binding", "namespace-lifetime", "cross-lease", "expiry-boundary", "reserve-apply-release-cancel", "exact-replay", "conflicting-reuse", "concurrent-consume", "cancel-before-delayed-delivery", "lost-commit-reply", "lost-cancel-reply", "provider-restart", "receipt-retention", "without-host-storage", "scope", "canonical-digest-vectors", "stale-reference", "retry-skew-boundary", "cancel-consume-race", "host-restart-before-provider-commit", "stage-witness", "redaction", "command-strict-detail", "progress-replay", "selected-terminal", "cannot-remint-operation", "cancel-after-commit"}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			i := NewAdhocIssuer(t)
			f := factory(t, i)
			if f.Invoke == nil || f.Observe == nil || f.Restart == nil || f.HostResourcesAbsent == nil || f.SetKeys == nil {
				t.Fatal("incomplete ad hoc conformance fixture")
			}
			reserve := i.Sign(t, i.Operation(f.Scope, "reserve", "reserve"))
			switch name {
			case "contract-required":
				adhocRefusal(t, f, daemonproto.MethodTaskAdhocContract, struct{}{}, "adhoc_reference_required")
				raw, err := f.Invoke(t.Context(), daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
				if err != nil {
					t.Fatal(err)
				}
				if _, err = daemonproto.DecodeAdhocContractResult(raw); err != nil {
					t.Fatal(err)
				}
			case "scope":
				request := daemonproto.AdhocScopeParams{Version: 2, TaskRef: f.Scope.TaskRef, ExpectedScope: f.Scope.Attachment()}
				raw, _ := json.Marshal(request)
				response, err := f.Invoke(t.Context(), daemonproto.MethodTaskAdhocScope, raw)
				if err != nil {
					t.Fatal(err)
				}
				scope, err := daemonproto.DecodeAdhocScopeResult(response, request)
				if err != nil || scope.AdhocEffectScope != f.Scope {
					t.Fatalf("scope: %+v %v", scope, err)
				}
				op := reserve.Operation
				op.Scope.ProviderPartition = "other-partition"
				adhocRefusal(t, f, daemonproto.MethodTaskAdhocReserve, i.Sign(t, op), "adhoc_reference_scope_mismatch")
			case "canonical-digest-vectors":
				RunCanonicalJSON(t)
			case "stale-reference":
				keys := i.Keys(f.Scope.Audience)
				key := keys["fixture-key"]
				key.HistoryOnly = true
				keys["fixture-key"] = key
				f.SetKeys(keys)
				adhocRefusal(t, f, daemonproto.MethodTaskAdhocReserve, reserve, "adhoc_reference_stale")
			case "retry-skew-boundary":
				// Native adapter retry tests additionally abort the first callback.
				i.Now = reserve.Reference.Claims.AdmitUntil
				adhocRefusal(t, f, daemonproto.MethodTaskAdhocReserve, reserve, "adhoc_reference_expired")
			case "host-restart-before-provider-commit":
				// Keep the immutable right while reattaching trusted public keys;
				// the real-host suite separately reopens its durable authority.
				f.SetKeys(i.Keys(f.Scope.Audience))
				f.Restart()
				adhocCall(t, f, daemonproto.MethodTaskAdhocReserve, reserve)
			case "stage-witness":
				reserve.Operation.Kind = "artifact"
				reserve.Operation.Mode = "active"
				reserve.Operation.BindingPhase = "active"
				reserve.Operation.Stage = &daemonproto.AdhocStageWitness{Version: 1}
				raw, _ := json.Marshal(reserve)
				if _, err := f.Invoke(t.Context(), daemonproto.MethodTaskAdhocApply, raw); err == nil {
					t.Fatal("unbound stage proof accepted")
				}
			case "redaction":
				raw := json.RawMessage(`{"operation":{"private-malformed-secret":true},"reference":null}`)
				_, err := f.Invoke(t.Context(), daemonproto.MethodTaskAdhocApply, raw)
				var pe *transport.ProtocolError
				if !errors.As(err, &pe) {
					t.Fatal("malformed input lacks typed refusal")
				}
				rendered, _ := json.Marshal(pe)
				if strings.Contains(string(rendered), "private-malformed-secret") {
					t.Fatal("malformed field leaked into diagnostics")
				}
			case "command-strict-detail":
				const sentinel = "command-strict-detail-canary"
				// An unknown key inside operation.command is refused with the
				// command-relative strict rule and path, never the field value.
				modified := reserve
				modified.Operation.Command = json.RawMessage(`{"message":"` + sentinel + `","gate":{"unknown_command_key":"` + sentinel + `"}}`)
				raw, _ := json.Marshal(modified)
				_, err := f.Invoke(t.Context(), daemonproto.MethodTaskAdhocApply, raw)
				var detail *transport.ProtocolError
				if !errors.As(err, &detail) || detail.ErrorKind() != "adhoc_reference_invalid" {
					t.Fatalf("command strict refusal: got %v", err)
				}
				if detail.Details["rule"] != "unknown_field" || detail.Details["path"] != "$.gate.unknown_command_key" {
					t.Fatalf("command strict details: got %+v", detail.Details)
				}
				rendered, _ := json.Marshal(detail)
				for _, secret := range []string{sentinel, reserve.Reference.Signature} {
					if strings.Contains(string(rendered), secret) {
						t.Fatalf("command strict refusal leaked %q: %s", secret, rendered)
					}
				}
				// An unknown envelope key is a bare refusal: no strict rule or path,
				// and its name never enters the rendering.
				envelope := struct {
					Operation      daemonproto.AdhocEffectOperation `json:"operation"`
					Reference      daemonproto.AdhocEffectReference `json:"reference"`
					EnvelopeSecret json.RawMessage                  `json:"envelope_private_key"`
				}{reserve.Operation, reserve.Reference, json.RawMessage(`true`)}
				raw, _ = json.Marshal(envelope)
				_, err = f.Invoke(t.Context(), daemonproto.MethodTaskAdhocApply, raw)
				var bare *transport.ProtocolError
				if !errors.As(err, &bare) || bare.ErrorKind() != "adhoc_reference_invalid" {
					t.Fatalf("envelope strict refusal: got %v", err)
				}
				if _, ok := bare.Details["rule"]; ok {
					t.Fatalf("envelope refusal carried strict rule: %+v", bare.Details)
				}
				if _, ok := bare.Details["path"]; ok {
					t.Fatalf("envelope refusal carried strict path: %+v", bare.Details)
				}
				rendered, _ = json.Marshal(bare)
				if strings.Contains(string(rendered), "envelope_private_key") {
					t.Fatalf("envelope refusal leaked the unknown key: %s", rendered)
				}
			case "cannot-remint-operation":
				adhocCall(t, f, daemonproto.MethodTaskAdhocReserve, reserve)
				adhocCall(t, f, daemonproto.MethodTaskAdhocApply, i.Sign(t, i.Operation(f.Scope, "activate", "activate")))
				request := i.Sign(t, i.Operation(f.Scope, "progress", "unique-operation"))
				adhocCall(t, f, daemonproto.MethodTaskAdhocApply, request)
				adhocRefusal(t, f, daemonproto.MethodTaskAdhocApply, i.Sign(t, request.Operation), "adhoc_reference_reused")
			case "cancel-after-commit":
				first := adhocCall(t, f, daemonproto.MethodTaskAdhocReserve, reserve)
				control := i.Cancel(t, reserve)
				result := adhocCancel(t, f, control)
				if result.Receipt.Outcome != "already_committed" || !result.Historical {
					t.Fatal("cancellation hid an earlier commit")
				}
				var original daemonproto.AdhocEffectReceipt
				if err := daemonproto.DecodeClosed(result.Receipt.Receipt, &original); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(original, first.Receipt) || f.Observe().Effects != 1 {
					t.Fatal("cancellation changed a committed effect")
				}
			case "selected-terminal":
				adhocCall(t, f, daemonproto.MethodTaskAdhocReserve, reserve)
				adhocCall(t, f, daemonproto.MethodTaskAdhocApply, i.Sign(t, i.Operation(f.Scope, "activate", "activate")))
				op := i.Operation(f.Scope, "escalate", "selected-terminal")
				op.Command = json.RawMessage(`{"message":"decision required"}`)
				result := adhocCall(t, f, daemonproto.MethodTaskAdhocApply, i.Sign(t, op))
				if result.Receipt.Phase != "closing" {
					t.Fatal("terminal did not close policy phase")
				}
				other := i.Sign(t, i.Operation(f.Scope, "fail", "competing-terminal"))
				raw, _ := json.Marshal(other)
				response, err := f.Invoke(t.Context(), daemonproto.MethodTaskAdhocApply, raw)
				if err == nil {
					r, e := daemonproto.DecodeAdhocEffectResult(response, other)
					if e != nil || r.Receipt.Phase != "refused" {
						t.Fatalf("competing terminal accepted: %+v %v", r, e)
					}
				}
				if f.Observe().Effects != 3 {
					t.Fatal("more than one terminal policy effect")
				}
			case "progress-replay":
				adhocCall(t, f, daemonproto.MethodTaskAdhocReserve, reserve)
				adhocCall(t, f, daemonproto.MethodTaskAdhocApply, i.Sign(t, i.Operation(f.Scope, "activate", "activate")))
				op := i.Operation(f.Scope, "progress", "progress")
				op.Command = json.RawMessage(`{"message":"repeatable policy effect","percentage":25}`)
				request := i.Sign(t, op)
				before := f.Observe().Progress
				first := adhocCall(t, f, daemonproto.MethodTaskAdhocApply, request)
				for _, method := range []string{daemonproto.MethodTaskAdhocApply, daemonproto.MethodTaskAdhocInspect} {
					again := adhocCall(t, f, method, request)
					if !again.Historical || !reflect.DeepEqual(first.Receipt, again.Receipt) {
						t.Fatal("progress replay changed historical receipt")
					}
				}
				if f.Observe().Progress != before+1 {
					t.Fatal("repeatable policy effect executed twice")
				}
			case "cancel-consume-race":
				type reply struct {
					raw    json.RawMessage
					err    error
					cancel bool
				}
				replies := make(chan reply, 2)
				control := i.Cancel(t, reserve)
				for _, cancel := range []bool{false, true} {
					go func(cancel bool) {
						method := daemonproto.MethodTaskAdhocReserve
						var value any = reserve
						if cancel {
							method = daemonproto.MethodTaskAdhocCancel
							value = control
						}
						raw, _ := json.Marshal(value)
						r, e := f.Invoke(t.Context(), method, raw)
						replies <- reply{r, e, cancel}
					}(cancel)
				}
				for range 2 {
					r := <-replies
					if r.cancel {
						if r.err != nil {
							t.Fatal(r.err)
						}
						if _, err := daemonproto.DecodeAdhocCancelResult(r.raw, control); err != nil {
							t.Fatal(err)
						}
					} else if r.err != nil {
						var pe *transport.ProtocolError
						if !errors.As(r.err, &pe) || pe.ErrorKind() != "adhoc_reference_cancelled" {
							t.Fatal(r.err)
						}
					} else if _, err := daemonproto.DecodeAdhocEffectResult(r.raw, reserve); err != nil {
						t.Fatal(err)
					}
				}
				o := f.Observe()
				if o.Slots != 1 || (o.Effects != 1 || o.Cancelled != 0 || !o.Guard) && (o.Effects != 0 || o.Cancelled != 1 || o.Guard) {
					t.Fatalf("cancel/effect split unique slot: %+v", o)
				}
			case "issuer-authentication":
				reserve.Reference.Signature = base64.RawURLEncoding.EncodeToString(make([]byte, 64))
				adhocRefusal(t, f, daemonproto.MethodTaskAdhocReserve, reserve, "adhoc_reference_issuer_untrusted")
			case "request-binding", "conflicting-reuse":
				if name == "conflicting-reuse" {
					adhocCall(t, f, daemonproto.MethodTaskAdhocReserve, reserve)
				}
				reserve.Operation.Command = json.RawMessage(`{"message":"changed"}`)
				if name == "conflicting-reuse" {
					reserve = i.Resign(t, reserve)
				}
				adhocRefusal(t, f, daemonproto.MethodTaskAdhocReserve, reserve, "adhoc_reference_reused")
			case "namespace-lifetime":
				op := reserve.Operation
				op.Scope.TaskLifetime = "different-lifetime"
				adhocRefusal(t, f, daemonproto.MethodTaskAdhocReserve, i.Sign(t, op), "adhoc_reference_stale")
			case "cross-lease":
				adhocCall(t, f, daemonproto.MethodTaskAdhocReserve, reserve)
				op := i.Operation(f.Scope, "activate", "cross-lease-operation")
				op.LeaseGeneration = "2"
				adhocRefusal(t, f, daemonproto.MethodTaskAdhocApply, i.Sign(t, op), "adhoc_reference_cross_lease")
			case "expiry-boundary":
				i.Now = reserve.Reference.Claims.AdmitUntil
				adhocRefusal(t, f, daemonproto.MethodTaskAdhocReserve, reserve, "adhoc_reference_expired")
			case "reserve-apply-release-cancel", "receipt-retention", "without-host-storage":
				if name == "without-host-storage" && !f.HostResourcesAbsent() {
					t.Fatal("provider has host storage resources")
				}
				adhocCall(t, f, daemonproto.MethodTaskAdhocReserve, reserve)
				adhocCall(t, f, daemonproto.MethodTaskAdhocApply, i.Sign(t, i.Operation(f.Scope, "activate", "activate")))
				adhocCall(t, f, daemonproto.MethodTaskAdhocRelease, i.Sign(t, i.Operation(f.Scope, "release", "release")))
				q := i.Sign(t, i.Operation(f.Scope, "progress", "cancelled-operation"))
				c := adhocCancel(t, f, i.Cancel(t, q))
				if c.Receipt.Outcome != "cancelled" {
					t.Fatal("cancel did not persist tombstone")
				}
				if got := f.Observe(); got.Guard || got.Effects != 3 || got.Slots != 4 || got.Cancelled != 1 {
					t.Fatalf("wrong atomic ledger/effects: %+v", got)
				}
				if name == "receipt-retention" {
					f.Restart()
					r := adhocCall(t, f, daemonproto.MethodTaskAdhocInspect, reserve)
					if !r.Historical {
						t.Fatal("release/restart lost retained receipt")
					}
				}
			case "exact-replay", "lost-commit-reply", "provider-restart":
				first := adhocCall(t, f, daemonproto.MethodTaskAdhocReserve, reserve)
				if first.Historical {
					t.Fatal("first commit marked historical")
				}
				f.Restart()
				i.Now = reserve.Reference.Claims.AdmitUntil
				for _, method := range []string{daemonproto.MethodTaskAdhocReserve, daemonproto.MethodTaskAdhocInspect} {
					again := adhocCall(t, f, method, reserve)
					if !again.Historical || !reflect.DeepEqual(first.Receipt, again.Receipt) || f.Observe().Effects != 1 {
						t.Fatal("historical replay changed receipt or repeated effect")
					}
				}
			case "cancel-before-delayed-delivery", "lost-cancel-reply":
				control := i.Cancel(t, reserve)
				first := adhocCancel(t, f, control)
				f.Restart()
				again := adhocCancel(t, f, control)
				if !again.Historical || !reflect.DeepEqual(first.Receipt, again.Receipt) {
					t.Fatal("cancellation tombstone not immutable")
				}
				adhocRefusal(t, f, daemonproto.MethodTaskAdhocReserve, reserve, "adhoc_reference_cancelled")
				if f.Observe().Effects != 0 {
					t.Fatal("delayed delivery crossed cancellation")
				}
			case "concurrent-consume":
				failures := make(chan error, 8)
				raw, err := json.Marshal(reserve)
				if err != nil {
					t.Fatal(err)
				}
				var group sync.WaitGroup
				for range 8 {
					group.Add(1)
					go func() {
						defer group.Done()
						response, e := f.Invoke(t.Context(), daemonproto.MethodTaskAdhocReserve, raw)
						if e == nil {
							_, e = daemonproto.DecodeAdhocEffectResult(response, reserve)
						}
						failures <- e
					}()
				}
				group.Wait()
				close(failures)
				for e := range failures {
					if e != nil {
						t.Fatal(e)
					}
				}
				if got := f.Observe(); got.Effects != 1 || got.Slots != 1 {
					t.Fatalf("duplicate consumption: %+v", got)
				}
			}
		})
	}
}
