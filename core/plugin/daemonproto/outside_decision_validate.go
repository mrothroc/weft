package daemonproto

import (
	"encoding/json"
	"reflect"
	"slices"
	"wefthq.dev/weft/core/executor"
)

func outsideOptionalID(s string) bool { return s == "" || ValidLifecycleID(s) }
func outsideObject(raw json.RawMessage) bool {
	var o map[string]json.RawMessage
	return json.Unmarshal(raw, &o) == nil && o != nil
}
func validOutsideView(p OutsideDecisionView) bool {
	if !ValidLifecycleID(p.ID) || !outsideOptionalID(p.EntityRef) || !ValidLifecycleID(p.Revision) || !ValidLifecycleID(p.Question) || p.Options == nil || p.Metadata == nil || !settlementTime(p.CreatedAt) || !slices.Contains([]string{"run", "legacy", "interchange"}, p.Origin) || !slices.Contains([]string{"unclaimed", "reserved", "accepted", "settled"}, p.ConsumptionState) {
		return false
	}
	if p.Origin == "run" && !ValidLifecycleID(p.OutcomeID) {
		return false
	}
	if !outsideOptionalID(p.OutcomeID) {
		return false
	}
	return p.ResolvedAt == nil || settlementTime(*p.ResolvedAt)
}
func validOutsideViews(items []OutsideDecisionView, entity string) bool {
	if items == nil {
		return false
	}
	seen := map[string]bool{}
	for _, p := range items {
		if !validOutsideView(p) || seen[p.ID] || (entity != "" && p.EntityRef != entity) {
			return false
		}
		seen[p.ID] = true
	}
	return true
}
func validOutsideSelectionReceipt(p OutsideDecisionSelectionReceipt) bool {
	return p.Version == 1 && ValidLifecycleID(p.ReceiptID) && validOutsideSource(p.Source) && p.AuthorityNamespace == p.Source.Namespace() && ValidLifecycleID(p.OutcomeID) && ValidLifecycleID(p.EventID) && p.Sequence > 0 && ValidLifecycleDigest(p.EventDigest) && ValidLifecycleDigest(p.PublicationDigest) && settlementTime(p.AuthorizedAt)
}
func validOutsidePublicationReceipt(p OutsideDecisionPublicationReceipt) bool {
	return p.Version == 1 && ValidLifecycleID(p.ReceiptID) && ValidLifecycleID(p.ProviderNamespace) && ValidLifecycleID(p.OutcomeID) && ValidLifecycleID(p.SelectedEventID) && outsideOptionalID(p.EntityRef) && ValidLifecycleID(p.DecisionID) && ValidLifecycleID(p.DecisionRevision) && ValidLifecycleDigest(p.RequestDigest) && ValidLifecycleDigest(p.SourceBindingDigest) && settlementTime(p.AcknowledgedAt)
}
func validOutsideSelectionParams(p OutsideDecisionSelectionAuthorizeParams) bool {
	source, err := OutsideDecisionAuthoritySource(p.Authority)
	if err != nil || p.Authority.Kind != "worker" {
		return false
	}
	digest, err := OutsideDecisionEventDigest(p.Event)
	if err != nil || digest != p.EventDigest {
		return false
	}
	run, attempt, generation := source.RunIdentity()
	selected, err := executor.DecodeOutsideDecisionSelected(p.Event.Payload)
	if err != nil {
		return false
	}
	declared, err := DecodeOutsideDecisionSource(selected.SourceBinding)
	return err == nil && sameOutsideSource(declared, source) && p.Version == 1 && p.ExpectedProviderNamespace == source.Namespace() && ValidLifecycleID(p.OutcomeID) && p.Event.Kind == executor.OutsideDecisionSelected && p.Event.Stage == nil && p.Event.Durability == "required" && p.Event.RunID == run && p.Event.Attempt == attempt && p.Event.LeaseGeneration == generation && p.Event.ArtifactRef == nil && selected.OutcomeID == p.OutcomeID && selected.ProviderNamespace == source.Namespace() && selected.EntityRef == source.Entity() && selected.RequestDigest == p.PublicationDigest && ValidLifecycleDigest(p.PublicationDigest)
}
func validOutsideDecision(value any) bool {
	switch p := value.(type) {
	case OutsideDecisionAdmissionIdentity:
		return validOutsideAdmission(p)
	case OutsideDecisionWorkerSource:
		return validOutsideWorkerSource(p)
	case OutsideDecisionAdhocSource:
		return validOutsideAdhocSource(p)
	case OutsideDecisionSource:
		return validOutsideSource(p)
	case OutsideDecisionWorkerAuthority:
		return validOutsideWorker(p)
	case OutsideDecisionAdhocAuthority:
		return validOutsideAdhoc(p)
	case OutsideDecisionAuthority:
		return validOutsideAuthority(p)
	case OutsideDecisionHistoryReader:
		return validOutsideSource(p.Source) && outsideOptionalID(p.ReceiptID)
	case OutsideDecisionContractParams:
		return p.Version == 1
	case OutsideDecisionContractResult:
		got, want := slices.Clone(p.Methods), OutsideDecisionMethods()
		slices.Sort(got)
		slices.Sort(want)
		return p.Version == 1 && ValidLifecycleID(p.ProviderNamespace) && p.Contract == OutsideDecisionContract && p.LifecycleContract == DispatchLifecycleContract && p.SettlementContract == DispatchSettlementContract && p.Coherence == OutsideDecisionCoherence && p.Reservation == OutsideDecisionReservation && p.Publication == OutsideDecisionPublication && p.OutcomeAuthorization == OutsideDecisionOutcomeAuthorization && reflect.DeepEqual(got, want)
	case OutsideDecisionContextParams:
		return p.Version == 1 && ValidLifecycleID(p.ExpectedProviderNamespace) && ValidLifecycleID(p.RepoRoot) && ValidLifecycleID(p.EntityRef) && outsideOptionalID(p.DecisionID)
	case OutsideDecisionEntity:
		return ValidLifecycleID(p.ID) && p.Attributes != nil && outsideOptionalID(p.Status) && outsideOptionalID(p.Revision)
	case OutsideDecisionView:
		return validOutsideView(p)
	case OutsideDecisionContextResult:
		if p.Version != 1 || !ValidLifecycleID(p.ProviderNamespace) || !ValidLifecycleID(p.RepoRoot) || !ValidLifecycleID(p.EntityRef) || p.Entity.ID != p.EntityRef || !validOutsideDecision(p.Entity) || !ValidLifecycleID(p.ContextRevision) || !validOutsideViews(p.Decisions, p.EntityRef) || len(p.Decisions) > 1 {
			return false
		}
		if !p.EntityFound {
			return !p.RedispatchEligible && p.Entity.Status == "" && p.Entity.Revision == "" && len(p.Entity.Attributes) == 0 && p.RefusalReason != ""
		}
		if !ValidLifecycleID(p.Entity.Status) || !ValidLifecycleID(p.Entity.Revision) {
			return false
		}
		if p.RedispatchEligible {
			return p.RefusalReason == "" && len(p.Decisions) == 1 && p.Decisions[0].ResolvedAt == nil && p.Decisions[0].ConsumptionState == "unclaimed"
		}
		return p.RefusalReason != ""
	case OutsideDecisionInventoryParams:
		return p.Version == 1 && ValidLifecycleID(p.ExpectedProviderNamespace) && ValidLifecycleID(p.RepoRoot) && outsideOptionalID(p.EntityRef) && slices.Contains([]string{"pending", "all"}, p.Filter) && p.Limit > 0 && p.Limit <= 1000 && outsideOptionalID(p.Cursor)
	case OutsideDecisionInventoryResult:
		return p.Version == 1 && ValidLifecycleID(p.ProviderNamespace) && ValidLifecycleID(p.RepoRoot) && outsideOptionalID(p.EntityRef) && validOutsideViews(p.Items, p.EntityRef) && outsideOptionalID(p.NextCursor) && ValidLifecycleID(p.SnapshotRevision)
	case OutsideDecisionPublishParams:
		source, err := OutsideDecisionAuthoritySource(p.Authority)
		if err != nil {
			return false
		}
		digest, err := OutsideDecisionPublicationDigest(source, p.OutcomeID, p.SelectedEventID, p.Payload)
		if p.Authority.Kind == "adhoc" && !outsideAdhocPayloadMatches(p) {
			return false
		}
		return p.Version == 1 && p.ExpectedProviderNamespace == source.Namespace() && err == nil && digest == p.RequestDigest
	case OutsideDecisionPublicationReceipt:
		return validOutsidePublicationReceipt(p)
	case OutsideDecisionPublishResult:
		return p.Version == 1 && validOutsidePublicationReceipt(p.Receipt) && p.ProviderNamespace == p.Receipt.ProviderNamespace
	case OutsideDecisionPublicationReadParams:
		return p.Version == 1 && validOutsideDecision(p.Reader) && p.ExpectedProviderNamespace == p.Reader.Source.Namespace() && ValidLifecycleID(p.OutcomeID) && ValidLifecycleDigest(p.RequestDigest)
	case OutsideDecisionPublicationReadResult:
		if p.Version != 1 || !ValidLifecycleID(p.ProviderNamespace) || p.Receipts == nil || len(p.Receipts) > 1 || p.Found != (len(p.Receipts) == 1) {
			return false
		}
		for _, r := range p.Receipts {
			if !validOutsidePublicationReceipt(r) || r.ProviderNamespace != p.ProviderNamespace {
				return false
			}
		}
		return true
	case OutsideDecisionSelectionAuthorizeParams:
		return validOutsideSelectionParams(p)
	case OutsideDecisionSelectionReceipt:
		return validOutsideSelectionReceipt(p)
	case OutsideDecisionSelectionAuthorizeResult:
		return p.Version == 1 && validOutsideSelectionReceipt(p.Receipt) && p.ProviderNamespace == p.Receipt.AuthorityNamespace
	case OutsideDecisionSelectionReadParams:
		return p.Version == 1 && validOutsideDecision(p.Reader) && p.ExpectedProviderNamespace == p.Reader.Source.Namespace() && ValidLifecycleID(p.OutcomeID) && ValidLifecycleID(p.EventID) && ValidLifecycleDigest(p.EventDigest)
	case OutsideDecisionSelectionReadResult:
		if p.Version != 1 || !ValidLifecycleID(p.ProviderNamespace) || p.Receipts == nil || len(p.Receipts) > 1 || p.Found != (len(p.Receipts) == 1) {
			return false
		}
		for _, r := range p.Receipts {
			if !validOutsideSelectionReceipt(r) || r.AuthorityNamespace != p.ProviderNamespace {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// ValidateOutsideDecisionReservation is called only after explicit negotiation.
// It checks token shape, not freshness: the native Reserve writer recomputes the
// context under its authority transaction. Existing settlement-v1 is untouched.
func ValidateOutsideDecisionReservation(p WorkSessionReserveParams) error {
	if p.Begin.ExecutionSource == "redispatch" && !ValidLifecycleID(p.Begin.Metadata[OutsideDecisionContextRevision]) {
		return ErrorWithKind(CodeInvalidParams, "outside decision context revision required", ErrorKindLifecycleConflict)
	}
	return nil
}
