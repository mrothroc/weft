package daemonproto

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"time"

	"wefthq.dev/weft/core/executor"
)

const (
	MethodSchedulerDispatchContract  = "scheduler_dispatch_contract"
	MethodSchedulerDispatchTransfer  = "scheduler_dispatch_transfer"
	MethodSchedulerDispatchReconcile = "scheduler_dispatch_reconcile"
	MethodSchedulerDispatchCancel    = "scheduler_dispatch_cancel"
	SchedulerDispatchContract        = "scheduler-dispatch-producer-v1"
)

// SchedulerAdmissionKey names a provider occurrence. It is not the provider's
// admission key, a worker grant or an execution authorization.
func SchedulerAdmissionKey(namespace, root, work, occurrence string) (string, error) {
	h := sha256.New()
	for _, value := range []string{namespace, root, work, occurrence} {
		if !ValidLifecycleID(value) {
			return "", LifecycleInvalid("scheduler_origin")
		}
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(value)))
		_, _ = h.Write(length[:])
		_, _ = h.Write([]byte(value))
	}
	return "scheduler:v1:" + hex.EncodeToString(h.Sum(nil)), nil
}

// SchedulerLeaseRequestDigest deliberately excludes the action: resolve seals
// exactly the acquire request, including its original selection window.
func SchedulerLeaseRequestDigest(p SchedulerLeaseParams) (string, error) {
	raw, err := json.Marshal(struct {
		Contract          string         `json:"contract"`
		Version           int            `json:"version"`
		ReservationID     string         `json:"reservation_id"`
		ProviderNamespace string         `json:"provider_namespace"`
		RepoRoot          string         `json:"repo_root"`
		ProducerID        string         `json:"producer_id"`
		Window            FrontierWindow `json:"window"`
	}{"scheduler-lease-reservation-v2", p.Version, p.ReservationID, p.ProviderNamespace, p.RepoRoot, p.ProducerID, p.Window})
	if err != nil {
		return "", err
	}
	return DispatchRequestDigest(raw)
}
func validSchedulerLeaseParams(p SchedulerLeaseParams) bool {
	if p.Version == 1 {
		return p.Action == "" && p.ReservationID == "" && p.ProviderNamespace == "" && p.RepoRoot == "" && p.ProducerID == "" && p.RequestDigest == ""
	}
	if p.Version != 2 || (p.Action != "acquire" && p.Action != "resolve") || !ValidLifecycleID(p.ReservationID) || !ValidLifecycleID(p.ProviderNamespace) || !filepath.IsAbs(p.RepoRoot) || filepath.Clean(p.RepoRoot) != p.RepoRoot || !ValidLifecycleID(p.ProducerID) {
		return false
	}
	for _, id := range p.Window.IDs {
		if !ValidLifecycleID(id) {
			return false
		}
	}
	digest, err := SchedulerLeaseRequestDigest(p)
	return err == nil && digest == p.RequestDigest
}

// SchedulerLeaseResult is a durable grant-or-negative receipt. A negative seal
// has no task/session/run. A granted receipt never authorizes a second grant.
type SchedulerLeaseResult struct {
	Version           int                 `json:"version"`
	ReservationID     string              `json:"reservation_id"`
	ProviderNamespace string              `json:"provider_namespace"`
	RepoRoot          string              `json:"repo_root"`
	ProducerID        string              `json:"producer_id"`
	RequestDigest     string              `json:"request_digest"`
	State             string              `json:"state"`
	ReceiptID         string              `json:"receipt_id"`
	AcknowledgedAt    time.Time           `json:"acknowledged_at"`
	Reason            string              `json:"reason,omitempty"`
	Grant             *SchedulerWorkLease `json:"grant,omitempty"`
	OccurrenceID      string              `json:"occurrence_id,omitempty"`
	AdmissionKey      string              `json:"admission_key,omitempty"`
	GrantState        string              `json:"grant_state,omitempty"`
}

func validSchedulerLeaseResult(r SchedulerLeaseResult) bool {
	if r.Version != 2 || !ValidLifecycleID(r.ReservationID) || !ValidLifecycleID(r.ProviderNamespace) || !filepath.IsAbs(r.RepoRoot) || filepath.Clean(r.RepoRoot) != r.RepoRoot || !ValidLifecycleID(r.ProducerID) || !ValidLifecycleDigest(r.RequestDigest) || !ValidLifecycleID(r.ReceiptID) || !ValidSchedulerExpiry(r.AcknowledgedAt) {
		return false
	}
	switch r.State {
	case "sealed_no_grant":
		return (r.Reason == "no_work" || r.Reason == "resolved_before_grant") && r.Grant == nil && r.OccurrenceID == "" && r.AdmissionKey == "" && r.GrantState == ""
	case "granted":
		if r.Reason != "" || r.Grant == nil || !ValidLifecycleID(r.OccurrenceID) || !slices.Contains([]string{"payload_pending", "ready", "expired", "recovery", "released", "transferred"}, r.GrantState) {
			return false
		}
		g := r.Grant
		ok, _ := schedulerLifecycleValid(*g)
		key, err := SchedulerAdmissionKey(r.ProviderNamespace, r.RepoRoot, g.Item.Key, r.OccurrenceID)
		return ok && err == nil && r.AdmissionKey == key && g.Acquisition.ProviderNamespace == r.ProviderNamespace && g.Acquisition.RepoRoot == r.RepoRoot
	}
	return false
}
func DecodeSchedulerLeaseResult(raw json.RawMessage) (SchedulerLeaseResult, error) {
	return DecodeLifecycle[SchedulerLeaseResult](raw, schedulerDispatchValid)
}

// SchedulerDispatchOrigin binds selection history to an admission, never to a
// task-ID-only cleanup. The full acquisition is private bearer protocol data.
type SchedulerDispatchOrigin struct {
	ProviderNamespace string `json:"provider_namespace"`
	RepoRoot          string `json:"repo_root"`
	WorkKey           string `json:"work_key"`
	OccurrenceID      string `json:"occurrence_id"`
	AdmissionKey      string `json:"admission_key"`
}

func validSchedulerDispatchOrigin(o SchedulerDispatchOrigin) bool {
	key, err := SchedulerAdmissionKey(o.ProviderNamespace, o.RepoRoot, o.WorkKey, o.OccurrenceID)
	return err == nil && filepath.IsAbs(o.RepoRoot) && filepath.Clean(o.RepoRoot) == o.RepoRoot && key == o.AdmissionKey
}

type SchedulerDispatchContractResult struct {
	Version           int      `json:"version"`
	Contract          string   `json:"contract"`
	ProviderNamespace string   `json:"provider_namespace"`
	LeaseVersion      int      `json:"lease_version"`
	Methods           []string `json:"methods"`
	NegativeSeal      string   `json:"negative_seal"`
	Transfer          string   `json:"transfer"`
	Feedback          string   `json:"feedback"`
	Cancellation      string   `json:"cancellation"`
	Retention         string   `json:"retention"`
}

func SchedulerDispatchMethods() []string {
	return []string{MethodSchedulerDispatchContract, MethodSchedulerDispatchTransfer, MethodSchedulerDispatchReconcile, MethodSchedulerDispatchCancel}
}
func ValidSchedulerDispatchContract(r SchedulerDispatchContractResult) bool {
	if r.Version != 1 || r.Contract != SchedulerDispatchContract || !ValidLifecycleID(r.ProviderNamespace) || r.LeaseVersion != 2 || r.NegativeSeal != "durable-fenced-v1" || r.Transfer != "atomic-selection-submission-v1" || r.Feedback != "atomic-worker-outcome-v1" || r.Cancellation != "exact-occurrence-v1" || r.Retention != "authority-lifetime" {
		return false
	}
	if len(r.Methods) != 4 {
		return false
	}
	for _, method := range SchedulerDispatchMethods() {
		if !slices.Contains(r.Methods, method) {
			return false
		}
	}
	return true
}

// SchedulerDispatchPreparation captures preliminary ownership inside the scheduler
// contract. The ordinary reservation protocol remains unchanged.
type SchedulerDispatchPreparation struct {
	Version                   int                         `json:"version"`
	PreparationID             string                      `json:"preparation_id"`
	ExpectedProviderNamespace string                      `json:"expected_provider_namespace"`
	Begin                     DispatchSessionBegin        `json:"begin"`
	Scheduler                 *SchedulerDispatchSelection `json:"selection"`
}

func (p SchedulerDispatchPreparation) Reservation() WorkSessionReserveParams {
	return WorkSessionReserveParams{Version: p.Version, PreparationID: p.PreparationID, ExpectedProviderNamespace: p.ExpectedProviderNamespace, Begin: p.Begin}
}
func DecodeSchedulerDispatchPreparation(raw json.RawMessage) (SchedulerDispatchPreparation, error) {
	return DecodeLifecycle[SchedulerDispatchPreparation](raw, func(v any) (bool, bool) {
		p, ok := v.(SchedulerDispatchPreparation)
		return ok && ValidateLifecycle(p.Reservation()) && p.Scheduler != nil && ValidSchedulerDispatchSelection(*p.Scheduler) && p.Scheduler.Origin.WorkKey == p.Begin.TaskID && p.Scheduler.Origin.RepoRoot == p.Begin.RepoRoot && p.Scheduler.Origin.ProviderNamespace == p.ExpectedProviderNamespace, ok
	})
}

type SchedulerDispatchTransferParams struct {
	Preparation   *SchedulerDispatchPreparation `json:"preparation,omitempty"`
	Version       int                           `json:"version"`
	Target        DispatchLifecycleOpenParams   `json:"target"`
	Source        SchedulerAcquisition          `json:"source"`
	Origin        SchedulerDispatchOrigin       `json:"origin"`
	EffectID      string                        `json:"effect_id"`
	CommandDigest string                        `json:"command_digest"`
}
type SchedulerDispatchTransferReceipt struct {
	Version        int                      `json:"version"`
	Origin         SchedulerDispatchOrigin  `json:"origin"`
	Source         SchedulerAcquisition     `json:"source"`
	Binding        DispatchLifecycleBinding `json:"binding"`
	EffectID       string                   `json:"effect_id"`
	CommandDigest  string                   `json:"command_digest"`
	AcknowledgedAt time.Time                `json:"acknowledged_at"`
}
type SchedulerDispatchTransferResult struct {
	Preparation *WorkSessionReserveResult        `json:"preparation,omitempty"`
	Version     int                              `json:"version"`
	Target      DispatchLifecycleOpenResult      `json:"target"`
	Receipt     SchedulerDispatchTransferReceipt `json:"receipt"`
}

// SchedulerDispatchWorkerGrant is deliberately non-bearer. A historical grant
// is never presented as live; current authority is checked at each mutation.
type SchedulerDispatchWorkerGrant struct {
	Attempt         int    `json:"attempt"`
	LeaseGeneration string `json:"lease_generation"`
	State           string `json:"state"`
}
type SchedulerDispatchExecutionIdentity struct {
	Version                int                           `json:"version"`
	ProviderNamespace      string                        `json:"provider_namespace"`
	RepoRoot               string                        `json:"repo_root"`
	WorkKey                string                        `json:"work_key"`
	AdmissionKey           string                        `json:"admission_key"`
	ProviderAdmissionKey   string                        `json:"provider_admission_key"`
	Run                    executor.RunAdmission         `json:"run"`
	Origin                 string                        `json:"origin"`
	OccurrenceID           string                        `json:"occurrence_id"`
	SelectionAcquisitionID string                        `json:"selection_acquisition_id"`
	SelectionGeneration    string                        `json:"selection_generation"`
	State                  string                        `json:"state"`
	Accepted               bool                          `json:"accepted"`
	WorkerGrant            *SchedulerDispatchWorkerGrant `json:"worker_grant,omitempty"`
}

// SchedulerDispatchFeedbackReceipt records the sole worker terminal disposition
// for an accepted scheduler run. It conveys no bearer or process-drain proof.
type SchedulerDispatchFeedbackReceipt struct {
	Version        int                          `json:"version"`
	Binding        DispatchLifecycleBinding     `json:"binding"`
	WorkerGrant    SchedulerDispatchWorkerGrant `json:"worker_grant"`
	Outcome        string                       `json:"outcome"`
	AcknowledgedAt time.Time                    `json:"acknowledged_at"`
}

func DecodeSchedulerDispatchFeedbackReceipt(raw json.RawMessage) (SchedulerDispatchFeedbackReceipt, error) {
	return DecodeLifecycle[SchedulerDispatchFeedbackReceipt](raw, schedulerDispatchValid)
}

// SchedulerDispatchPolicyRequest is a read of the exact captured selection.
// Parameters retain the existing workflow/prerequisite request schema.
type SchedulerDispatchPolicyRequest struct {
	Selection  SchedulerDispatchSelection `json:"selection"`
	Kind       string                     `json:"kind"`
	Parameters json.RawMessage            `json:"parameters"`
}
type SchedulerDispatchPolicyResult struct {
	Selection   SchedulerDispatchSelection `json:"selection"`
	Kind        string                     `json:"kind"`
	InputDigest string                     `json:"input_digest"`
	Result      json.RawMessage            `json:"result"`
}

func validSchedulerPolicy(p SchedulerDispatchPolicyRequest) bool {
	return ValidSchedulerDispatchSelection(p.Selection) && (p.Kind == "workflow_start_state" || p.Kind == "prerequisite_check") && len(p.Parameters) > 0 && json.Valid(p.Parameters) && string(p.Parameters) != "null"
}

type SchedulerDispatchReconcileParams struct {
	Policy            *SchedulerDispatchPolicyRequest `json:"policy,omitempty"`
	Version           int                             `json:"version"`
	ProviderNamespace string                          `json:"provider_namespace"`
	RepoRoot          string                          `json:"repo_root"`
	Cursor            string                          `json:"cursor,omitempty"`
	Limit             int                             `json:"limit"`
	RunID             string                          `json:"run_id,omitempty"`
}
type SchedulerDispatchObservation struct {
	Identity     SchedulerDispatchExecutionIdentity `json:"identity"`
	Transfer     SchedulerDispatchTransferReceipt   `json:"transfer"`
	Lifecycle    DispatchLifecycleReadResult        `json:"lifecycle"`
	Outcome      string                             `json:"outcome,omitempty"`
	RecoveryHold string                             `json:"recovery_hold,omitempty"`
}
type SchedulerDispatchReconcileResult struct {
	Policy            *SchedulerDispatchPolicyResult `json:"policy,omitempty"`
	Version           int                            `json:"version"`
	ProviderNamespace string                         `json:"provider_namespace"`
	RepoRoot          string                         `json:"repo_root"`
	Observations      []SchedulerDispatchObservation `json:"observations"`
	Cursor            string                         `json:"cursor,omitempty"`
	Complete          bool                           `json:"complete"`
	NextDue           *time.Time                     `json:"next_due,omitempty"`
}

// Cancel target is a closed union: an exact selection OR published candidate.
type SchedulerDispatchCancelParams struct {
	Version       int                          `json:"version"`
	Origin        SchedulerDispatchOrigin      `json:"origin"`
	Source        *SchedulerAcquisition        `json:"source,omitempty"`
	Target        *DispatchLifecycleReadParams `json:"target,omitempty"`
	EffectID      string                       `json:"effect_id"`
	CommandDigest string                       `json:"command_digest"`
}
type SchedulerDispatchCancelResult struct {
	Version        int                     `json:"version"`
	Origin         SchedulerDispatchOrigin `json:"origin"`
	EffectID       string                  `json:"effect_id"`
	CommandDigest  string                  `json:"command_digest"`
	Result         string                  `json:"result"`
	AcknowledgedAt time.Time               `json:"acknowledged_at"`
}

func SchedulerDispatchTransferDigest(p SchedulerDispatchTransferParams) (string, error) {
	raw, err := json.Marshal(struct {
		Version int                         `json:"version"`
		Source  SchedulerAcquisition        `json:"source"`
		Origin  SchedulerDispatchOrigin     `json:"origin"`
		Target  DispatchLifecycleOpenParams `json:"target"`
	}{p.Version, p.Source, p.Origin, p.Target})
	if err != nil {
		return "", err
	}
	return DispatchRequestDigest(raw)
}
func SchedulerDispatchCancelDigest(p SchedulerDispatchCancelParams) (string, error) {
	raw, err := json.Marshal(struct {
		Version int                          `json:"version"`
		Origin  SchedulerDispatchOrigin      `json:"origin"`
		Source  *SchedulerAcquisition        `json:"source,omitempty"`
		Target  *DispatchLifecycleReadParams `json:"target,omitempty"`
	}{p.Version, p.Origin, p.Source, p.Target})
	if err != nil {
		return "", err
	}
	return DispatchRequestDigest(raw)
}
func validSchedulerTransferReceipt(r SchedulerDispatchTransferReceipt) bool {
	return r.Version == 1 && validSchedulerDispatchOrigin(r.Origin) && ValidSchedulerAcquisition(r.Source) && ValidLifecycleBinding(r.Binding) && ValidLifecycleID(r.EffectID) && ValidLifecycleDigest(r.CommandDigest) && ValidSchedulerExpiry(r.AcknowledgedAt) && r.Source.TaskID == r.Origin.WorkKey && r.Source.RepoRoot == r.Origin.RepoRoot && r.Source.ProviderNamespace == r.Origin.ProviderNamespace && r.Binding.TaskID == r.Origin.WorkKey && r.Binding.RepoRoot == r.Origin.RepoRoot && r.Binding.AdmissionKey == r.Origin.AdmissionKey
}
func validSchedulerExecutionIdentity(p SchedulerDispatchExecutionIdentity) bool {
	o := SchedulerDispatchOrigin{p.ProviderNamespace, p.RepoRoot, p.WorkKey, p.OccurrenceID, p.AdmissionKey}
	if p.Version != 1 || !validSchedulerDispatchOrigin(o) || !ValidLifecycleID(p.ProviderAdmissionKey) || p.Run.Validate() != nil || p.Run.Placement != "pool" || p.Origin != "scheduler" || !ValidLifecycleID(p.SelectionAcquisitionID) || !ValidLifecycleGeneration(p.SelectionGeneration) {
		return false
	}
	if !slices.Contains([]string{"transferred", "pending", "leased", "complete", "failed", "escalated", "cancelled", "recovery"}, p.State) || p.Accepted != (p.State != "transferred") {
		return false
	}
	if g := p.WorkerGrant; g != nil {
		if !p.Accepted || g.Attempt <= 0 || !ValidLifecycleGeneration(g.LeaseGeneration) || (g.State != "current" && g.State != "historical") || (g.State == "current" && p.State != "leased") {
			return false
		}
	}
	return p.State != "leased" || p.WorkerGrant != nil && p.WorkerGrant.State == "current"
}
func schedulerDispatchValid(value any) (bool, bool) {
	switch p := value.(type) {
	case SchedulerLeaseResult:
		return validSchedulerLeaseResult(p), true
	case SchedulerDispatchContractResult:
		return ValidSchedulerDispatchContract(p), true
	case SchedulerDispatchTransferParams:
		if p.Preparation != nil {
			raw, err := json.Marshal(p.Preparation)
			_, e := DecodeSchedulerDispatchPreparation(raw)
			return err == nil && e == nil && p.Version == 1 && p.Target == (DispatchLifecycleOpenParams{}) && p.Source == (SchedulerAcquisition{}) && p.Origin == (SchedulerDispatchOrigin{}) && p.EffectID == "" && p.CommandDigest == "", true
		}
		digest, err := SchedulerDispatchTransferDigest(p)
		return p.Version == 1 && ValidateLifecycle(p.Target) && validSchedulerDispatchOrigin(p.Origin) && ValidSchedulerAcquisition(p.Source) && p.Source.TaskID == p.Origin.WorkKey && p.Source.RepoRoot == p.Origin.RepoRoot && p.Source.ProviderNamespace == p.Origin.ProviderNamespace && p.Target.ExpectedProviderNamespace == p.Origin.ProviderNamespace && p.Target.Binding.TaskID == p.Origin.WorkKey && p.Target.Binding.RepoRoot == p.Origin.RepoRoot && p.Target.Binding.AdmissionKey == p.Origin.AdmissionKey && ValidLifecycleID(p.EffectID) && err == nil && digest == p.CommandDigest, true
	case SchedulerDispatchTransferReceipt:
		return validSchedulerTransferReceipt(p), true
	case SchedulerDispatchTransferResult:
		if p.Preparation != nil {
			return p.Version == 1 && ValidateLifecycle(*p.Preparation) && p.Target == (DispatchLifecycleOpenResult{}) && p.Receipt == (SchedulerDispatchTransferReceipt{}), true
		}
		return p.Version == 1 && ValidateLifecycle(p.Target) && validSchedulerTransferReceipt(p.Receipt) && p.Target.Binding == p.Receipt.Binding && p.Target.ProviderNamespace == p.Receipt.Origin.ProviderNamespace, true
	case SchedulerDispatchFeedbackReceipt:
		return p.Version == 1 && ValidLifecycleBinding(p.Binding) && p.WorkerGrant.Attempt > 0 && ValidLifecycleGeneration(p.WorkerGrant.LeaseGeneration) && p.WorkerGrant.State == "historical" && slices.Contains([]string{"complete", "fail", "escalate"}, p.Outcome) && ValidSchedulerExpiry(p.AcknowledgedAt), true
	case SchedulerDispatchExecutionIdentity:
		return validSchedulerExecutionIdentity(p), true
	case SchedulerDispatchReconcileParams:
		if p.Policy != nil {
			return p.Version == 1 && validSchedulerPolicy(*p.Policy) && p.ProviderNamespace == p.Policy.Selection.Origin.ProviderNamespace && p.RepoRoot == p.Policy.Selection.Origin.RepoRoot && p.RunID == "" && p.Cursor == "" && p.Limit == 1, true
		}
		return p.Version == 1 && ValidLifecycleID(p.ProviderNamespace) && filepath.IsAbs(p.RepoRoot) && filepath.Clean(p.RepoRoot) == p.RepoRoot && p.Limit > 0 && p.Limit <= 1000 && (p.RunID == "" || ValidLifecycleID(p.RunID)) && (p.Cursor == "" || ValidLifecycleID(p.Cursor)), true
	case SchedulerDispatchReconcileResult:
		if p.Policy != nil {
			r := p.Policy
			return p.Version == 1 && ValidSchedulerDispatchSelection(r.Selection) && r.Selection.Origin.ProviderNamespace == p.ProviderNamespace && r.Selection.Origin.RepoRoot == p.RepoRoot && (r.Kind == "workflow_start_state" || r.Kind == "prerequisite_check") && ValidLifecycleDigest(r.InputDigest) && json.Valid(r.Result) && string(r.Result) != "null" && p.Observations != nil && len(p.Observations) == 0 && p.Complete && p.Cursor == "" && p.NextDue == nil, true
		}
		if p.Version != 1 || !ValidLifecycleID(p.ProviderNamespace) || !filepath.IsAbs(p.RepoRoot) || p.Observations == nil || p.Complete != (p.Cursor == "") || p.NextDue != nil && !ValidSchedulerExpiry(*p.NextDue) {
			return false, true
		}
		seen := map[string]bool{}
		for _, o := range p.Observations {
			i := o.Identity
			if !validSchedulerExecutionIdentity(i) || !validSchedulerTransferReceipt(o.Transfer) || !ValidateLifecycle(o.Lifecycle) || i.ProviderNamespace != p.ProviderNamespace || i.RepoRoot != p.RepoRoot || i.Run.RunID != o.Transfer.Binding.RunID || i.ProviderAdmissionKey != o.Transfer.Binding.ProviderAdmissionKey || i.AdmissionKey != o.Transfer.Origin.AdmissionKey || i.OccurrenceID != o.Transfer.Origin.OccurrenceID || i.SelectionAcquisitionID != o.Transfer.Source.AcquisitionID || i.SelectionGeneration != o.Transfer.Source.Lease.Generation || i.WorkKey != o.Transfer.Binding.TaskID || o.Lifecycle.Binding != o.Transfer.Binding || o.Lifecycle.ProviderNamespace != p.ProviderNamespace || seen[i.Run.RunID] {
				return false, true
			}
			if o.Outcome != "" && !slices.Contains([]string{"complete", "fail", "escalate", "cancel", "lease_loss", "worker_crash"}, o.Outcome) {
				return false, true
			}
			if o.RecoveryHold != "" && !ValidLifecycleID(o.RecoveryHold) {
				return false, true
			}
			seen[i.Run.RunID] = true
		}
		return true, true
	case SchedulerDispatchCancelParams:
		if p.Version != 1 || !validSchedulerDispatchOrigin(p.Origin) || !ValidLifecycleID(p.EffectID) || (p.Source == nil) == (p.Target == nil) {
			return false, true
		}
		if a := p.Source; a != nil && (!ValidSchedulerAcquisition(*a) || a.TaskID != p.Origin.WorkKey || a.RepoRoot != p.Origin.RepoRoot || a.ProviderNamespace != p.Origin.ProviderNamespace) {
			return false, true
		}
		if target := p.Target; target != nil && (!ValidateLifecycle(*target) || target.Binding.TaskID != p.Origin.WorkKey || target.Binding.RepoRoot != p.Origin.RepoRoot || target.Binding.AdmissionKey != p.Origin.AdmissionKey || target.ExpectedProviderNamespace != p.Origin.ProviderNamespace) {
			return false, true
		}
		digest, err := SchedulerDispatchCancelDigest(p)
		return err == nil && digest == p.CommandDigest, true
	case SchedulerDispatchCancelResult:
		return p.Version == 1 && validSchedulerDispatchOrigin(p.Origin) && ValidLifecycleID(p.EffectID) && ValidLifecycleDigest(p.CommandDigest) && slices.Contains([]string{"applied", "already_settled", "uncertain"}, p.Result) && ValidSchedulerExpiry(p.AcknowledgedAt), true
	}
	return false, false
}
func DecodeSchedulerDispatchContractResult(raw json.RawMessage) (SchedulerDispatchContractResult, error) {
	return DecodeLifecycle[SchedulerDispatchContractResult](raw, schedulerDispatchValid)
}
func DecodeSchedulerDispatchTransferParams(raw json.RawMessage) (SchedulerDispatchTransferParams, error) {
	return DecodeLifecycle[SchedulerDispatchTransferParams](raw, schedulerDispatchValid)
}
func DecodeSchedulerDispatchTransferResult(raw json.RawMessage) (SchedulerDispatchTransferResult, error) {
	return DecodeLifecycle[SchedulerDispatchTransferResult](raw, schedulerDispatchValid)
}
func DecodeSchedulerDispatchTransferReceipt(raw json.RawMessage) (SchedulerDispatchTransferReceipt, error) {
	return DecodeLifecycle[SchedulerDispatchTransferReceipt](raw, schedulerDispatchValid)
}
func DecodeSchedulerDispatchExecutionIdentity(raw json.RawMessage) (SchedulerDispatchExecutionIdentity, error) {
	return DecodeLifecycle[SchedulerDispatchExecutionIdentity](raw, schedulerDispatchValid)
}
func DecodeSchedulerDispatchReconcileParams(raw json.RawMessage) (SchedulerDispatchReconcileParams, error) {
	return DecodeLifecycle[SchedulerDispatchReconcileParams](raw, schedulerDispatchValid)
}
func DecodeSchedulerDispatchReconcileResult(raw json.RawMessage) (SchedulerDispatchReconcileResult, error) {
	return DecodeLifecycle[SchedulerDispatchReconcileResult](raw, schedulerDispatchValid)
}
func DecodeSchedulerDispatchCancelParams(raw json.RawMessage) (SchedulerDispatchCancelParams, error) {
	return DecodeLifecycle[SchedulerDispatchCancelParams](raw, schedulerDispatchValid)
}
func DecodeSchedulerDispatchCancelResult(raw json.RawMessage) (SchedulerDispatchCancelResult, error) {
	return DecodeLifecycle[SchedulerDispatchCancelResult](raw, schedulerDispatchValid)
}

// SchedulerDispatchSelection is invocation authority for a preliminary session;
// its source capture is never part of the immutable dispatch input identity.
type SchedulerDispatchSelection struct {
	Origin SchedulerDispatchOrigin `json:"origin"`
	Source SchedulerAcquisition    `json:"source"`
}

func ValidSchedulerDispatchSelection(p SchedulerDispatchSelection) bool {
	return validSchedulerDispatchOrigin(p.Origin) && ValidSchedulerAcquisition(p.Source) && p.Source.TaskID == p.Origin.WorkKey && p.Source.ProviderNamespace == p.Origin.ProviderNamespace && p.Source.RepoRoot == p.Origin.RepoRoot
}
func DecodeSchedulerDispatchSelection(raw json.RawMessage) (SchedulerDispatchSelection, error) {
	return DecodeLifecycle[SchedulerDispatchSelection](raw, func(value any) (bool, bool) {
		p, ok := value.(SchedulerDispatchSelection)
		return ok && ValidSchedulerDispatchSelection(p), ok
	})
}
