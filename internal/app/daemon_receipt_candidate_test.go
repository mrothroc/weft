package app

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

// receiptCandidate contains only protocol identities returned by the real
// provider. It is shared setup for cascade/transaction tests, not another ledger.
type receiptCandidate struct {
	backend daemonproto.DispatchLifecycleBackend
	open    daemonproto.DispatchLifecycleOpenParams
	handle  daemonproto.DispatchLifecycleHandle
	reserve daemonproto.WorkSessionReserveParams
	grant   daemonproto.WorkSessionReserveResult
}

func newReceiptCandidate(t *testing.T, p *journalProtocolProvider, root, key string) receiptCandidate {
	t.Helper()
	b := receiptBackend(p)
	contract, err := b.Contract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	params := receiptReserveParams(root, contract.ProviderNamespace, key+"-preparation")
	params.Begin.ExecutionSource = "redispatch"
	params.Begin.Metadata["escalation_id"] = "escalation"
	grant, err := b.Reserve(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	open := daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: root, AdmissionKey: key, ProviderAdmissionKey: key + "-provider", RunID: key + "-run", InputDigest: strings.Repeat("a", 64), TaskID: "task", EscalationID: "escalation", SessionID: grant.SessionID, PreparationID: grant.PreparationID, RepoRoot: root}, Generation: "1", ClaimID: key + "-claim", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: contract.ProviderNamespace}
	opened, err := b.Open(t.Context(), open)
	if err != nil {
		t.Fatal(err)
	}
	return receiptCandidate{b, open, opened.Handle, params, grant}
}
func (c receiptCandidate) command(t *testing.T, kind string) daemonproto.DispatchLifecycleApplyParams {
	t.Helper()
	command := daemonproto.DispatchLifecycleCommand{Kind: kind}
	if kind == "reopen" || kind == "restore" {
		actor, reason := hostproto.RedispatchClaimant, "frozen receipt proof"
		command.Actor = &actor
		command.Reason = &reason
	}
	digest, err := daemonproto.DispatchLifecycleCommandDigest(c.open.Binding, command)
	if err != nil {
		t.Fatal(err)
	}
	return daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: c.open.Binding, Handle: c.handle, EffectID: c.open.Binding.RunID + "-" + kind, CommandDigest: digest, Command: command, ExpectedProviderNamespace: c.open.ExpectedProviderNamespace}
}
func (c receiptCandidate) apply(t *testing.T, kind string) daemonproto.DispatchLifecycleApplyResult {
	t.Helper()
	r, err := c.backend.Apply(t.Context(), c.command(t, kind))
	if err != nil {
		t.Fatalf("real provider %s failed: classifier=%s", kind, receiptErrorKind(err))
	}
	return r
}
func (c receiptCandidate) read(t *testing.T) daemonproto.DispatchLifecycleReadResult {
	t.Helper()
	r, err := c.backend.Read(t.Context(), daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: c.open.Binding, Handle: c.handle, ExpectedProviderNamespace: c.open.ExpectedProviderNamespace})
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func receiptToolCall(p *journalProtocolProvider, t *testing.T, component, method string, args any) error {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.HandleComponentRequest(t.Context(), component, method, raw)
	return err
}
