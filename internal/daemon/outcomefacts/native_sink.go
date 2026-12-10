package outcomefacts

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

type nativeSink struct {
	store     *Store
	authority NativeSelectionAuthority
	importer  *Importer
	source    daemonproto.OutsideDecisionSource
	payload   PayloadReader
	fallback  executor.EventSink
}

// NewNativeSink is the unwired host-authority counterpart of NewSink. Selection
// commits in the grant owner's daemon.db transaction; no provider selection RPC
// is used. Its pinned owner is used only for authenticated publication readback.
// Prepare freezes retry payload/identity while the grant is active; only Publish,
// after durable selection, may issue the signed effect and enter settlement.
func NewNativeSink(store *Store, authority NativeSelectionAuthority, owner ReceiptOwner, source daemonproto.OutsideDecisionSource, payload PayloadReader, fallback executor.EventSink) (executor.EventSink, error) {
	raw, err := json.Marshal(source)
	if err != nil {
		return nil, err
	}
	source, err = daemonproto.DecodeOutsideDecisionSource(raw)
	if err != nil || source.Kind != "adhoc" || authority == nil || payload == nil {
		return nil, errors.New("outside decision host authority required")
	}
	importer, err := NewImporter(store, owner)
	if err != nil {
		return nil, err
	}
	if source.Namespace() != importer.namespace {
		return nil, errors.New("outside decision host provider mismatch")
	}
	return &nativeSink{store: store, authority: authority, importer: importer, source: source, payload: payload, fallback: fallback}, nil
}
func (s *nativeSink) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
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
		source, err := daemonproto.DecodeOutsideDecisionSource(selected.SourceBinding)
		if err != nil {
			return executor.EventReceipt{}, err
		}
		if !reflect.DeepEqual(source, s.source) {
			return executor.EventReceipt{}, errors.New("outside decision host capture mismatch")
		}
		payload, err := s.payload(ctx, selected.PayloadRef)
		if err != nil {
			return executor.EventReceipt{}, err
		}
		return s.store.SelectNative(ctx, Candidate{Event: frozen, Payload: payload}, s.authority)
	case executor.OutsideDecisionDeliveryConfirmed:
		return s.importer.ReconcileConfirmation(ctx, frozen, "")
	default:
		if s.fallback == nil {
			return executor.EventReceipt{}, errors.New("outside decision host sink has no general event writer")
		}
		return s.fallback.Deliver(ctx, frozen)
	}
}
