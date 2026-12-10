package outcomefacts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// ReceiptOwner is supplied by trusted composition pinned to the authenticated
// provider. Implementations must authenticate a current historical-read principal
// and use the public response decoder. Neither a receipt ID nor a stale lease is
// a credential. No owner is discovered from a candidate's caller-supplied JSON.
type ReceiptOwner interface {
	// PinnedNamespace is immutable trusted session configuration, not request data.
	PinnedNamespace() string
	SelectionRead(context.Context, daemonproto.OutsideDecisionSelectionReadParams) (daemonproto.OutsideDecisionSelectionReadResult, error)
	PublicationRead(context.Context, daemonproto.OutsideDecisionPublicationReadParams) (daemonproto.OutsideDecisionPublicationReadResult, error)
}
type Importer struct {
	store     *Store
	owner     ReceiptOwner
	namespace string
}

func NewImporter(store *Store, owner ReceiptOwner) (*Importer, error) {
	if store == nil || owner == nil || !daemonproto.ValidLifecycleID(owner.PinnedNamespace()) {
		return nil, errors.New("outside decision trusted owner required")
	}
	return &Importer{store: store, owner: owner, namespace: owner.PinnedNamespace()}, nil
}

// verifiedSelection is intentionally private, non-serializable append authority.
// It can be built only after exact authenticated owner readback. It permits no
// publication, new event slot, or liveness inference after terminal/revocation.
type verifiedSelection struct {
	candidate Candidate
	receipt   daemonproto.OutsideDecisionSelectionReceipt
	verified  bool
}

func (i *Importer) ReconcileSelection(ctx context.Context, eventID, receiptID string) (executor.EventReceipt, error) {
	c, err := i.store.candidate(ctx, eventID)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	p, source, err := validateCandidate(c)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	if p.ProviderNamespace != i.namespace {
		return executor.EventReceipt{}, errors.New("outside decision pinned owner mismatch")
	}
	if source.Kind != "worker" {
		return executor.EventReceipt{}, errors.New("ad hoc selection requires native authority transaction")
	}
	digest, err := daemonproto.OutsideDecisionEventDigest(c.Event)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	request := daemonproto.OutsideDecisionSelectionReadParams{Version: 1, ExpectedProviderNamespace: p.ProviderNamespace, Reader: daemonproto.OutsideDecisionHistoryReader{Source: source, ReceiptID: receiptID}, OutcomeID: p.OutcomeID, EventID: c.Event.EventID, EventDigest: digest}
	result, err := i.owner.SelectionRead(ctx, request)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	if _, err = daemonproto.DecodeOutsideDecisionResponse(request, raw); err != nil {
		return executor.EventReceipt{}, err
	}
	if !result.Found || result.Receipts[0].Sequence != c.Event.Sequence || result.Receipts[0].PublicationDigest != p.RequestDigest {
		return executor.EventReceipt{}, errors.New("outside decision exact selection authorization unavailable")
	}
	if err = i.store.importAuthorizedOutcome(ctx, verifiedSelection{c, result.Receipts[0], true}); err != nil {
		return executor.EventReceipt{}, err
	}
	return factReceipt(c.Event)
}
func (s *Store) importAuthorizedOutcome(ctx context.Context, v verifiedSelection) error {
	if !v.verified {
		return errors.New("outside decision verified evidence required")
	}
	db, err := s.open(ctx, true)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return write(ctx, db, func(conn *sql.Conn) error { return insertFact(ctx, conn, v.candidate.Event, v.receipt) })
}
func factReceipt(e executor.RunEvent) (executor.EventReceipt, error) {
	frozen, err := executor.FreezeRunEvent(e)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	return executor.EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: executor.OutsideDecisionFactGuarantee, Event: &frozen}, nil
}
func (i *Importer) ReconcileConfirmation(ctx context.Context, event executor.RunEvent, receiptID string) (executor.EventReceipt, error) {
	if event.Validate() != nil || event.Kind != executor.OutsideDecisionDeliveryConfirmed || event.Stage != nil || event.ArtifactRef != nil {
		return executor.EventReceipt{}, errors.New("outside decision confirmation envelope refused")
	}
	p, err := executor.DecodeOutsideDecisionConfirmation(event.Payload)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	c, err := i.store.candidate(ctx, p.SelectedEventID)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	selected, source, err := validateCandidate(c)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	if p.ProviderNamespace != i.namespace {
		return executor.EventReceipt{}, errors.New("outside decision pinned owner mismatch")
	}
	if p.OutcomeID != selected.OutcomeID || p.SelectedRequestDigest != selected.RequestDigest || p.ProviderNamespace != selected.ProviderNamespace || event.RunID != c.Event.RunID || event.Attempt != c.Event.Attempt || event.LeaseGeneration != c.Event.LeaseGeneration || event.Sequence <= c.Event.Sequence {
		return executor.EventReceipt{}, ErrConflict
	}
	request := daemonproto.OutsideDecisionPublicationReadParams{Version: 1, ExpectedProviderNamespace: p.ProviderNamespace, Reader: daemonproto.OutsideDecisionHistoryReader{Source: source, ReceiptID: receiptID}, OutcomeID: p.OutcomeID, RequestDigest: p.SelectedRequestDigest}
	result, err := i.owner.PublicationRead(ctx, request)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	if _, err = daemonproto.DecodeOutsideDecisionResponse(request, raw); err != nil {
		return executor.EventReceipt{}, err
	}
	if !result.Found {
		return executor.EventReceipt{}, errors.New("outside decision publication unconfirmed")
	}
	r := result.Receipts[0]
	digest, err := daemonproto.DispatchRequestDigest(rawReceipt(r))
	if err != nil {
		return executor.EventReceipt{}, err
	}
	if r.SelectedEventID != p.SelectedEventID || r.DecisionID != p.DecisionID || r.ReceiptID != p.PublicationReceiptID || digest != p.PublicationReceiptDigest || !r.AcknowledgedAt.Equal(p.AcknowledgedAt) {
		return executor.EventReceipt{}, ErrConflict
	}
	db, err := i.store.open(ctx, true)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	defer func() { _ = db.Close() }()
	err = write(ctx, db, func(conn *sql.Conn) error {
		var selection []byte
		if err := conn.QueryRowContext(ctx, "SELECT event_json FROM outside_decision_facts WHERE event_id=? AND kind=?", p.SelectedEventID, executor.OutsideDecisionSelected).Scan(&selection); err != nil {
			return err
		}
		expected, err := canonical(c.Event)
		if err != nil {
			return err
		}
		if string(selection) != string(expected) {
			return ErrConflict
		}
		return insertFact(ctx, conn, event, r)
	})
	if err != nil {
		return executor.EventReceipt{}, err
	}
	return factReceipt(event)
}
func rawReceipt(r daemonproto.OutsideDecisionPublicationReceipt) json.RawMessage {
	raw, _ := json.Marshal(r)
	return raw
}
