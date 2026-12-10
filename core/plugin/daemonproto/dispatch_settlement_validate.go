package daemonproto

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"time"
)

func settlementTime(t time.Time) bool { _, offset := t.Zone(); return !t.IsZero() && offset == 0 }
func validSettlementCommand(c DispatchSettlementCommand) bool {
	return c.Kind == "resolve" && ValidLifecycleID(c.EscalationRevision) &&
		strings.TrimSpace(c.Answer) != "" && len(c.Answer) <= 4096 && ValidLifecycleID(c.Actor) &&
		ValidLifecycleID(c.AcceptanceEffectID) && ValidLifecycleDigest(c.AcceptanceCommandDigest)
}

func DispatchSettlementCommandDigest(b DispatchLifecycleBinding, c DispatchSettlementCommand) (string, error) {
	if !ValidLifecycleBinding(b) || !ValidLifecycleID(b.EscalationID) || !validSettlementCommand(c) {
		return "", LifecycleInvalid("settlement_command")
	}
	raw, err := json.Marshal(struct {
		Version int                       `json:"version"`
		Binding DispatchLifecycleBinding  `json:"binding"`
		Command DispatchSettlementCommand `json:"command"`
	}{1, b, c})
	if err != nil {
		return "", err
	}
	return DispatchRequestDigest(raw)
}

func validSettlementReceipt(r DispatchSettlementReceipt) bool {
	digest, err := DispatchSettlementCommandDigest(r.Binding, r.Command)
	s := r.Resolution
	return err == nil && ValidateLifecycle(r) && r.Version == 1 && r.Kind == "resolve" &&
		r.Result == "applied" && r.EffectID != r.Command.AcceptanceEffectID && digest == r.CommandDigest && ValidLifecycleGeneration(r.AppliedGeneration) &&
		settlementTime(r.AcknowledgedAt) && s.EscalationID == r.Binding.EscalationID && s.TaskID == r.Binding.TaskID &&
		s.PreviousRevision == r.Command.EscalationRevision && ValidLifecycleID(s.Revision) && s.Revision != s.PreviousRevision &&
		s.Answer == r.Command.Answer && s.ResolvedBy == r.Command.Actor && s.ResolvedAt.Equal(r.AcknowledgedAt) && settlementTime(s.ResolvedAt)
}

// ValidateDispatchSettlement is an explicit DecodeLifecycle extension; it has no
// global registration and never changes the existing lifecycle-v1 unions.
func ValidateDispatchSettlement(value any) (bool, bool) {
	switch p := value.(type) {
	case DispatchSettlementCommand:
		return validSettlementCommand(p), true
	case DispatchPendingEscalation:
		return ValidLifecycleID(p.ID) && ValidLifecycleID(p.TaskID) && ValidLifecycleID(p.Revision) &&
			strings.TrimSpace(p.Question) != "" && p.Options != nil && p.Metadata != nil && settlementTime(p.CreatedAt), true
	case DispatchSettlementContractResult:
		methods, want := append([]string(nil), p.Methods...), DispatchSettlementMethods()
		sort.Strings(methods)
		sort.Strings(want)
		return ValidateLifecycle(p) && p.Contract == DispatchSettlementContract && p.LifecycleContract == DispatchLifecycleContract &&
			p.Atomicity == "resolution-and-receipt-v1" && p.Claim == "exclusive-escalation-consumption-v1" &&
			p.Retention == "authority-lifetime" && reflect.DeepEqual(methods, want), true
	case DispatchSettlementPendingParams:
		return ValidateLifecycle(p) && ValidLifecycleID(p.RepoRoot) && (p.TaskID == "" || ValidLifecycleID(p.TaskID)), true
	case DispatchSettlementPendingResult:
		if !ValidateLifecycle(p) || !ValidLifecycleID(p.RepoRoot) || (p.TaskID != "" && !ValidLifecycleID(p.TaskID)) || p.Escalations == nil {
			return false, true
		}
		seen := map[string]bool{}
		for _, e := range p.Escalations {
			valid, _ := ValidateDispatchSettlement(e)
			if !valid || seen[e.ID] || (p.TaskID != "" && e.TaskID != p.TaskID) {
				return false, true
			}
			seen[e.ID] = true
		}
		return true, true
	case DispatchSettlementReceipt:
		return validSettlementReceipt(p), true
	case DispatchSettlementApplyParams:
		digest, err := DispatchSettlementCommandDigest(p.Binding, p.Command)
		return ValidateLifecycle(p) && err == nil && digest == p.CommandDigest, true
	case DispatchSettlementApplyResult:
		return ValidateLifecycle(p) && validSettlementReceipt(p.Receipt) && p.Receipt.Binding == p.Binding &&
			LifecycleGenerationAtMost(p.Receipt.AppliedGeneration, p.Handle.Generation), true
	case DispatchSettlementReadResult:
		if p.Version != 1 || !ValidateLifecycle(p.Lifecycle) || len(p.Receipts) > 1 || p.Receipts == nil {
			return false, true
		}
		for _, receipt := range p.Receipts {
			if !validSettlementReceipt(receipt) || receipt.Binding != p.Lifecycle.Binding || p.Lifecycle.Phase != "accepted" ||
				!LifecycleGenerationAtMost(receipt.AppliedGeneration, p.Lifecycle.Handle.Generation) {
				return false, true
			}
			matched := false
			for _, a := range p.Lifecycle.Receipts {
				if a.EffectID == receipt.EffectID {
					return false, true
				}
				if a.Kind == "acceptance" && a.EffectID == receipt.Command.AcceptanceEffectID && a.CommandDigest == receipt.Command.AcceptanceCommandDigest {
					matched = true
				}
			}
			if !matched {
				return false, true
			}
		}
		return true, true
	default:
		return false, false
	}
}
