package landqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"time"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

const (
	// DrainWait bounds recovery of an uncertain verifier after cancellation or a lost reply.
	DrainWait   = 15 * time.Second
	releaseWait = 45 * time.Second
)

type Git interface {
	ReadTarget(context.Context, wire.GitLandReadTargetRequest) (wire.GitLandReadTargetResponse, error)
	Prepare(context.Context, wire.GitLandPrepareRequest) (wire.GitLandPrepareResponse, error)
	Apply(context.Context, wire.GitLandApplyRequest) (wire.GitLandApplyResponse, error)
	Release(context.Context, wire.GitLandReleaseRequest) (wire.GitLandReleaseResponse, error)
}

type Verifier interface {
	Verify(context.Context, wire.GitLandPrepareResponse) (Verification, *Failure)
	Drained(context.Context, wire.GitLandPrepareResponse) bool
}

type Verification struct {
	Passed  bool   `json:"passed"`
	Drained bool   `json:"drained"`
	Digest  string `json:"policy_digest,omitempty"`
}

type Identity struct {
	Git          string `json:"git"`
	Verification string `json:"verification"`
	Storage      string `json:"storage,omitempty"`
}

type Admission struct {
	Acceptance            *wire.LandAcceptance `json:"acceptance,omitempty"`
	Source                wire.GitLandSource   `json:"source"`
	Reference             string               `json:"reference,omitempty"`
	Subject               string               `json:"subject,omitempty"`
	PolicyReference       string               `json:"policy_reference,omitempty"`
	ReviewReference       string               `json:"review_reference,omitempty"`
	VerificationTargetOID string               `json:"verification_target_oid,omitempty"`
	// OwnerInput is opaque, provider-owned metadata copied from the manifest
	// item. The host neither decodes nor interprets it.
	OwnerInput json.RawMessage `json:"owner_input,omitempty"`
}

type Settlement struct {
	Disposition string `json:"disposition"`
	Reason      Reason `json:"reason,omitempty"`
	Reference   string `json:"reference,omitempty"`
	// Task names the provider-owned task the settlement applied to or flagged.
	Task string `json:"task,omitempty"`
}

type Ports struct {
	Admit         func(context.Context, Item) (Admission, *Failure)
	AdmitAtTarget func(context.Context, Item, string) (Admission, *Failure)
	CheckHold     func(context.Context, wire.GitLandScope) *Failure
	Settle        func(context.Context, Item, Admission, Entry) (Settlement, *Failure)
}

type Coordinator struct {
	Git      Git
	Verifier Verifier
	Identity Identity
	Validate func() error
	Ports    Ports
}

func (c Coordinator) Run(ctx context.Context, dir *os.Root, j *Journal) Report {
	r := Report{QueueID: j.ID, Items: make([]ItemResult, len(j.Items)), GitProvider: j.Manifest.GitProvider, VerificationProvider: j.Manifest.VerificationProvider}
	for i, item := range j.Manifest.Items {
		r.Items[i] = itemResult(item, j.Items[i])
	}
	if len(j.Items) == 0 {
		r.Finish(Empty, fail(Empty, EmptyQueue, "", "supply at least one result"))
		return r
	}
	if outcome, f := j.bindProviders(c.Identity); outcome != "" {
		r.Finish(outcome, f)
		return r
	}
	if index, f := c.admit(ctx, j); f != nil {
		r.block(index, f, nil, j)
		return r
	}
	if err := j.Save(dir); err != nil {
		r.Finish(Stopped, journalFailure(err))
		return r
	}
	outcome := AllLanded
	for i := range j.Items {
		f, cleanup := c.runItem(ctx, dir, j, j.Manifest.Items[i], &j.Items[i])
		r.Items[i] = itemResult(j.Manifest.Items[i], j.Items[i])
		if f != nil || cleanup != nil {
			r.block(i, f, cleanup, j)
			return r
		}
		if s := j.Items[i].Settlement; s != nil && s.Disposition == "flagged" {
			outcome = Flagged
		}
	}
	r.Finish(outcome, nil)
	return r
}

func (c Coordinator) admit(ctx context.Context, j *Journal) (int, *Failure) {
	type delivery struct{ repository, base, head string }
	seen := make(map[delivery]bool, len(j.Items))
	for i, item := range j.Manifest.Items {
		e := &j.Items[i]
		if c.Ports.Admit == nil {
			return i, refusal(ProviderUnavailable, item, "no admission policy is configured", "configure the admission owner and resume the queue")
		}
		if j.ReviewIngress != "" && c.Ports.AdmitAtTarget == nil {
			return i, fail(Refused, ProviderUnavailable, "review stop cannot be revalidated", "restore the admission provider")
		}
		if e.Admission.Source == (wire.GitLandSource{}) {
			admission, f := c.Ports.Admit(ctx, item)
			if f != nil {
				return i, f
			}
			e.Admission = admission
		}
		if (j.ReviewIngress != "") != (e.Admission.Acceptance != nil) {
			return i, refusal(MissingReviewVerdict, item, "missing or unexpected review-stop acceptance", "check the journal and approval")
		}
		s := e.Admission.Source
		k := delivery{s.Repository, s.BaseOID, s.HeadOID}
		if validateSource(j.Manifest.Scope, s) != nil || seen[k] {
			return i, fail(Refused, Invalid, "invalid or duplicate admitted delivery", "submit a distinct and complete source tuple")
		}
		seen[k] = true
	}
	return 0, nil
}

func (r *Report) block(i int, f, cleanup *Failure, j *Journal) {
	item := itemResult(j.Manifest.Items[i], j.Items[i])
	item.Failure, item.Cleanup = f, cleanup
	blocker := f
	if cleanup != nil {
		blocker = cleanup
	}
	item.Reason = blocker.Reason
	if !j.Items[i].Confirmed {
		item.State = string(blocker.Outcome)
	}
	r.Items[i] = item
	r.BlockingItem = item.Key
	r.Finish(blocker.Outcome, blocker)
}

func itemResult(item Item, e Entry) ItemResult {
	r := ItemResult{Acceptance: e.Admission.Acceptance, Key: item.Key, State: "unattempted", Settlement: e.Settlement, Released: e.Released}
	if e.Confirmed {
		r.State = "landed"
	}
	if e.Verification != nil && e.Verification.Passed && e.Prepare != nil {
		r.VerifiedTree = e.Prepare.CandidateTreeOID
	}
	if e.Receipt != nil {
		r.AppliedCommit = e.Receipt.AppliedCommitOID
	}
	if e.Readback != nil {
		r.ObservedTree = e.Readback.TreeOID
	}
	return r
}

func (c Coordinator) runItem(ctx context.Context, dir *os.Root, j *Journal, item Item, e *Entry) (blocker, cleanup *Failure) {
	if e.Operation != "" && !e.Released {
		if f := c.release(ctx, dir, j, e); f != nil {
			return nil, f
		}
	}
	if e.Mismatch {
		return fail(Stopped, TreeMismatch, "the recorded write failed tree confirmation", "reconcile the recorded integration before landing more items"), nil
	}
	if e.Write != nil {
		if !e.Confirmed {
			if f := c.confirm(ctx, dir, j, e); f != nil {
				return f, nil
			}
		}
		return c.settle(ctx, dir, j, item, e), nil
	}
	if f := c.admitEffect(ctx, j.Manifest.Scope); f != nil {
		return f, nil
	}
	scope := j.Manifest.Scope
	target, err := c.Git.ReadTarget(ctx, wire.GitLandReadTargetRequest{Scope: scope})
	if err != nil {
		return gitFailure(ctx, err, Reason(wire.GitLandFailed)), nil
	}
	// The target can change after preflight, including through a preceding item.
	// A saved admission without a pin also needs a fresh check before a new write.
	if c.Ports.AdmitAtTarget != nil && (j.ReviewIngress != "" || e.Admission.VerificationTargetOID != target.CommitOID) {
		admission, failure := c.Ports.AdmitAtTarget(ctx, item, target.CommitOID)
		if failure != nil {
			return failure, nil
		}
		if !sameReviewStop(j, e.Admission, admission) || admission.Source != e.Admission.Source || admission.VerificationTargetOID != target.CommitOID {
			return refusal(MissingEngineEvidence, item, "verification recheck did not bind the same delivery to the observed target",
				"resubmit the settled delivery and its verification receipt"), nil
		}
		e.Admission = admission
	}
	id, err := NewID()
	if err != nil {
		return journalFailure(err), nil
	}
	*e = Entry{Admission: e.Admission, Operation: id}
	if err = j.Save(dir); err != nil {
		return journalFailure(err), nil
	}
	defer func() { cleanup = c.release(ctx, dir, j, e) }()
	prep, err := c.Git.Prepare(ctx, wire.GitLandPrepareRequest{
		Scope: scope, Source: e.Admission.Source, OperationID: id, ExpectedTargetOID: target.CommitOID,
	})
	if err != nil {
		return gitFailure(ctx, err, Reason(wire.GitLandFailed)), nil
	}
	e.Prepare = &prep
	if prep.CandidateTreeOID == target.TreeOID {
		return fail(Refused, Reason(wire.GitLandEmptyRebase), "", "submit a result with changes to the target tree"), nil
	}
	if c.Verifier == nil || prep.VerificationRoot == "" {
		return fail(Stopped, VerificationUnavailable, "no verification route for prepared candidate", "configure the verification provider"), nil
	}
	e.Verifying = true
	if err = j.Save(dir); err != nil {
		e.Verifying = false
		return journalFailure(err), nil
	}
	verification, f := c.Verifier.Verify(ctx, prep)
	e.Verification = &verification
	e.Verifying = !verification.Drained
	if err = j.Save(dir); err != nil {
		return journalFailure(err), nil
	}
	if f != nil {
		return f, nil
	}
	if e.Verifying || !verification.Passed || verification.Digest == "" {
		return fail(Stopped, VerificationUnavailable, "verification did not return a drained green verdict", "inspect verifier evidence"), nil
	}
	if j.ReviewIngress != "" {
		current, failure := c.Ports.AdmitAtTarget(ctx, item, target.CommitOID)
		if failure != nil {
			return failure, nil
		}
		if !reflect.DeepEqual(current, e.Admission) {
			return refusal(MissingReviewVerdict, item, "review stop changed during verification", "inspect the pinned acceptance"), nil
		}
	}
	if f = c.apply(ctx, dir, j, e, prep); f != nil {
		return f, nil
	}
	if f = c.confirm(ctx, dir, j, e); f != nil {
		return f, nil
	}
	return c.settle(ctx, dir, j, item, e), nil
}

// apply holds the target effect lock from the final hold check through the
// durable write outcome. Preparation, verification and read-back run outside it.
func (c Coordinator) apply(ctx context.Context, dir *os.Root, j *Journal, e *Entry, prep wire.GitLandPrepareResponse) *Failure {
	unlock, err := lockTargetEffect(ctx, dir, j.Manifest.Scope)
	if err != nil {
		if ctx.Err() != nil {
			return fail(Stopped, Interrupted, "", "resume the journal when ready")
		}
		return journalFailure(fmt.Errorf("lock target effect: %w", err))
	}
	defer unlock()
	if f := c.admitEffect(ctx, j.Manifest.Scope); f != nil {
		return f
	}
	request := wire.GitLandApplyRequest{GitLandPrepareRequest: prep.GitLandPrepareRequest,
		CandidateOID: prep.CandidateOID, VerifiedTreeOID: prep.CandidateTreeOID, WorkspaceHandle: prep.WorkspaceHandle}
	e.Write = &request
	if err := j.Save(dir); err != nil {
		e.Write = nil
		return journalFailure(err)
	}
	receipt, err := c.Git.Apply(ctx, request)
	if err != nil {
		f := gitFailure(ctx, err, Reason(wire.GitLandWriteUnconfirmed))
		if f.Reason != Reason(wire.GitLandWriteUnconfirmed) {
			e.Write = nil
			if saveErr := j.Save(dir); saveErr != nil {
				return journalFailure(saveErr)
			}
		}
		return f
	}
	e.Receipt = &receipt
	if err = j.Save(dir); err != nil {
		return journalFailure(err)
	}
	return nil
}

func (c Coordinator) confirm(ctx context.Context, dir *os.Root, j *Journal, e *Entry) *Failure {
	read, err := c.Git.ReadTarget(ctx, wire.GitLandReadTargetRequest{Scope: j.Manifest.Scope, OperationID: e.Operation})
	if e.Receipt == nil {
		if err != nil || read.OperationReceipt == nil || read.OperationReceipt.OldTargetOID != e.Write.ExpectedTargetOID {
			return fail(Stopped, Reason(wire.GitLandWriteUnconfirmed), "no matching provider receipt", "reconcile the recorded apply intent with the original provider")
		}
		e.Receipt = read.OperationReceipt
		if err = j.Save(dir); err != nil {
			return journalFailure(err)
		}
	}
	if err == nil {
		e.Readback = &read
	}
	if err != nil || read.CommitOID != e.Receipt.AppliedCommitOID ||
		read.OperationReceipt != nil && *read.OperationReceipt != *e.Receipt {
		if saveErr := j.Save(dir); saveErr != nil {
			return journalFailure(saveErr)
		}
		return fail(Stopped, ReadbackUnconfirmed, "the live target did not confirm the acknowledged write", "inspect the target and provider receipt")
	}
	if read.TreeOID != e.Write.VerifiedTreeOID {
		e.Mismatch = true
		if err = j.Save(dir); err != nil {
			return journalFailure(err)
		}
		return fail(Stopped, TreeMismatch, "target tree differs from the verified tree", "reconcile the recorded integration before landing more items")
	}
	e.Confirmed = true
	if err = j.Save(dir); err != nil {
		return journalFailure(err)
	}
	return nil
}

func (c Coordinator) settle(ctx context.Context, dir *os.Root, j *Journal, item Item, e *Entry) *Failure {
	if e.Settlement != nil {
		return nil
	}
	settlement := Settlement{Disposition: "skipped", Reason: "no-task-named"}
	if c.Ports.Settle != nil {
		portResult, f := c.Ports.Settle(ctx, item, e.Admission, *e)
		if f != nil {
			return f
		}
		settlement = portResult
	} else if e.Admission.Subject != "" || len(e.Admission.OwnerInput) > 0 {
		return fail(Stopped, ProviderUnavailable, "a settlement policy adapter is required", "resume with the recorded policy owner")
	}
	e.Settlement = &settlement
	if err := j.Save(dir); err != nil {
		return journalFailure(err)
	}
	return nil
}

func (c Coordinator) release(parent context.Context, dir *os.Root, j *Journal, e *Entry) *Failure {
	const reason = Reason(wire.GitLandCleanupUnconfirmed)
	if e.Verifying {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), DrainWait)
		drained := e.Prepare != nil && c.Verifier != nil && c.Verifier.Drained(ctx, *e.Prepare)
		cancel()
		if !drained {
			return fail(Stopped, reason, "verifier drain is unconfirmed", "resume after the verifier's processes have drained")
		}
		e.Verifying = false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), releaseWait)
	defer cancel()
	request := wire.GitLandReleaseRequest{Scope: j.Manifest.Scope, OperationID: e.Operation}
	if e.Prepare != nil {
		request.WorkspaceHandle = e.Prepare.WorkspaceHandle
	}
	if _, err := c.Git.Release(ctx, request); err != nil {
		return gitFailure(ctx, err, reason)
	}
	e.Released = true
	if err := j.Save(dir); err != nil {
		return journalFailure(err)
	}
	return nil
}

func (c Coordinator) admitEffect(ctx context.Context, scope wire.GitLandScope) *Failure {
	if ctx.Err() != nil {
		return fail(Stopped, Interrupted, "", "resume the journal when ready")
	}
	if c.Validate != nil {
		if err := c.Validate(); err != nil {
			return fail(Refused, ProviderUnavailable, err.Error(), "restart and resume with the recorded providers")
		}
	}
	if c.Ports.CheckHold != nil {
		return c.Ports.CheckHold(ctx, scope)
	}
	return nil
}

func journalFailure(err error) *Failure {
	return fail(Stopped, JournalUnavailable, err.Error(), "inspect the journal and its runtime directory")
}

func gitFailure(ctx context.Context, err error, fallback Reason) *Failure {
	f := fail(Stopped, fallback, "", "inspect the provider and resume the journal")
	var pe *transport.ProtocolError
	if errors.As(err, &pe) {
		f.ProviderCode, f.ProviderReason = pe.Code, pe.ErrorKind()
		f.Detail = pe.Message
		if reason, known := wire.GitLandErrorReason(pe); known && fallback != Reason(wire.GitLandCleanupUnconfirmed) {
			f.Reason = Reason(reason)
			switch reason {
			case wire.GitLandSourceUnavailable, wire.GitLandSourceMoved, wire.GitLandTargetUnavailable, wire.GitLandTargetMoved,
				wire.GitLandUnsupportedHistory, wire.GitLandRebaseConflict, wire.GitLandAlreadyOnTarget, wire.GitLandEmptyRebase, wire.GitLandCandidateChanged:
				f.Outcome = Refused
			}
		}
	} else if ctx.Err() != nil && fallback == Reason(wire.GitLandFailed) {
		f.Reason = Interrupted
	}
	return f
}

// A changed target requires a new source policy check, never a new approval.
func sameReviewStop(j *Journal, previous, current Admission) bool {
	if j.ReviewIngress == "" {
		return previous.Acceptance == nil && current.Acceptance == nil
	}
	previous.VerificationTargetOID = current.VerificationTargetOID
	return current.Acceptance != nil && reflect.DeepEqual(previous, current)
}
