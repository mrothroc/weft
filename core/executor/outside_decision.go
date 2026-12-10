package executor

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"
	"wefthq.dev/weft/core/jsonstrict"
)

const (
	OutsideDecisionSelected          = "outside_decision_selected"
	OutsideDecisionDeliveryConfirmed = "outside_decision_delivery_confirmed"
	OutsideDecisionRequired          = "outside_decision_required"
	OutsideDecisionFactGuarantee     = "durable_outcome_fact"
)

// OutsideDecisionSelection is immutable run evidence, never an entity lifecycle.
// SourceBinding is a bearer-free public source; its owner validates the closed
// authority profile before import. PayloadRef locates private frozen recovery data.
type OutsideDecisionSelection struct {
	OutcomeID         string          `json:"outcome_id"`
	OutcomeKind       string          `json:"outcome_kind"`
	SourceBinding     json.RawMessage `json:"source_binding"`
	ProviderNamespace string          `json:"provider_namespace"`
	EntityRef         string          `json:"entity_ref"`
	RequestDigest     string          `json:"request_digest"`
	PayloadRef        string          `json:"payload_ref"`
}

// OutsideDecisionConfirmation records exact historical delivery coordinates.
// It deliberately carries no current owner revision, status or answer.
type OutsideDecisionConfirmation struct {
	OutcomeID                string    `json:"outcome_id"`
	SelectedEventID          string    `json:"selected_event_id"`
	SelectedRequestDigest    string    `json:"selected_request_digest"`
	ProviderNamespace        string    `json:"provider_namespace"`
	DecisionID               string    `json:"decision_id"`
	PublicationReceiptID     string    `json:"publication_receipt_id"`
	PublicationReceiptDigest string    `json:"publication_receipt_digest"`
	AcknowledgedAt           time.Time `json:"acknowledged_at"`
}

func outsideFactID(s string) bool { return strings.TrimSpace(s) != "" && len(s) <= 512 }
func outsideFactDigest(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 64 && strings.ToLower(s) == s && err == nil
}
func decodeOutsideFact[T any](raw json.RawMessage) (p T, err error) {
	if err = jsonstrict.Decode(raw, &p); err != nil {
		return p, errors.New("outside decision fact JSON refused")
	}
	fields, err := jsonstrict.Object(raw, jsonstrict.KeysOf(reflect.TypeOf(p)))
	if err != nil {
		return p, errors.New("outside decision fact shape refused")
	}
	for _, key := range jsonstrict.KeysOf(reflect.TypeOf(p)) {
		if b, ok := fields[key]; !ok || bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
			return p, errors.New("outside decision fact field missing")
		}
	}
	return p, nil
}
func DecodeOutsideDecisionSelected(raw json.RawMessage) (OutsideDecisionSelection, error) {
	p, err := decodeOutsideFact[OutsideDecisionSelection](raw)
	if err != nil {
		return p, err
	}
	if !outsideFactID(p.OutcomeID) || p.OutcomeKind != OutsideDecisionRequired || !outsideFactID(p.ProviderNamespace) || !outsideFactDigest(p.RequestDigest) || !outsideFactID(p.PayloadRef) || !bytes.HasPrefix(bytes.TrimSpace(p.SourceBinding), []byte("{")) {
		return p, errors.New("outside decision selection refused")
	}
	return p, nil
}
func DecodeOutsideDecisionConfirmation(raw json.RawMessage) (OutsideDecisionConfirmation, error) {
	p, err := decodeOutsideFact[OutsideDecisionConfirmation](raw)
	if err != nil {
		return p, err
	}
	for _, id := range []string{p.OutcomeID, p.SelectedEventID, p.ProviderNamespace, p.DecisionID, p.PublicationReceiptID} {
		if !outsideFactID(id) {
			return p, errors.New("outside decision confirmation refused")
		}
	}
	_, offset := p.AcknowledgedAt.Zone()
	if !outsideFactDigest(p.SelectedRequestDigest) || !outsideFactDigest(p.PublicationReceiptDigest) || p.AcknowledgedAt.IsZero() || offset != 0 {
		return p, errors.New("outside decision confirmation evidence refused")
	}
	return p, nil
}
