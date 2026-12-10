// Package settlementtest certifies receipt identity, digest and externally
// observable outcomes for the settlement extension. Physical mutation counts
// are deliberately not part of the portable oracle. Providers reuse the public
// conformancetest Fixture/Acceptance callbacks for their native queue boundary.
package settlementtest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/plugin/transport"
)

type Fixture struct {
	// OutsideDecisionContext opts into the separately negotiated context fence.
	// Existing settlement-only providers retain their original v1 setup.
	OutsideDecisionContext bool
	// Required by RunContextReservations: mutate through a real supported writer
	// without replacing the pending decision, then inspect reservation absence.
	InvalidateContext, AssertNoReservation func(context.Context) error

	conformancetest.Fixture
	// These callbacks exercise supported boundary operations, never inspect
	// internal documents or report a guessed transaction rollback point.
	Restart, ManualAnswer, AddNext, Terminalize func(context.Context) error
	// Rotate is optional only when maintenance has no observable trigger.
	// The runner explicitly reports that coverage limit rather than skipping.
	Rotate func(context.Context) error
}
type Factory func(*testing.T) Fixture

type client struct {
	f          Fixture
	namespace  string
	row        daemonproto.DispatchPendingEscalation
	reserve    daemonproto.WorkSessionReserveParams
	grant      daemonproto.WorkSessionReserveResult
	binding    daemonproto.DispatchLifecycleBinding
	handle     daemonproto.DispatchLifecycleHandle
	acceptance daemonproto.DispatchLifecycleReceipt
}

func raw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func send[T any](t *testing.T, c *client, method string, p any) T {
	t.Helper()
	body, err := c.f.Invoke(t.Context(), method, raw(t, p))
	if err != nil {
		t.Fatal(err)
	}
	settlement := method == daemonproto.MethodDispatchSettlementContract || method == daemonproto.MethodDispatchSettlementRead || method == daemonproto.MethodDispatchSettlementApply || method == daemonproto.MethodEscalationListPending
	var request, result any
	if strings.HasPrefix(method, "outside_decision_") {
		request, err = daemonproto.DecodeOutsideDecisionRequest(method, raw(t, p))
		if err == nil {
			result, err = daemonproto.DecodeOutsideDecisionResponse(request, body)
		}
	} else if settlement {
		request, err = daemonproto.DecodeDispatchSettlementRequest(method, raw(t, p))
		if err == nil {
			result, err = daemonproto.DecodeDispatchSettlementResponse(request, body)
		}
	} else {
		request, err = daemonproto.DecodeDispatchLifecycleRequest(method, raw(t, p))
		if err == nil {
			result, err = daemonproto.DecodeDispatchLifecycleResponse(request, body)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	out, ok := result.(T)
	if !ok {
		t.Fatal("wrong decoded response type")
	}
	return out
}
func refused(t *testing.T, err error, kind string) {
	t.Helper()
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != kind {
		t.Fatalf("want typed %s; got %v", kind, err)
	}
}
func same(t *testing.T, a, b any) {
	t.Helper()
	if !reflect.DeepEqual(a, b) {
		t.Fatal("immutable receipt changed")
	}
}
func runAction(t *testing.T, f func(context.Context) error) {
	t.Helper()
	if f == nil {
		t.Fatal("missing required boundary action")
	}
	if err := f(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func base(t *testing.T, f Fixture) *client {
	t.Helper()
	if f.Invoke == nil || f.Accept == nil || f.BuildAcceptanceRequest == nil {
		t.Fatal("incomplete shared receipt fixture")
	}
	c := &client{f: f}
	contract := send[daemonproto.DispatchSettlementContractResult](t, c, daemonproto.MethodDispatchSettlementContract, daemonproto.DispatchLifecycleContractParams{Version: 1})
	c.namespace = contract.ProviderNamespace
	life := send[daemonproto.DispatchLifecycleContractResult](t, c, daemonproto.MethodDispatchLifecycleContract, daemonproto.DispatchLifecycleContractParams{Version: 1})
	if life.Version != daemonproto.DispatchLifecycleContractResultVersion {
		t.Fatal("provider must advertise guarded dispatch modes in lifecycle result v2")
	}
	if life.ProviderNamespace != c.namespace {
		t.Fatal("namespace contracts disagree")
	}
	rows := c.pending(t, f.TaskID)
	if len(rows) != 1 || rows[0].ID != f.EscalationID {
		t.Fatal("fixture must expose exactly one target pending decision")
	}
	c.row = rows[0]
	c.reserve = daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: f.EscalationID + "/preparation", ExpectedProviderNamespace: c.namespace, Begin: daemonproto.DispatchSessionBegin{TaskID: f.TaskID, RepoRoot: f.RepoRoot, AgentID: "conformance", ExecutionSource: "redispatch", Metadata: map[string]string{"escalation_id": f.EscalationID, "escalation_revision": c.row.Revision, "settlement_contract": daemonproto.DispatchSettlementContract}}}
	if f.OutsideDecisionContext {
		contract := send[daemonproto.OutsideDecisionContractResult](t, c, daemonproto.MethodOutsideDecisionContract, daemonproto.OutsideDecisionContractParams{Version: 1})
		if contract.ProviderNamespace != c.namespace {
			t.Fatal("outside decision namespace contract mismatch")
		}
		q := daemonproto.OutsideDecisionContextParams{Version: 1, ExpectedProviderNamespace: c.namespace, RepoRoot: f.RepoRoot, EntityRef: f.TaskID, DecisionID: f.EscalationID}
		r := send[daemonproto.OutsideDecisionContextResult](t, c, daemonproto.MethodOutsideDecisionContext, q)
		if !r.RedispatchEligible || len(r.Decisions) != 1 || r.Decisions[0].ID != c.row.ID || r.Decisions[0].Revision != c.row.Revision {
			t.Fatal("coherent context disagrees with pending fixture")
		}
		c.reserve.Begin.Metadata[daemonproto.OutsideDecisionContextRevision] = r.ContextRevision
	}
	return c
}
func prepare(t *testing.T, f Fixture, open bool) *client {
	t.Helper()
	c := base(t, f)
	c.grant = send[daemonproto.WorkSessionReserveResult](t, c, daemonproto.MethodWorkSessionReserve, c.reserve)
	c.binding = daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: f.RepoRoot, AdmissionKey: f.EscalationID + "/operation", ProviderAdmissionKey: f.EscalationID + "/provider-key", RunID: f.EscalationID + "/run", InputDigest: strings.Repeat("a", 64), TaskID: f.TaskID, EscalationID: f.EscalationID, SessionID: c.grant.SessionID, PreparationID: c.grant.PreparationID, RepoRoot: f.RepoRoot}
	if open {
		c.open(t, "1")
	}
	return c
}
func (c *client) open(t *testing.T, g string) {
	t.Helper()
	r := send[daemonproto.DispatchLifecycleOpenResult](t, c, daemonproto.MethodDispatchLifecycleOpen, daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: c.binding, Generation: g, ClaimID: "claim-" + g, OwnershipToken: c.grant.OwnershipToken, ExpectedProviderNamespace: c.namespace})
	c.handle = r.Handle
}
func (c *client) epoch() daemonproto.DispatchLifecycleReadParams {
	return daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: c.binding, Handle: c.handle, ExpectedProviderNamespace: c.namespace}
}
func (c *client) read(t *testing.T) daemonproto.DispatchSettlementReadResult {
	t.Helper()
	return send[daemonproto.DispatchSettlementReadResult](t, c, daemonproto.MethodDispatchSettlementRead, c.epoch())
}
func (c *client) pending(t *testing.T, task string) []daemonproto.DispatchPendingEscalation {
	t.Helper()
	return send[daemonproto.DispatchSettlementPendingResult](t, c, daemonproto.MethodEscalationListPending, daemonproto.DispatchSettlementPendingParams{Version: 1, ExpectedProviderNamespace: c.namespace, RepoRoot: c.f.RepoRoot, TaskID: task}).Escalations
}
func (c *client) life(t *testing.T, kind string) {
	t.Helper()
	command := daemonproto.DispatchLifecycleCommand{Kind: kind}
	if kind == "reopen" || kind == "restore" {
		a, r := c.f.Actor, "retry"
		command.Actor = &a
		command.Reason = &r
	}
	d, err := daemonproto.DispatchLifecycleCommandDigest(c.binding, command)
	if err != nil {
		t.Fatal(err)
	}
	send[daemonproto.DispatchLifecycleApplyResult](t, c, daemonproto.MethodDispatchLifecycleApply, daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: c.binding, Handle: c.handle, ExpectedProviderNamespace: c.namespace, EffectID: c.binding.RunID + "/" + kind, CommandDigest: d, Command: command})
}
func (c *client) accept(t *testing.T) {
	t.Helper()
	c.life(t, "reopen")
	request, err := c.f.BuildAcceptanceRequest(t.Context(), c.binding)
	if err != nil {
		t.Fatal(err)
	}
	d, err := daemonproto.DispatchRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	c.acceptance, err = c.f.Accept(t.Context(), conformancetest.Acceptance{Binding: c.binding, Handle: c.handle, OwnershipToken: c.grant.OwnershipToken, ExpectedProviderNamespace: c.namespace, EffectID: c.binding.RunID + "/acceptance", Request: request, RequestDigest: d})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeDispatchLifecycleReceipt(raw(t, c.acceptance)); err != nil {
		t.Fatal(err)
	}
	if c.acceptance.Binding != c.binding || c.acceptance.EffectID != c.binding.RunID+"/acceptance" || c.acceptance.RequestDigest != d {
		t.Fatal("acceptance identity mismatch")
	}
}
func (c *client) params(t *testing.T) daemonproto.DispatchSettlementApplyParams {
	t.Helper()
	a := c.acceptance
	command := daemonproto.DispatchSettlementCommand{Kind: "resolve", EscalationRevision: c.row.Revision, Answer: "answer", Actor: c.f.Actor, AcceptanceEffectID: a.EffectID, AcceptanceCommandDigest: a.CommandDigest}
	if command.AcceptanceEffectID == "" {
		command.AcceptanceEffectID = "not-accepted"
		command.AcceptanceCommandDigest = strings.Repeat("b", 64)
	}
	d, err := daemonproto.DispatchSettlementCommandDigest(c.binding, command)
	if err != nil {
		t.Fatal(err)
	}
	return daemonproto.DispatchSettlementApplyParams{Version: 1, Binding: c.binding, Handle: c.handle, ExpectedProviderNamespace: c.namespace, EffectID: c.binding.RunID + "/resolve-effect", CommandDigest: d, Command: command}
}
func (c *client) apply(t *testing.T) daemonproto.DispatchSettlementReceipt {
	t.Helper()
	return send[daemonproto.DispatchSettlementApplyResult](t, c, daemonproto.MethodDispatchSettlementApply, c.params(t)).Receipt
}
func (c *client) one(t *testing.T) daemonproto.DispatchSettlementReceipt {
	t.Helper()
	snapshot := c.read(t)
	if snapshot.Lifecycle.Phase != "accepted" || len(snapshot.Receipts) != 1 {
		t.Fatal("expected one accepted resolution receipt")
	}
	r := snapshot.Receipts[0]
	p := c.params(t)
	if r.EffectID != p.EffectID || r.CommandDigest != p.CommandDigest || r.Command != p.Command || r.Binding != c.binding {
		t.Fatal("resolution does not match frozen command")
	}
	for _, e := range c.pending(t, c.f.TaskID) {
		if e.ID == c.f.EscalationID {
			t.Fatal("resolved decision still pending")
		}
	}
	return r
}

// Run executes C01-C18 against each provider's actual boundary driver. No case
// uses the fixture's physical AcceptedCount callback or an internal database.
func Run(t *testing.T, factory Factory) {
	t.Helper()
	if factory == nil {
		t.Fatal("missing settlement factory")
	}
	conformancetest.RunCanonicalJSON(t)
	cases := []struct {
		name string
		run  func(*testing.T, Fixture)
	}{
		{"C01-complete-capability", caseCapability}, {"C02-pending-read", casePending},
		{"C03-fresh-settlement", func(t *testing.T, f Fixture) { c := prepare(t, f, true); c.accept(t); c.apply(t); c.one(t) }},
		{"C03b-unicode-command", caseUnicode}, {"C04-exact-replay", caseReplay}, {"C05-before-send-and-cancel", caseBeforeSend}, {"C06-lost-apply-ack", caseLostAck},
		{"C07-effect-conflicts", caseConflicts}, {"C07b-cross-candidate-effect-id", caseCrossCandidateEffect}, {"C08-cross-binding", caseBindings}, {"C09-current-fence", caseFence},
		{"C09b-new-fence-before-effect", caseNewFence}, {"C10-acceptance-required", caseAcceptance}, {"C10b-rejected-candidate", caseRejected}, {"C11-competing-consumption", caseCompeting}, {"C12-manual-writer", caseManual},
		{"C12b-manual-first", caseManualFirst}, {"C13-release-and-rejection", caseRelease}, {"C14-historical-recovery", caseHistorical}, {"C15-subsequent-escalation", caseNext},
		{"C16-coherent-snapshot", caseSnapshot}, {"C17-stale-caller", caseStale}, {"C18-compaction-rotation", caseRotation}, {"C18b-rotation-before-effect", caseRotationBefore},
	}
	for _, entry := range cases {
		t.Run(entry.name, func(t *testing.T) { entry.run(t, factory(t)) })
	}
}

func caseCapability(t *testing.T, f Fixture) {
	c := base(t, f)
	for _, wire := range []string{`{"version":1,"version":1}`, `{"version":1,"unknown":true}`, `{"version":null}`} {
		_, err := f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementContract, json.RawMessage(wire))
		refused(t, err, "strict_json_upgrade_required")
	}
	body, err := f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementContract, raw(t, daemonproto.DispatchLifecycleContractParams{Version: 1}))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	for key, original := range fields {
		delete(fields, key)
		if _, err = daemonproto.DecodeDispatchSettlementContractResult(raw(t, fields)); err == nil {
			t.Fatalf("missing %s capability accepted", key)
		}
		fields[key] = json.RawMessage(`null`)
		if _, err = daemonproto.DecodeDispatchSettlementContractResult(raw(t, fields)); err == nil {
			t.Fatalf("null %s capability accepted", key)
		}
		fields[key] = original
	}
	for _, key := range []string{"contract", "atomicity", "claim", "retention", "lifecycle_contract"} {
		original := fields[key]
		fields[key] = json.RawMessage(`"unsupported"`)
		if _, err = daemonproto.DecodeDispatchSettlementContractResult(raw(t, fields)); err == nil {
			t.Fatalf("unsupported %s accepted", key)
		}
		fields[key] = original
	}
	if len(c.pending(t, f.TaskID)) != 1 {
		t.Fatal("capability reads mutated pending state")
	}
}

func casePending(t *testing.T, f Fixture) {
	c := base(t, f)
	if rows := c.pending(t, ""); len(rows) < 2 {
		t.Fatal("fixture must include an unrelated task; complete read omitted it")
	}
	if rows := c.pending(t, "absent-task"); len(rows) != 0 {
		t.Fatal("task filter ignored")
	}
	_, err := f.Invoke(t.Context(), daemonproto.MethodEscalationListPending, raw(t, daemonproto.DispatchSettlementPendingParams{Version: 1, ExpectedProviderNamespace: "foreign", RepoRoot: f.RepoRoot, TaskID: f.TaskID}))
	refused(t, err, daemonproto.ErrorKindLifecycleNamespace)
}

func caseReplay(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	first := c.apply(t)
	same(t, first, c.apply(t))
	runAction(t, f.Restart)
	c.open(t, "2")
	same(t, first, c.apply(t))
	same(t, first, c.one(t))
}
func caseBeforeSend(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	if len(c.read(t).Receipts) != 0 {
		t.Fatal("resolution before send")
	}
	runAction(t, f.Restart)
	c.open(t, "2")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := f.Invoke(ctx, daemonproto.MethodDispatchSettlementApply, raw(t, c.params(t)))
	if err == nil {
		t.Fatal("cancelled request succeeded")
	}
	if len(c.read(t).Receipts) != 0 {
		t.Fatal("pre-send cancellation resolved decision")
	}
	c.apply(t)
	c.one(t)
}
func caseLostAck(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	p := c.params(t)
	// Discard a real successful boundary response; the caller has no ack.
	if _, err := f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementApply, raw(t, p)); err != nil {
		t.Fatal(err)
	}
	runAction(t, f.Restart)
	c.open(t, "2")
	first := c.one(t)
	same(t, first, c.apply(t))
	same(t, first, c.one(t))
}
func caseConflicts(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	first := c.apply(t)
	p := c.params(t)
	p.Command.Answer += " changed"
	p.CommandDigest, _ = daemonproto.DispatchSettlementCommandDigest(p.Binding, p.Command)
	_, err := f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementApply, raw(t, p))
	refused(t, err, daemonproto.ErrorKindLifecycleConflict)
	p = c.params(t)
	p.EffectID = "different"
	_, err = f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementApply, raw(t, p))
	refused(t, err, daemonproto.ErrorKindLifecycleConflict)
	p = c.params(t)
	p.Command.Answer = "wrong digest"
	_, err = f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementApply, raw(t, p))
	refused(t, err, "strict_json_upgrade_required")
	same(t, first, c.one(t))
}
func caseBindings(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	first := c.apply(t)
	for _, field := range []string{"AuthorityID", "Scope", "AdmissionKey", "ProviderAdmissionKey", "RunID", "TaskID", "EscalationID", "SessionID", "PreparationID", "RepoRoot", "InputDigest"} {
		p := c.params(t)
		v := reflect.ValueOf(&p.Binding).Elem().FieldByName(field)
		value := "foreign"
		if field == "InputDigest" {
			value = strings.Repeat("c", 64)
		}
		v.SetString(value)
		p.CommandDigest, _ = daemonproto.DispatchSettlementCommandDigest(p.Binding, p.Command)
		_, err := f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementApply, raw(t, p))
		refused(t, err, daemonproto.ErrorKindLifecycleFenced)
	}
	same(t, first, c.one(t))
}
func caseFence(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	first := c.apply(t)
	old := c.params(t)
	c.open(t, "2")
	_, err := f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementApply, raw(t, old))
	refused(t, err, daemonproto.ErrorKindLifecycleFenced)
	p := c.params(t)
	p.ExpectedProviderNamespace = "foreign"
	_, err = f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementApply, raw(t, p))
	refused(t, err, daemonproto.ErrorKindLifecycleNamespace)
	same(t, first, c.one(t))
}
func caseAcceptance(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	_, err := f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementApply, raw(t, c.params(t)))
	refused(t, err, daemonproto.ErrorKindLifecycleConflict)
	if len(c.read(t).Receipts) != 0 {
		t.Fatal("unaccepted resolve committed")
	}
	c.accept(t)
	c.apply(t)
	c.one(t)
}
func caseCompeting(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	other := c.reserve
	other.PreparationID = "other-preparation"
	other.Begin.RepoRoot += "/alias"
	_, err := f.Invoke(t.Context(), daemonproto.MethodWorkSessionReserve, raw(t, other))
	refused(t, err, daemonproto.ErrorKindSessionReserved)
	c.accept(t)
	runAction(t, f.Terminalize)
	_, err = f.Invoke(t.Context(), daemonproto.MethodWorkSessionReserve, raw(t, other))
	refused(t, err, daemonproto.ErrorKindSessionReserved)
	c.apply(t)
	c.one(t)
}
func caseManual(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	if f.ManualAnswer == nil {
		t.Fatal("missing public manual writer")
	}
	refused(t, f.ManualAnswer(t.Context()), daemonproto.ErrorKindSessionReserved)
	c.accept(t)
	c.apply(t)
	c.one(t)
}

func caseRelease(t *testing.T, f Fixture) {
	c := prepare(t, f, false)
	p := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: c.grant.PreparationID, SessionID: c.grant.SessionID, OwnershipToken: c.grant.OwnershipToken, ExpectedProviderNamespace: c.namespace}
	first := send[daemonproto.WorkSessionReleaseResult](t, c, daemonproto.MethodWorkSessionRelease, p)
	same(t, first, send[daemonproto.WorkSessionReleaseResult](t, c, daemonproto.MethodWorkSessionRelease, p))
	c.reserve.PreparationID = "next-preparation"
	c.grant = send[daemonproto.WorkSessionReserveResult](t, c, daemonproto.MethodWorkSessionReserve, c.reserve)
	c.binding.PreparationID = c.grant.PreparationID
	c.binding.SessionID = c.grant.SessionID
	c.open(t, "1")
	c.life(t, "reopen")
	for _, kind := range []string{"seal_rejected", "restore", "abandon"} {
		c.life(t, kind)
	}
	if c.read(t).Lifecycle.Phase != "rejected" || len(c.pending(t, f.TaskID)) != 1 {
		t.Fatal("compensation consumed pending decision")
	}
}
func caseHistorical(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	runAction(t, f.Terminalize)
	runAction(t, f.Restart)
	c.open(t, "2")
	c.apply(t)
	c.one(t)
}
func caseNext(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	runAction(t, f.AddNext)
	c.apply(t)
	c.one(t)
	rows := c.pending(t, f.TaskID)
	if len(rows) != 1 || rows[0].ID == f.EscalationID {
		t.Fatal("settlement resolved another decision")
	}
}
func caseSnapshot(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	before := c.read(t)
	if before.Lifecycle.Phase != "accepted" || len(before.Receipts) != 0 {
		t.Fatal("bad pre-effect snapshot")
	}
	type readResult struct {
		raw json.RawMessage
		err error
	}
	ready, done := make(chan struct{}), make(chan readResult, 1)
	request := raw(t, c.epoch())
	go func() {
		close(ready)
		body, err := c.f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementRead, request)
		done <- readResult{body, err}
	}()
	<-ready
	first := c.apply(t)
	response := <-done
	if response.err != nil {
		t.Fatal(response.err)
	}
	decoded, err := daemonproto.DecodeDispatchSettlementResponse(c.epoch(), response.raw)
	if err != nil {
		t.Fatal(err)
	}
	concurrent := decoded.(daemonproto.DispatchSettlementReadResult)
	if len(concurrent.Receipts) == 1 {
		same(t, first, concurrent.Receipts[0])
	}
	for i := 0; i < 3; i++ {
		same(t, first, c.one(t))
	}
	runAction(t, f.Restart)
	c.open(t, "2")
	same(t, first, c.one(t))
}

func caseStale(t *testing.T, f Fixture) {
	c := base(t, f)
	for _, key := range []string{"settlement_contract", "escalation_id", "escalation_revision"} {
		value := c.reserve.Begin.Metadata[key]
		delete(c.reserve.Begin.Metadata, key)
		_, err := f.Invoke(t.Context(), daemonproto.MethodWorkSessionReserve, raw(t, c.reserve))
		refused(t, err, "strict_json_upgrade_required")
		c.reserve.Begin.Metadata[key] = value
	}
	c.reserve.Begin.Metadata["escalation_revision"] = "stale"
	_, err := f.Invoke(t.Context(), daemonproto.MethodWorkSessionReserve, raw(t, c.reserve))
	refused(t, err, daemonproto.ErrorKindLifecycleConflict)
}

func caseRotation(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	first := c.apply(t)
	newer := otherCandidate(t, c)
	newer.accept(t)
	newer.apply(t)
	newReceipt := newer.one(t)
	if f.Rotate == nil {
		t.Log("C18 maintenance trigger unavailable: compaction coverage not exercised; lifetime retention remains required")
		return
	}
	runAction(t, f.Rotate)
	runAction(t, f.Restart)
	c.open(t, "2")
	same(t, first, c.one(t))
	same(t, first, c.apply(t))
	newer.open(t, "2")
	same(t, newReceipt, newer.one(t))
}

func caseUnicode(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	p := c.params(t)
	p.Command.Answer = "Décision <oui> & reprise 🙂\nligne\u2028fin"
	var err error
	p.CommandDigest, err = daemonproto.DispatchSettlementCommandDigest(p.Binding, p.Command)
	if err != nil {
		t.Fatal(err)
	}
	first := send[daemonproto.DispatchSettlementApplyResult](t, c, daemonproto.MethodDispatchSettlementApply, p)
	same(t, first.Receipt, c.read(t).Receipts[0])
	if first.Receipt.Command != p.Command || first.Receipt.CommandDigest != p.CommandDigest {
		t.Fatal("Unicode canonical digest changed")
	}
}
func caseNewFence(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	old := c.params(t)
	oldEpoch := c.epoch()
	c.open(t, "2")
	_, err := f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementApply, raw(t, old))
	refused(t, err, daemonproto.ErrorKindLifecycleFenced)
	_, err = f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementRead, raw(t, oldEpoch))
	refused(t, err, daemonproto.ErrorKindLifecycleFenced)
	oldOpen := daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: c.binding, Generation: "1", ClaimID: "claim-1", OwnershipToken: c.grant.OwnershipToken, ExpectedProviderNamespace: c.namespace}
	_, err = f.Invoke(t.Context(), daemonproto.MethodDispatchLifecycleOpen, raw(t, oldOpen))
	refused(t, err, daemonproto.ErrorKindLifecycleFenced)
	r := c.apply(t)
	if r.AppliedGeneration != "2" {
		t.Fatal("fenced old writer committed resolution")
	}
	c.one(t)
}
func caseRejected(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.life(t, "seal_rejected")
	c.life(t, "abandon")
	_, err := f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementApply, raw(t, c.params(t)))
	refused(t, err, daemonproto.ErrorKindLifecycleConflict)
	if len(c.read(t).Receipts) != 0 || len(c.pending(t, f.TaskID)) != 1 {
		t.Fatal("rejected candidate consumed decision")
	}
}
func caseManualFirst(t *testing.T, f Fixture) {
	c := base(t, f)
	runAction(t, f.ManualAnswer)
	_, err := f.Invoke(t.Context(), daemonproto.MethodWorkSessionReserve, raw(t, c.reserve))
	refused(t, err, daemonproto.ErrorKindLifecycleConflict)
	if len(c.pending(t, f.TaskID)) != 0 {
		t.Fatal("manual resolution lost")
	}
}
func caseRotationBefore(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	if f.Rotate == nil {
		t.Log("C18 maintenance trigger unavailable: pre-effect compaction not exercised")
		return
	}
	runAction(t, f.AddNext)
	runAction(t, f.Rotate)
	runAction(t, f.Restart)
	c.open(t, "2")
	if len(c.read(t).Receipts) != 0 {
		t.Fatal("maintenance invented resolution")
	}
	c.apply(t)
	c.one(t)
}

// Choose a fixture's unrelated pending task using only the complete public read.
func otherCandidate(t *testing.T, c *client) *client {
	t.Helper()
	for _, row := range c.pending(t, "") {
		if row.TaskID != c.f.TaskID {
			f := c.f
			f.TaskID, f.EscalationID = row.TaskID, row.ID
			return prepare(t, f, true)
		}
	}
	t.Fatal("missing unrelated pending decision")
	return nil
}
func caseCrossCandidateEffect(t *testing.T, f Fixture) {
	c := prepare(t, f, true)
	c.accept(t)
	first := c.apply(t)
	other := otherCandidate(t, c)
	other.accept(t)
	p := other.params(t)
	p.EffectID = first.EffectID
	_, err := f.Invoke(t.Context(), daemonproto.MethodDispatchSettlementApply, raw(t, p))
	refused(t, err, daemonproto.ErrorKindLifecycleConflict)
	if len(other.read(t).Receipts) != 0 {
		t.Fatal("foreign effect ID consumed decision")
	}
	other.apply(t)
	other.one(t)
	same(t, first, c.one(t))
}
