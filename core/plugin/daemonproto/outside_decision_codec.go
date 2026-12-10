package daemonproto

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
)

func decodeOutsideDecision[T any](raw json.RawMessage) (p T, err error) {
	if err = jsonstrict.Decode(raw, &p, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); err != nil {
		return p, LifecycleInvalid("outside_decision_json")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil || !completeOutsideDecision(v, reflect.TypeOf(p)) || !validOutsideDecision(p) {
		return p, LifecycleInvalid("outside_decision_shape")
	}
	return p, nil
}

// Reuse the lifecycle presence profile, with just two boundary exceptions:
// RunEvent is open, and a decision's resolved_at is required but nullable.
func completeOutsideDecision(v any, t reflect.Type) bool {
	if v == nil {
		return false
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == reflect.TypeFor[OutsideDecisionSource]() {
		return true
	} // Closed source union owns its flat variant presence.
	if t == reflect.TypeFor[executor.RunEvent]() {
		return true
	} // Its own decoder owns required envelope keys.
	if t.PkgPath() != reflect.TypeFor[OutsideDecisionView]().PkgPath() {
		return completeLifecycleFields(v, t)
	}
	if t.Kind() != reflect.Struct {
		return completeLifecycleFields(v, t)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return true
	}
	for _, f := range reflect.VisibleFields(t) {
		if !f.IsExported() {
			continue
		}
		if f.Anonymous && f.Tag.Get("json") == "" {
			if !completeOutsideDecision(v, f.Type) {
				return false
			}
			continue
		}
		name, opt, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		child, exists := obj[name]
		if !exists {
			if opt == "omitempty" {
				continue
			}
			return false
		}
		if t == reflect.TypeFor[OutsideDecisionView]() && name == "resolved_at" && child == nil {
			continue
		}
		if f.Type.Kind() == reflect.Slice && f.Type.Elem() == reflect.TypeFor[OutsideDecisionView]() {
			list, ok := child.([]any)
			if !ok {
				return false
			}
			for _, x := range list {
				if !completeOutsideDecision(x, f.Type.Elem()) {
					return false
				}
			}
			continue
		}
		if !completeOutsideDecision(child, f.Type) {
			return false
		}
	}
	return true
}

// DecodeOutsideDecisionResponse validates the request first, then the entire
// closed response and all identity/digest echoes. A read is not authentication.
func DecodeOutsideDecisionResponse(request any, raw json.RawMessage) (any, error) {
	if !validOutsideDecision(request) {
		return nil, LifecycleInvalid("outside_decision_request")
	}
	var out any
	var err error
	var matched bool
	switch p := request.(type) {
	case OutsideDecisionContractParams:
		out, err = DecodeOutsideDecisionContractResult(raw)
		matched = true
	case OutsideDecisionContextParams:
		var r OutsideDecisionContextResult
		r, err = DecodeOutsideDecisionContextResult(raw)
		out = r
		matched = r.ProviderNamespace == p.ExpectedProviderNamespace && r.RepoRoot == p.RepoRoot && r.EntityRef == p.EntityRef
		if p.DecisionID != "" && len(r.Decisions) > 0 {
			matched = matched && r.Decisions[0].ID == p.DecisionID
		}
	case OutsideDecisionInventoryParams:
		var r OutsideDecisionInventoryResult
		r, err = DecodeOutsideDecisionInventoryResult(raw)
		out = r
		matched = r.ProviderNamespace == p.ExpectedProviderNamespace && r.RepoRoot == p.RepoRoot && r.EntityRef == p.EntityRef && len(r.Items) <= p.Limit
		if p.Filter == "pending" {
			for _, item := range r.Items {
				matched = matched && item.ResolvedAt == nil
			}
		}
	case OutsideDecisionPublishParams:
		var r OutsideDecisionPublishResult
		r, err = DecodeOutsideDecisionPublishResult(raw)
		out = r
		source, _ := OutsideDecisionAuthoritySource(p.Authority)
		digest, _ := OutsideDecisionSourceDigest(source)
		matched = r.ProviderNamespace == p.ExpectedProviderNamespace && r.Receipt.OutcomeID == p.OutcomeID && r.Receipt.SelectedEventID == p.SelectedEventID && r.Receipt.RequestDigest == p.RequestDigest && r.Receipt.EntityRef == source.Entity() && r.Receipt.SourceBindingDigest == digest
	case OutsideDecisionPublicationReadParams:
		var r OutsideDecisionPublicationReadResult
		r, err = DecodeOutsideDecisionPublicationReadResult(raw)
		out = r
		matched = r.ProviderNamespace == p.ExpectedProviderNamespace
		digest, _ := OutsideDecisionSourceDigest(p.Reader.Source)
		for _, x := range r.Receipts {
			matched = matched && x.OutcomeID == p.OutcomeID && x.RequestDigest == p.RequestDigest && x.SourceBindingDigest == digest && x.EntityRef == p.Reader.Source.Entity() && (p.Reader.ReceiptID == "" || x.ReceiptID == p.Reader.ReceiptID)
		}
	case OutsideDecisionSelectionAuthorizeParams:
		var r OutsideDecisionSelectionAuthorizeResult
		r, err = DecodeOutsideDecisionSelectionAuthorizeResult(raw)
		out = r
		source, _ := OutsideDecisionAuthoritySource(p.Authority)
		matched = r.ProviderNamespace == p.ExpectedProviderNamespace && sameOutsideSource(r.Receipt.Source, source) && r.Receipt.OutcomeID == p.OutcomeID && r.Receipt.EventID == p.Event.EventID && r.Receipt.Sequence == p.Event.Sequence && r.Receipt.EventDigest == p.EventDigest && r.Receipt.PublicationDigest == p.PublicationDigest
	case OutsideDecisionSelectionReadParams:
		var r OutsideDecisionSelectionReadResult
		r, err = DecodeOutsideDecisionSelectionReadResult(raw)
		out = r
		matched = r.ProviderNamespace == p.ExpectedProviderNamespace
		for _, x := range r.Receipts {
			matched = matched && sameOutsideSource(x.Source, p.Reader.Source) && x.OutcomeID == p.OutcomeID && x.EventID == p.EventID && x.EventDigest == p.EventDigest && (p.Reader.ReceiptID == "" || x.ReceiptID == p.Reader.ReceiptID)
		}
	default:
		return nil, LifecycleInvalid("outside_decision_request")
	}
	if err != nil {
		return nil, err
	}
	if !matched {
		return nil, LifecycleInvalid("outside_decision_echo")
	}
	return out, nil
}

func sameOutsideSource(a, b OutsideDecisionSource) bool { return reflect.DeepEqual(a, b) }
