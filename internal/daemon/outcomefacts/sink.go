package outcomefacts

import (
	"context"
	"encoding/json"
	"errors"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// SelectionOwner must authorize in the acquisition owner's native transaction,
// serialized with revocation/regrant/expiry. Readback authenticates independently.
// No remote transaction is held while core imports its exact receipt.
type SelectionOwner interface {
	ReceiptOwner
	SelectionAuthorize(context.Context, daemonproto.OutsideDecisionSelectionAuthorizeParams) (daemonproto.OutsideDecisionSelectionAuthorizeResult, error)
}

// PayloadReader reads the previously frozen private publication payload by opaque
// recovery reference. It must not derive filesystem paths from public identifiers.
type PayloadReader func(context.Context, string) (json.RawMessage, error)
type Sink struct {
	store     *Store
	owner     SelectionOwner
	importer  *Importer
	authority daemonproto.OutsideDecisionAuthority
	payload   PayloadReader
	fallback  executor.EventSink
}

// NewSink is deliberately unwired: ownership cutover must explicitly supply the
// pinned authenticated owner, captured authority and private recovery reader.
// There is no local liveness check followed by an unrestricted core append.
func NewSink(store *Store, owner SelectionOwner, authority daemonproto.OutsideDecisionAuthority, payload PayloadReader, fallback executor.EventSink) (*Sink, error) {
	if authority.Worker != nil {
		if err := executor.RequireProviderAdmissionKey(authority.Worker.Run); err != nil {
			return nil, err
		}
	}
	raw, err := json.Marshal(authority)
	if err != nil {
		return nil, err
	}
	a, err := daemonproto.DecodeOutsideDecisionAuthority(raw)
	if err != nil || a.Kind != "worker" || payload == nil {
		return nil, errors.New("outside decision admitted worker authority required")
	}
	importer, err := NewImporter(store, owner)
	if err != nil {
		return nil, err
	}
	if a.Worker.Source.Admission.ProviderNamespace != importer.namespace {
		return nil, errors.New("outside decision captured owner mismatch")
	}
	return &Sink{store: store, owner: owner, importer: importer, authority: a, payload: payload, fallback: fallback}, nil
}
func (s *Sink) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	frozen, err := executor.FreezeRunEvent(event)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	switch frozen.Kind {
	case executor.OutsideDecisionSelected:
		selected, err := executor.DecodeOutsideDecisionSelected(frozen.Payload)
		if err != nil {
			return executor.EventReceipt{}, err
		}
		payload, err := s.payload(ctx, selected.PayloadRef)
		if err != nil {
			return executor.EventReceipt{}, err
		}
		candidate := Candidate{Event: frozen, Payload: payload}
		digest, err := daemonproto.OutsideDecisionEventDigest(frozen)
		if err != nil {
			return executor.EventReceipt{}, err
		}
		request := daemonproto.OutsideDecisionSelectionAuthorizeParams{Version: 1, ExpectedProviderNamespace: selected.ProviderNamespace, Authority: s.authority, OutcomeID: selected.OutcomeID, PublicationDigest: selected.RequestDigest, Event: frozen, EventDigest: digest}
		raw, err := json.Marshal(request)
		if err != nil {
			return executor.EventReceipt{}, err
		}
		if _, err = daemonproto.DecodeOutsideDecisionSelectionAuthorizeParams(raw); err != nil {
			return executor.EventReceipt{}, err
		}
		// Commit private retry material before contacting its acquisition authority.
		if err = s.store.Stage(ctx, candidate); err != nil {
			return executor.EventReceipt{}, err
		}
		result, err := s.owner.SelectionAuthorize(ctx, request)
		if err != nil {
			return executor.EventReceipt{}, err
		}
		raw, err = json.Marshal(result)
		if err != nil {
			return executor.EventReceipt{}, err
		}
		if _, err = daemonproto.DecodeOutsideDecisionResponse(request, raw); err != nil {
			return executor.EventReceipt{}, err
		}
		return s.importer.ReconcileSelection(ctx, frozen.EventID, result.Receipt.ReceiptID)
	case executor.OutsideDecisionDeliveryConfirmed:
		return s.importer.ReconcileConfirmation(ctx, frozen, "")
	default:
		if s.fallback == nil {
			return executor.EventReceipt{}, errors.New("outside decision sink has no general event writer")
		}
		return s.fallback.Deliver(ctx, frozen)
	}
}
