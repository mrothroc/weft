package daemonproto

import (
	"encoding/hex"
	"reflect"
	"sort"
	"strconv"
	"strings"
	coreplugin "wefthq.dev/weft/core/plugin"
)

func ValidLifecycleID(s string) bool { return len(s) <= 512 && strings.TrimSpace(s) != "" }
func ValidLifecycleDigest(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, e := hex.DecodeString(s)
	return e == nil
}
func ValidLifecycleGeneration(s string) bool {
	n, e := strconv.ParseInt(s, 10, 64)
	return e == nil && n > 0 && strconv.FormatInt(n, 10) == s
}
func ValidLifecycleBinding(b DispatchLifecycleBinding) bool {
	for _, s := range []string{b.AuthorityID, b.Scope, b.AdmissionKey, b.ProviderAdmissionKey, b.RunID, b.TaskID, b.SessionID, b.PreparationID, b.RepoRoot} {
		if !ValidLifecycleID(s) {
			return false
		}
	}
	return ValidLifecycleDigest(b.InputDigest) && (b.EscalationID == "" || ValidLifecycleID(b.EscalationID))
}
func ValidLifecycleHandle(h DispatchLifecycleHandle) bool {
	return ValidLifecycleGeneration(h.Generation) && ValidLifecycleID(h.ClaimID) && ValidLifecycleID(h.Token)
}

func ValidateLifecycle(value any) bool {
	v := reflect.ValueOf(value)
	if _, contractResult := value.(DispatchLifecycleContractResult); !contractResult {
		if f := v.FieldByName("Version"); f.IsValid() && f.Int() != DispatchLifecycleVersion {
			return false
		}
	}
	for _, name := range []string{"ProviderNamespace", "ExpectedProviderNamespace", "ClaimID", "OwnershipToken", "PreparationID", "SessionID", "EffectID"} {
		if f := v.FieldByName(name); f.IsValid() && !ValidLifecycleID(f.String()) {
			if _, ok := value.(WorkSessionEndParams); ok && name == "SessionID" && f.String() == "" {
				continue
			}
			return false
		}
	}
	if f := v.FieldByName("Binding"); f.IsValid() && !ValidLifecycleBinding(f.Interface().(DispatchLifecycleBinding)) {
		return false
	}
	if f := v.FieldByName("Handle"); f.IsValid() && !ValidLifecycleHandle(f.Interface().(DispatchLifecycleHandle)) {
		return false
	}
	switch p := value.(type) {
	case TaskIDParams:
		return ValidLifecycleID(p.TaskID)
	case TaskCompleteParams:
		return ValidLifecycleID(p.TaskID)
	case TaskFailParams:
		return ValidLifecycleID(p.TaskID) && ValidLifecycleID(p.Reason)
	case TaskLogProgressParams:
		return ValidLifecycleID(p.TaskID) && p.Percentage >= 0 && p.Percentage <= 100
	case TaskCreateEscalationParams:
		return ValidLifecycleID(p.TaskID) && ValidLifecycleID(p.Question)
	case LifecycleWorkflowStateParams:
		return ValidLifecycleID(p.ID) && ValidLifecycleID(p.State)
	case WorkSessionBeginParams:
		return ValidLifecycleID(p.TaskID) && ValidLifecycleID(p.RepoRoot) && (ValidLifecycleID(p.ExecutorName) || ValidLifecycleID(p.AgentID))
	case WorkSessionEndParams:
		return ValidLifecycleID(p.Status)
	case DispatchLifecycleContractResult:
		if p.Contract != DispatchLifecycleContract || p.Acceptance != "atomic-enqueue-v1" || p.SessionOwnership != "exclusive-reservation-v1" || p.Retention != "authority-lifetime" {
			return false
		}
		required := DispatchLifecycleMethods()
		methods := append([]string(nil), p.Methods...)
		sort.Strings(required)
		sort.Strings(methods)
		if !reflect.DeepEqual(required, methods) {
			return false
		}
		switch p.Version {
		case DispatchLifecycleVersion:
			// Delete this arm with "Remove v1 dispatch-lifecycle result acceptance once the external provider serves v2".
			return p.GuardedDispatchModes == nil
		case DispatchLifecycleContractResultVersion:
			if len(p.GuardedDispatchModes) == 0 {
				return false
			}
			seen := make(map[string]bool, len(p.GuardedDispatchModes))
			for _, mode := range p.GuardedDispatchModes {
				if !ValidDispatchMode(mode) || seen[mode] {
					return false
				}
				seen[mode] = true
			}
			return true
		default:
			return false
		}
	case DispatchLifecycleOpenParams:
		return ValidLifecycleGeneration(p.Generation)
	case DispatchLifecycleReadResult:
		return validLifecycleSnapshot(p)
	case DispatchLifecycleApplyParams:
		digest, e := DispatchLifecycleCommandDigest(p.Binding, p.Command)
		return validLifecycleCommand(p.Command) && e == nil && digest == p.CommandDigest
	case DispatchLifecycleApplyResult:
		return ValidLifecycleReceipt(p.Receipt) && p.Receipt.Binding == p.Binding && LifecycleGenerationAtMost(p.Receipt.AppliedGeneration, p.Handle.Generation)
	case DispatchLifecycleReceipt:
		return ValidLifecycleReceipt(p)
	case WorkSessionReserveParams:
		b := p.Begin
		sourceOK := b.ExecutionSource == "enqueue" || b.ExecutionSource == "redispatch"
		return ValidLifecycleID(b.TaskID) && ValidLifecycleID(b.RepoRoot) && ValidLifecycleID(b.AgentID) && sourceOK && (b.ReleaseID == "" || ValidLifecycleID(b.ReleaseID)) && b.Metadata != nil
	case WorkSessionReserveResult:
		switch p.State {
		case "reserved", "released":
			return p.RunID == nil && p.AbandonEffectID == nil
		case "bound", "transferred":
			return p.RunID != nil && ValidLifecycleID(*p.RunID) && p.AbandonEffectID == nil
		case "abandoned":
			return p.RunID != nil && ValidLifecycleID(*p.RunID) && p.AbandonEffectID != nil && ValidLifecycleID(*p.AbandonEffectID)
		default:
			return false
		}
	case WorkSessionReleaseResult:
		return p.State == "released"
	}
	return true
}

func LifecycleGenerationAtMost(a, b string) bool {
	x, e1 := strconv.ParseInt(a, 10, 64)
	y, e2 := strconv.ParseInt(b, 10, 64)
	return e1 == nil && e2 == nil && x > 0 && x <= y
}
func validLifecycleCommand(c DispatchLifecycleCommand) bool {
	switch c.Kind {
	case "reopen", "restore":
		return c.Reason != nil && len(*c.Reason) <= 4096 && strings.TrimSpace(*c.Reason) != "" && c.Actor != nil && ValidLifecycleID(*c.Actor)
	case "abandon", "seal_rejected":
		return c.Reason == nil && c.Actor == nil
	default:
		return false
	}
}
func ValidLifecycleReceipt(r DispatchLifecycleReceipt) bool {
	return validLifecycleReceipt(r, "pool")
}

// ValidLifecycleReceiptForPlacement applies the same receipt constraints to a
// lifecycle ledger exported by a named placement under its pinned authority.
func ValidLifecycleReceiptForPlacement(r DispatchLifecycleReceipt, placement string) bool {
	return coreplugin.ValidPlacementName(placement) && validLifecycleReceipt(r, placement)
}

func validLifecycleReceipt(r DispatchLifecycleReceipt, placement string) bool {
	_, offset := r.AcknowledgedAt.Zone()
	if r.Version != 1 || !ValidLifecycleBinding(r.Binding) || !ValidLifecycleID(r.EffectID) || !ValidLifecycleDigest(r.CommandDigest) || !ValidLifecycleGeneration(r.AppliedGeneration) || r.Result != "applied" || r.AcknowledgedAt.IsZero() || offset != 0 {
		return false
	}
	if r.Kind == "acceptance" {
		run := r.RunAdmission
		digest, err := DispatchAcceptanceDigest(r.Binding, r.RequestDigest)
		return err == nil && digest == r.CommandDigest && ValidLifecycleDigest(r.RequestDigest) && run != nil && run.Validate() == nil && run.RunID == r.Binding.RunID && run.Placement == placement && !run.DispatchedAt.IsZero() && r.SessionClosure == nil
	}
	if r.RequestDigest != "" || r.RunAdmission != nil {
		return false
	}
	if (r.Kind == "reopen" || r.Kind == "restore") && r.Binding.EscalationID == "" {
		return false
	}
	switch r.Kind {
	case "reopen", "restore", "seal_rejected":
		return r.SessionClosure == nil
	case "abandon":
		c := r.SessionClosure
		return c != nil && c.SessionID == r.Binding.SessionID && c.PreparationID == r.Binding.PreparationID && c.RunID == r.Binding.RunID && c.PreviousStatus == "active" && c.Status == "abandoned"
	default:
		return false
	}
}
func validLifecycleSnapshot(p DispatchLifecycleReadResult) bool {
	seen := map[string]bool{}
	ids := map[string]bool{}
	previous := ""
	for _, r := range p.Receipts {
		if !ValidLifecycleReceipt(r) || r.Binding != p.Binding || !LifecycleGenerationAtMost(r.AppliedGeneration, p.Handle.Generation) || seen[r.Kind] || ids[r.EffectID] || r.Kind < previous {
			return false
		}
		seen[r.Kind], ids[r.EffectID], previous = true, true, r.Kind
	}
	if seen["restore"] && !seen["reopen"] {
		return false
	}
	switch p.Phase {
	case "open":
		return !seen["seal_rejected"] && !seen["restore"] && !seen["abandon"] && !seen["acceptance"]
	case "rejecting":
		return seen["seal_rejected"] && !seen["abandon"] && !seen["acceptance"]
	case "rejected":
		return seen["seal_rejected"] && seen["abandon"] && !seen["acceptance"] && (!seen["reopen"] || seen["restore"])
	case "accepted":
		return seen["acceptance"] && !seen["seal_rejected"] && !seen["restore"] && !seen["abandon"]
	default:
		return false
	}
}
