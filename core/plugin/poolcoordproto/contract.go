// Package poolcoordproto defines the private pool coordination wire contract.
package poolcoordproto

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"strings"

	"wefthq.dev/weft/core/timefmt"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

const (
	Version                = 1
	MethodPoolTaskContract = "pool_task_contract"
	MethodPoolTaskApply    = "pool_task_apply"
	MethodPoolTaskInspect  = "pool_task_inspect"
	MethodPoolTaskCancel   = "pool_task_cancel"
)

type PoolKind string

const (
	KindAdopt    PoolKind = "adopt"
	KindLock     PoolKind = "lock"
	KindAck      PoolKind = "ack"
	KindProgress PoolKind = "progress"
	KindComplete PoolKind = "complete"
	KindFail     PoolKind = "fail"
	KindEscalate PoolKind = "escalate"
	KindRelease  PoolKind = "release"
)

type PoolDisposition string

const (
	Absent    PoolDisposition = "absent"
	Applied   PoolDisposition = "applied"
	Refused   PoolDisposition = "refused"
	Cancelled PoolDisposition = "cancelled"
)

type ReleaseMode string

const (
	ReleasePreEntry ReleaseMode = "pre_entry"
	ReleaseTerminal ReleaseMode = "terminal"
)

type PoolRefusalCode string

const (
	RevisionChanged     PoolRefusalCode = "revision_changed"
	OwnershipConflict   PoolRefusalCode = "ownership_conflict"
	PredecessorUnproven PoolRefusalCode = "predecessor_unproven"
	PolicyRefused       PoolRefusalCode = "policy_refused"
	AuthorityExpired    PoolRefusalCode = "authority_expired"
)

type PoolScope struct {
	ProjectRoot       string `json:"project_root"`
	Provider          string `json:"provider"`
	ProviderNamespace string `json:"provider_namespace"`
	StoreID           string `json:"store_id"`
	AuthorityID       string `json:"authority_id"`
	AuthorityEpoch    int64  `json:"authority_epoch"`
}

type PoolGrantRef struct {
	Attempt          uint64 `json:"attempt"`
	Generation       int64  `json:"generation"`
	ExecutionID      string `json:"execution_id"`
	WorkerID         string `json:"worker_id"`
	SessionInstance  string `json:"session_instance"`
	GrantFingerprint string `json:"grant_fingerprint"`
}

type PoolOperationRef struct {
	Version              int                   `json:"version"`
	Scope                PoolScope             `json:"scope"`
	TaskRef              string                `json:"task_ref"`
	TaskRevision         string                `json:"task_revision"`
	OccurrenceKey        string                `json:"occurrence_key"`
	ProviderAdmissionKey string                `json:"provider_admission_key"`
	RowKey               string                `json:"row_key"`
	Run                  executor.RunAdmission `json:"run"`
	Grant                *PoolGrantRef         `json:"grant,omitempty"`
	OperationID          string                `json:"operation_id"`
	Slot                 string                `json:"slot"`
	Digest               string                `json:"digest"`
	Kind                 PoolKind              `json:"kind"`
}

type ReceiptRef struct {
	OperationID string `json:"operation_id"`
	Digest      string `json:"digest"`
}

type PoolLockRef struct {
	RowKey  string       `json:"row_key"`
	RunID   string       `json:"run_id"`
	Grant   PoolGrantRef `json:"grant"`
	Receipt ReceiptRef   `json:"receipt"`
}

type PoolCommand struct {
	Ref      PoolOperationRef           `json:"ref"`
	Adopt    *daemonproto.EnqueueParams `json:"adopt,omitempty"`
	Lock     *LockCommand               `json:"lock,omitempty"`
	Ack      *AckCommand                `json:"ack,omitempty"`
	Progress *ProgressCommand           `json:"progress,omitempty"`
	Complete *CompleteCommand           `json:"complete,omitempty"`
	Fail     *FailCommand               `json:"fail,omitempty"`
	Escalate *EscalateCommand           `json:"escalate,omitempty"`
	Release  *ReleaseCommand            `json:"release,omitempty"`
}

type LockCommand struct {
	Predecessor *PoolLockRef `json:"predecessor,omitempty"`
}

type AckCommand struct {
	Lock ReceiptRef `json:"lock"`
}

type ProgressCommand struct {
	Lock       ReceiptRef                     `json:"lock"`
	Percentage int                            `json:"percentage"`
	Message    string                         `json:"message"`
	Workflow   *WorkflowEntry                 `json:"workflow,omitempty"`
	Gate       *executor.GateEvaluationRecord `json:"gate,omitempty"`
}

type WorkflowEntry struct {
	From  string `json:"from"`
	State string `json:"state"`
}

type CompleteCommand struct {
	Lock   ReceiptRef             `json:"lock"`
	Result executor.RunResult     `json:"result"`
	Drain  executor.DrainEvidence `json:"drain"`
}

type FailCommand struct {
	Lock   ReceiptRef             `json:"lock"`
	Reason string                 `json:"reason"`
	Drain  executor.DrainEvidence `json:"drain"`
}

type EscalateCommand struct {
	Lock  ReceiptRef               `json:"lock"`
	Event executor.EscalationEvent `json:"event"`
	Drain executor.DrainEvidence   `json:"drain"`
}

type ReleaseCommand struct {
	Lock  ReceiptRef  `json:"lock"`
	Basis ReceiptRef  `json:"basis"`
	Mode  ReleaseMode `json:"mode"`
}

type PoolWitness struct {
	KeyID      string `json:"key_id"`
	CoreDigest string `json:"core_digest"`
	AdmitUntil string `json:"admit_until"`
	Signature  []byte `json:"signature"`
}

type PoolApplyRequest struct {
	Command PoolCommand `json:"command"`
	Witness PoolWitness `json:"witness"`
}

type PoolLookupRequest struct {
	Ref     PoolOperationRef `json:"ref"`
	Witness PoolWitness      `json:"witness"`
}

type PoolContractRequest struct {
	Version     int    `json:"version"`
	ProjectRoot string `json:"project_root"`
	TaskRef     string `json:"task_ref,omitempty"`
}

type PoolContractResult struct {
	Version int           `json:"version"`
	Scope   PoolScope     `json:"scope"`
	Task    *PoolTaskView `json:"task,omitempty"`
}

type PoolTaskView struct {
	Revision string       `json:"revision"`
	Lock     *PoolLockRef `json:"lock,omitempty"`
}

type PoolReceipt struct {
	Ref            PoolOperationRef `json:"ref"`
	Disposition    PoolDisposition  `json:"disposition"`
	ResultRevision string           `json:"result_revision,omitempty"`
	Refusal        *PoolRefusal     `json:"refusal,omitempty"`
	Result         *PoolResult      `json:"result,omitempty"`
}

type PoolResult struct {
	Adoption *daemonproto.EnqueueResult `json:"adoption,omitempty"`
	Lock     *PoolLockRef               `json:"lock,omitempty"`
	Ack      *AckResult                 `json:"ack,omitempty"`
	Progress *ProgressResult            `json:"progress,omitempty"`
	Terminal *TerminalResult            `json:"terminal,omitempty"`
	Release  *ReleaseResult             `json:"release,omitempty"`
}

type AckResult struct {
	ExecutionID string `json:"execution_id"`
}

type ProgressResult struct {
	Percentage int `json:"percentage"`
}

type TerminalResult struct {
	ResultRef *executor.WorkspaceResultRef `json:"result_ref,omitempty"`
	PauseID   string                       `json:"pause_id,omitempty"`
}

type ReleaseResult struct {
	Lock ReceiptRef  `json:"lock"`
	Mode ReleaseMode `json:"mode"`
}

type PoolRefusal struct {
	Code PoolRefusalCode `json:"code"`
}

var errInvalid = errors.New("invalid pool coordination message")

func validScope(s PoolScope) bool {
	return s.ProjectRoot != "" && s.Provider != "" && s.ProviderNamespace != "" &&
		s.StoreID != "" && s.AuthorityID != "" && s.AuthorityEpoch > 0
}

func (r PoolOperationRef) Receipt() ReceiptRef { return ReceiptRef{r.OperationID, r.Digest} }

func generationSlot(r PoolOperationRef) bool {
	switch r.Kind {
	case KindAdopt, KindLock, KindAck, KindRelease:
		return r.Slot == string(r.Kind)
	case KindProgress:
		return strings.HasPrefix(r.Slot, "progress/") && len(r.Slot) > len("progress/")
	case KindComplete, KindFail, KindEscalate:
		return r.Slot == "terminal"
	default:
		return false
	}
}

func (r PoolOperationRef) valid() bool {
	_, err := timefmt.Parse(r.TaskRevision)
	return r.Version == Version && validScope(r.Scope) && r.TaskRef != "" && err == nil &&
		r.OccurrenceKey != "" && r.ProviderAdmissionKey != "" && r.RowKey != "" &&
		r.Run.Validate() == nil && r.Run.Placement == "pool" && !r.Run.DispatchedAt.IsZero() &&
		r.Receipt().valid() && generationSlot(r) && ((r.Grant == nil && r.Kind == KindAdopt) ||
		(r.Grant != nil && r.Kind != KindAdopt && r.Grant.valid()))
}

func (g PoolGrantRef) valid() bool {
	return g.Attempt > 0 && g.Generation > 0 && g.ExecutionID != "" && g.WorkerID != "" &&
		g.SessionInstance != "" && daemonproto.ValidLifecycleDigest(g.GrantFingerprint)
}

func (r ReceiptRef) valid() bool {
	return r.OperationID != "" && daemonproto.ValidLifecycleDigest(r.Digest)
}

func (l PoolLockRef) valid() bool {
	return l.RowKey != "" && l.RunID != "" && l.Grant.valid() && l.Receipt.valid()
}

func validRelease(m ReleaseMode) bool { return m == ReleasePreEntry || m == ReleaseTerminal }

func checkArms(raw json.RawMessage, envelope []string, expected string, arms ...string) error {
	var obj map[string]json.RawMessage
	for _, key := range envelope {
		if err := json.Unmarshal(raw, &obj); err != nil {
			return errInvalid
		}
		raw = obj[key]
		obj = nil
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return errInvalid
	}
	for _, key := range arms {
		value, found := obj[key]
		if key == expected {
			if !found || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				return errInvalid
			}
		} else if found {
			return errInvalid
		}
	}
	return nil
}

func decode[T any](raw json.RawMessage) (T, error) {
	return daemonproto.DecodeLifecycle[T](raw, func(any) (bool, bool) { return true, true })
}

func DecodeApply(raw json.RawMessage) (req PoolApplyRequest, err error) {
	req, err = decode[PoolApplyRequest](raw)
	if err != nil {
		return req, err
	}
	c := req.Command
	if !c.Ref.valid() || !req.Witness.valid() ||
		checkArms(raw, []string{"command"}, string(c.Ref.Kind), "adopt", "lock", "ack", "progress", "complete", "fail", "escalate", "release") != nil ||
		!c.validArm() {
		return req, errInvalid
	}
	digest, err := CommandDigest(c)
	if err != nil || digest != c.Ref.Digest {
		return req, errInvalid
	}
	return req, nil
}

func (c PoolCommand) validArm() bool {
	switch c.Ref.Kind {
	case KindAdopt:
		raw, err := json.Marshal(c.Adopt)
		if err != nil {
			return false
		}
		p, err := daemonproto.DecodeGuardedEnqueueParams(raw)
		if err != nil {
			return false
		}
		f, err := daemonproto.DecodeEnqueueAdmissionFacts(p.Request)
		return err == nil && f.TaskID == c.Ref.TaskRef && f.AdmissionKey == c.Ref.ProviderAdmissionKey &&
			sameJSON(f.Run, c.Ref.Run) && p.ExpectedDedupNamespaceID == c.Ref.Scope.ProviderNamespace &&
			p.LifecycleBinding.RepoRoot == c.Ref.Scope.ProjectRoot && p.LifecycleBinding.AdmissionKey == c.Ref.OccurrenceKey
	case KindLock:
		return c.Lock.Predecessor == nil || c.Lock.Predecessor.valid()
	case KindAck:
		return c.Ack.Lock.valid()
	case KindProgress:
		return c.Progress.Lock.valid() && c.Progress.Percentage >= 0 && c.Progress.Percentage <= 100 &&
			(c.Progress.Workflow == nil || c.Progress.Gate == nil && c.Progress.Workflow.State != "") &&
			(c.Progress.Workflow == nil && c.Progress.Gate == nil || c.Progress.Percentage == 0 && c.Progress.Message == "")
	case KindComplete:
		return c.Complete.Lock.valid()
	case KindFail:
		return c.Fail.Lock.valid() && c.Fail.Reason != ""
	case KindEscalate:
		return c.Escalate.Lock.valid()
	case KindRelease:
		return c.Release.Lock.valid() && c.Release.Basis.valid() && validRelease(c.Release.Mode)
	default:
		return false
	}
}

func DecodeLookup(raw json.RawMessage) (req PoolLookupRequest, err error) {
	req, err = decode[PoolLookupRequest](raw)
	if err == nil && (!req.Ref.valid() || !req.Witness.valid()) {
		err = errInvalid
	}
	return
}

func DecodeContractRequest(raw json.RawMessage) (req PoolContractRequest, err error) {
	req, err = decode[PoolContractRequest](raw)
	if err == nil && (req.Version != Version || req.ProjectRoot == "") {
		err = errInvalid
	}
	return
}

func DecodeContractResult(raw json.RawMessage, req PoolContractRequest) (out PoolContractResult, err error) {
	out, err = decode[PoolContractResult](raw)
	if err != nil {
		return
	}
	if out.Version != Version || !validScope(out.Scope) || out.Scope.ProjectRoot != req.ProjectRoot ||
		(out.Task == nil) != (req.TaskRef == "") {
		return out, errInvalid
	}
	if out.Task != nil {
		if _, err = timefmt.Parse(out.Task.Revision); err != nil || out.Task.Lock != nil && !out.Task.Lock.valid() {
			return out, errInvalid
		}
	}
	return out, nil
}

func sameJSON(a, b any) bool {
	left, err := json.Marshal(a)
	right, otherErr := json.Marshal(b)
	return err == nil && otherErr == nil && bytes.Equal(left, right)
}

func DecodeReceipt(raw json.RawMessage, ref PoolOperationRef, method string) (receipt PoolReceipt, err error) {
	receipt, err = decode[PoolReceipt](raw)
	if err != nil {
		return
	}
	if !ref.valid() || !sameJSON(receipt.Ref, ref) {
		return receipt, errInvalid
	}
	arm := ""
	switch receipt.Disposition {
	case Absent:
		if method != MethodPoolTaskInspect {
			return receipt, errInvalid
		}
	case Cancelled:
	case Refused:
		arm = "refusal"
		if receipt.Refusal == nil {
			return receipt, errInvalid
		}
		switch receipt.Refusal.Code {
		case RevisionChanged, OwnershipConflict, PredecessorUnproven, PolicyRefused, AuthorityExpired:
		default:
			return receipt, errInvalid
		}
	case Applied:
		arm = "result"
		if _, err = timefmt.Parse(receipt.ResultRevision); err != nil || receipt.Result == nil ||
			!receipt.validResult(raw) {
			return receipt, errInvalid
		}
	default:
		return receipt, errInvalid
	}
	if receipt.Disposition != Applied && receipt.ResultRevision != "" ||
		checkArms(raw, nil, arm, "refusal", "result") != nil {
		return receipt, errInvalid
	}
	return receipt, nil
}

func (r PoolReceipt) validResult(raw json.RawMessage) bool {
	ref, result := r.Ref, r.Result
	arm := string(ref.Kind)
	switch ref.Kind {
	case KindAdopt:
		arm = "adoption"
		if result.Adoption == nil || result.Adoption.LifecycleReceipt == nil {
			return false
		}
	case KindLock:
		if result.Lock == nil || *result.Lock != (PoolLockRef{ref.RowKey, ref.Run.RunID, *ref.Grant, ref.Receipt()}) {
			return false
		}
	case KindAck:
		if result.Ack == nil || result.Ack.ExecutionID != ref.Grant.ExecutionID {
			return false
		}
	case KindProgress:
		if result.Progress == nil || result.Progress.Percentage < 0 || result.Progress.Percentage > 100 {
			return false
		}
	case KindComplete, KindFail, KindEscalate:
		arm = "terminal"
		if result.Terminal == nil || (result.Terminal.PauseID != "") != (ref.Kind == KindEscalate) {
			return false
		}
	case KindRelease:
		if result.Release == nil || !result.Release.Lock.valid() || !validRelease(result.Release.Mode) {
			return false
		}
	}
	return checkArms(raw, []string{"result"}, arm, "adoption", "lock", "ack", "progress", "terminal", "release") == nil
}

func CommandDigest(command PoolCommand) (string, error) {
	command.Ref.Digest = ""
	raw, err := json.Marshal(command)
	if err != nil {
		return "", err
	}
	return daemonproto.DispatchRequestDigest(raw)
}

func (w PoolWitness) valid() bool {
	deadline, err := timefmt.Parse(w.AdmitUntil)
	return w.KeyID != "" && daemonproto.ValidLifecycleDigest(w.CoreDigest) &&
		err == nil && !deadline.IsZero() && len(w.Signature) == ed25519.SignatureSize
}

func witnessMessage(method string, ref PoolOperationRef, w PoolWitness) ([]byte, error) {
	switch method {
	case MethodPoolTaskApply, MethodPoolTaskInspect, MethodPoolTaskCancel:
	default:
		return nil, errInvalid
	}
	return json.Marshal([]any{"weft/pool-coordination/v1", method, ref, w.KeyID, w.CoreDigest, w.AdmitUntil})
}

func Sign(private ed25519.PrivateKey, keyID, method string, ref PoolOperationRef, coreDigest, admitUntil string) (PoolWitness, error) {
	w := PoolWitness{KeyID: keyID, CoreDigest: coreDigest, AdmitUntil: admitUntil}
	msg, err := witnessMessage(method, ref, w)
	if err != nil || len(private) != ed25519.PrivateKeySize || !ref.valid() {
		return PoolWitness{}, errInvalid
	}
	w.Signature = ed25519.Sign(private, msg)
	if !w.valid() {
		return PoolWitness{}, errInvalid
	}
	return w, nil
}

func Verify(public ed25519.PublicKey, keyID, method string, scope PoolScope, ref PoolOperationRef, w PoolWitness) error {
	msg, err := witnessMessage(method, ref, w)
	if err != nil || !ref.valid() || !w.valid() || w.KeyID != keyID || ref.Scope != scope ||
		len(public) != ed25519.PublicKeySize || !ed25519.Verify(public, msg, w.Signature) {
		return errInvalid
	}
	return nil
}
