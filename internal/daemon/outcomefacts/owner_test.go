package outcomefacts

import (
	"context"
	"errors"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// This trusted port fixture is not a native provider conformance claim. Native
// revocation/expiry serialization belongs to each provider's implementation.
type receiptOwner struct {
	namespace   string
	readAllowed bool
	selection   daemonproto.OutsideDecisionSelectionReceipt
	publication *daemonproto.OutsideDecisionPublicationReceipt
}

func newReceiptOwner(t *testing.T, c Candidate) *receiptOwner {
	t.Helper()
	p, source, err := validateCandidate(c)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := daemonproto.OutsideDecisionEventDigest(c.Event)
	if err != nil {
		t.Fatal(err)
	}
	return &receiptOwner{namespace: p.ProviderNamespace, readAllowed: true, selection: daemonproto.OutsideDecisionSelectionReceipt{Version: 1, ReceiptID: "selection-receipt", AuthorityNamespace: p.ProviderNamespace, Source: source, OutcomeID: p.OutcomeID, EventID: c.Event.EventID, Sequence: c.Event.Sequence, EventDigest: digest, PublicationDigest: p.RequestDigest, AuthorizedAt: c.Event.Timestamp}}
}
func (o *receiptOwner) SelectionRead(_ context.Context, p daemonproto.OutsideDecisionSelectionReadParams) (daemonproto.OutsideDecisionSelectionReadResult, error) {
	if !o.readAllowed {
		return daemonproto.OutsideDecisionSelectionReadResult{}, errors.New("historical reader denied")
	}
	return daemonproto.OutsideDecisionSelectionReadResult{Version: 1, ProviderNamespace: p.ExpectedProviderNamespace, Found: true, Receipts: []daemonproto.OutsideDecisionSelectionReceipt{o.selection}}, nil
}
func (o *receiptOwner) PublicationRead(_ context.Context, p daemonproto.OutsideDecisionPublicationReadParams) (daemonproto.OutsideDecisionPublicationReadResult, error) {
	if !o.readAllowed {
		return daemonproto.OutsideDecisionPublicationReadResult{}, errors.New("historical reader denied")
	}
	receipts := []daemonproto.OutsideDecisionPublicationReceipt{}
	if o.publication != nil {
		receipts = append(receipts, *o.publication)
	}
	return daemonproto.OutsideDecisionPublicationReadResult{Version: 1, ProviderNamespace: p.ExpectedProviderNamespace, Found: o.publication != nil, Receipts: receipts}, nil
}

func (o *receiptOwner) PinnedNamespace() string { return o.namespace }
