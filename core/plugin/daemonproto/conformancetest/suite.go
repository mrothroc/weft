package conformancetest

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

type client struct {
	Fixture
	namespace string
	reserve   daemonproto.WorkSessionReserveParams
	grant     daemonproto.WorkSessionReserveResult
	binding   daemonproto.DispatchLifecycleBinding
	handle    daemonproto.DispatchLifecycleHandle
}

func marshal(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func call[R any](t *testing.T, c *client, method string, request any) R {
	t.Helper()
	var zero R
	raw, err := c.Invoke(t.Context(), method, marshal(t, request))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := daemonproto.DecodeDispatchLifecycleResponse(request, raw)
	if err != nil {
		t.Fatalf("%s response: %v", method, err)
	}
	result, ok := decoded.(R)
	if !ok {
		t.Fatal("response type mismatch")
		return zero
	}
	return result
}

func requireLifecycleAdvertisement(t *testing.T, c *client) daemonproto.DispatchLifecycleContractResult {
	t.Helper()
	contract := call[daemonproto.DispatchLifecycleContractResult](t, c, daemonproto.MethodDispatchLifecycleContract, daemonproto.DispatchLifecycleContractParams{Version: 1})
	if contract.Version != daemonproto.DispatchLifecycleContractResultVersion {
		t.Fatal("provider must advertise guarded dispatch modes in lifecycle result v2")
	}
	return contract
}

func prepare(t *testing.T, factory Factory, scenario Scenario, open bool) *client {
	t.Helper()
	f := factory(t, scenario)
	if f.Invoke == nil || f.Accept == nil || f.AcceptedCount == nil || f.BuildAcceptanceRequest == nil {
		t.Fatal("incomplete conformance fixture")
	}
	c := &client{Fixture: f}
	contract := requireLifecycleAdvertisement(t, c)
	c.namespace = contract.ProviderNamespace
	metadata := map[string]string{}
	if f.EscalationID != "" {
		metadata["escalation_id"] = f.EscalationID
	}
	c.reserve = daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "preparation", ExpectedProviderNamespace: c.namespace, Begin: daemonproto.DispatchSessionBegin{TaskID: f.TaskID, RepoRoot: f.RepoRoot, AgentID: "conformance", ExecutionSource: string(scenario), Metadata: metadata}}
	if f.OutsideDecisionContext && scenario == ScenarioRedispatch {
		p := daemonproto.OutsideDecisionContextParams{Version: 1, ExpectedProviderNamespace: c.namespace, RepoRoot: f.RepoRoot, EntityRef: f.TaskID, DecisionID: f.EscalationID}
		body, e := c.Invoke(t.Context(), daemonproto.MethodOutsideDecisionContext, marshal(t, p))
		if e != nil {
			t.Fatal(e)
		}
		value, e := daemonproto.DecodeOutsideDecisionResponse(p, body)
		if e != nil {
			t.Fatal(e)
		}
		view := value.(daemonproto.OutsideDecisionContextResult)
		if !view.RedispatchEligible || len(view.Decisions) != 1 || view.Decisions[0].ID != f.EscalationID {
			t.Fatal("ineligible context fixture")
		}
		c.reserve.Begin.Metadata["settlement_contract"] = daemonproto.DispatchSettlementContract
		c.reserve.Begin.Metadata["escalation_revision"] = view.Decisions[0].Revision
		c.reserve.Begin.Metadata[daemonproto.OutsideDecisionContextRevision] = view.ContextRevision
	}
	c.grant = call[daemonproto.WorkSessionReserveResult](t, c, daemonproto.MethodWorkSessionReserve, c.reserve)
	c.binding = daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: f.RepoRoot, AdmissionKey: "operation", ProviderAdmissionKey: "provider-key", RunID: "run", InputDigest: strings.Repeat("a", 64), TaskID: f.TaskID, EscalationID: f.EscalationID, SessionID: c.grant.SessionID, PreparationID: c.grant.PreparationID, RepoRoot: f.RepoRoot}
	if open {
		c.open(t, c.binding, c.grant, "1", "claim")
	}
	return c
}
func (c *client) open(t *testing.T, b daemonproto.DispatchLifecycleBinding, g daemonproto.WorkSessionReserveResult, generation, claim string) {
	t.Helper()
	reply := call[daemonproto.DispatchLifecycleOpenResult](t, c, daemonproto.MethodDispatchLifecycleOpen, daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: b, Generation: generation, ClaimID: claim, OwnershipToken: g.OwnershipToken, ExpectedProviderNamespace: c.namespace})
	c.binding = b
	c.handle = reply.Handle
}
func (c *client) read(t *testing.T) daemonproto.DispatchLifecycleReadResult {
	t.Helper()
	return call[daemonproto.DispatchLifecycleReadResult](t, c, daemonproto.MethodDispatchLifecycleRead, daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: c.binding, Handle: c.handle, ExpectedProviderNamespace: c.namespace})
}
func (c *client) apply(t *testing.T, kind, effect string) daemonproto.DispatchLifecycleApplyResult {
	t.Helper()
	command := daemonproto.DispatchLifecycleCommand{Kind: kind}
	if kind == "reopen" || kind == "restore" {
		actor, reason := c.Actor, "retry"
		if actor == "" {
			t.Fatal("missing permitted lifecycle actor")
		}
		command.Actor = &actor
		command.Reason = &reason
	}
	digest, err := daemonproto.DispatchLifecycleCommandDigest(c.binding, command)
	if err != nil {
		t.Fatal(err)
	}
	return call[daemonproto.DispatchLifecycleApplyResult](t, c, daemonproto.MethodDispatchLifecycleApply, daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: c.binding, Handle: c.handle, ExpectedProviderNamespace: c.namespace, EffectID: effect, CommandDigest: digest, Command: command})
}
func (c *client) acceptance(t *testing.T) Acceptance {
	t.Helper()
	raw, err := c.BuildAcceptanceRequest(t.Context(), c.binding)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := daemonproto.DispatchRequestDigest(raw)
	if err != nil {
		t.Fatal(err)
	}
	return Acceptance{Binding: c.binding, Handle: c.handle, OwnershipToken: c.grant.OwnershipToken, ExpectedProviderNamespace: c.namespace, EffectID: "acceptance", Request: raw, RequestDigest: digest}
}
func accept(t *testing.T, c *client, a Acceptance) daemonproto.DispatchLifecycleReceipt {
	t.Helper()
	r, err := c.Accept(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeDispatchLifecycleReceipt(marshal(t, r)); err != nil {
		t.Fatal(err)
	}
	if r.Binding != a.Binding || r.EffectID != a.EffectID || r.RequestDigest != a.RequestDigest || r.Kind != "acceptance" {
		t.Fatal("acceptance receipt identity mismatch")
	}
	return r
}
func refusal(t *testing.T, err error, kind string) {
	t.Helper()
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != kind {
		t.Fatalf("expected typed refusal %s, got %v", kind, err)
	}
}
func same(t *testing.T, a, b any) {
	t.Helper()
	if !reflect.DeepEqual(a, b) {
		t.Fatal("retained evidence changed on replay")
	}
}

// Run exercises receipt, ownership, replay and strict-ingress guarantees against
// fresh provider fixtures. Acceptance adapters must validate their full response.
func Run(t *testing.T, factory Factory) {
	t.Helper()
	if factory == nil {
		t.Fatal("missing provider factory")
	}
	t.Run("guarded-dispatch-mode-advertisement", func(t *testing.T) {
		requireLifecycleAdvertisement(t, &client{Fixture: factory(t, ScenarioEnqueue)})
	})
	RunCanonicalJSON(t)
	t.Run("acceptance-lost-reply-replay", func(t *testing.T) {
		c := prepare(t, factory, ScenarioEnqueue, true)
		a := c.acceptance(t)
		lost := errors.New("lost reply")
		drop := true
		invoke := func() (daemonproto.DispatchLifecycleReceipt, error) {
			r, err := c.Accept(t.Context(), a)
			if err == nil && drop {
				drop = false
				return daemonproto.DispatchLifecycleReceipt{}, lost
			}
			return r, err
		}
		if _, err := invoke(); !errors.Is(err, lost) {
			t.Fatalf("lost reply=%v", err)
		}
		snapshot := c.read(t)
		if snapshot.Phase != "accepted" || len(snapshot.Receipts) != 1 {
			t.Fatal("lost reply discarded acceptance")
		}
		replay, err := invoke()
		if err != nil {
			t.Fatal(err)
		}
		same(t, snapshot.Receipts[0], replay)
		accepted := accept(t, c, a)
		same(t, replay, accepted)
		count, err := c.AcceptedCount(t.Context())
		if err != nil || count != 1 {
			t.Fatalf("committed admissions=%d error=%v", count, err)
		}
	})
	t.Run("stale-handle-before-duplicate", func(t *testing.T) {
		c := prepare(t, factory, ScenarioEnqueue, true)
		a := c.acceptance(t)
		accept(t, c, a)
		c.open(t, c.binding, c.grant, "2", "successor")
		_, err := c.Accept(t.Context(), a)
		refusal(t, err, daemonproto.ErrorKindLifecycleFenced)
	})
	t.Run("exclusive-reservation-conditional-release", func(t *testing.T) {
		c := prepare(t, factory, ScenarioEnqueue, true)
		competing := c.reserve
		competing.PreparationID = "competing"
		_, err := c.Invoke(t.Context(), daemonproto.MethodWorkSessionReserve, marshal(t, competing))
		refusal(t, err, daemonproto.ErrorKindSessionReserved)
		release := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: c.grant.PreparationID, SessionID: c.grant.SessionID, OwnershipToken: "foreign", ExpectedProviderNamespace: c.namespace}
		_, err = c.Invoke(t.Context(), daemonproto.MethodWorkSessionRelease, marshal(t, release))
		refusal(t, err, daemonproto.ErrorKindSessionOwnership)
		release.OwnershipToken = c.grant.OwnershipToken
		_, err = c.Invoke(t.Context(), daemonproto.MethodWorkSessionRelease, marshal(t, release))
		refusal(t, err, daemonproto.ErrorKindSessionOwnership)
	})
	t.Run("unpublished-release-replay", func(t *testing.T) {
		c := prepare(t, factory, ScenarioEnqueue, false)
		p := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: c.grant.PreparationID, SessionID: c.grant.SessionID, OwnershipToken: c.grant.OwnershipToken, ExpectedProviderNamespace: c.namespace}
		first := call[daemonproto.WorkSessionReleaseResult](t, c, daemonproto.MethodWorkSessionRelease, p)
		same(t, first, call[daemonproto.WorkSessionReleaseResult](t, c, daemonproto.MethodWorkSessionRelease, p))
	})
	t.Run("cross-kind-effect-identity", func(t *testing.T) {
		c := prepare(t, factory, ScenarioRedispatch, true)
		a := c.acceptance(t)
		c.apply(t, "reopen", a.EffectID)
		_, err := c.Accept(t.Context(), a)
		refusal(t, err, daemonproto.ErrorKindLifecycleConflict)
	})
	t.Run("returned-evidence-isolation", func(t *testing.T) {
		c := prepare(t, factory, ScenarioEnqueue, true)
		a := c.acceptance(t)
		first := accept(t, c, a)
		first.RunAdmission.RunID = "caller-mutation"
		replay := accept(t, c, a)
		if replay.RunAdmission.RunID != a.Binding.RunID {
			t.Fatal("caller changed retained evidence")
		}
	})
	t.Run("strict-ingress-and-namespace", func(t *testing.T) {
		c := prepare(t, factory, ScenarioEnqueue, true)
		c.read(t)
		for _, raw := range []string{`{"version":1,"version":1}`, `{"Version":1}`, `{"version":1,"unknown":true}`} {
			_, err := c.Invoke(t.Context(), daemonproto.MethodDispatchLifecycleContract, json.RawMessage(raw))
			refusal(t, err, "strict_json_upgrade_required")
		}
		p := daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: c.binding, Handle: c.handle, ExpectedProviderNamespace: "foreign"}
		_, err := c.Invoke(t.Context(), daemonproto.MethodDispatchLifecycleRead, marshal(t, p))
		refusal(t, err, daemonproto.ErrorKindLifecycleNamespace)
		if _, err = c.Invoke(t.Context(), "retired-mutation", json.RawMessage(`{}`)); err == nil {
			t.Fatal("retired method accepted")
		}
	})
	t.Run("apply-replay-and-snapshot", func(t *testing.T) {
		c := prepare(t, factory, ScenarioRedispatch, true)
		first := c.apply(t, "reopen", "reopen")
		same(t, first, c.apply(t, "reopen", "reopen"))
		if snapshot := c.read(t); snapshot.Phase != "open" || len(snapshot.Receipts) != 1 {
			t.Fatal("apply receipt not retained")
		}
		for _, kind := range []string{"seal_rejected", "restore", "abandon"} {
			c.apply(t, kind, kind)
		}
		if c.read(t).Phase != "rejected" {
			t.Fatal("rejection sequence incomplete")
		}
	})
	t.Run("rejected-candidate-cannot-revive", func(t *testing.T) {
		c := prepare(t, factory, ScenarioEnqueue, true)
		old, grant := c.binding, c.grant
		c.apply(t, "seal_rejected", "seal")
		c.apply(t, "abandon", "abandon")
		reserve := c.reserve
		reserve.PreparationID = "next-preparation"
		g := call[daemonproto.WorkSessionReserveResult](t, c, daemonproto.MethodWorkSessionReserve, reserve)
		next := old
		next.RunID = "next-run"
		next.ProviderAdmissionKey = "next-key"
		next.SessionID = g.SessionID
		next.PreparationID = g.PreparationID
		c.open(t, next, g, "2", "next-claim")
		p := daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: old, Generation: "3", ClaimID: "revival", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: c.namespace}
		if _, err := c.Invoke(t.Context(), daemonproto.MethodDispatchLifecycleOpen, marshal(t, p)); err == nil {
			t.Fatal("historical rejected candidate revived")
		}
	})
}
