// Package taskcoord adapts opaque provider policy receipts to host-owned admission.
package taskcoord

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/runstate"
)

type scopeLookupError struct{ error }

func (e *scopeLookupError) Unwrap() error   { return e.error }
func (*scopeLookupError) AdhocScopeLookup() {}

// completionRefusal is a provider-confirmed Complete refusal: the provider
// recorded the refusal, and the host journaled it without completing the run.
// Its text is the provider's refusal unchanged, as for every other refused
// effect.
type completionRefusal struct{ reason string }

func (e *completionRefusal) Error() string                         { return e.reason }
func (*completionRefusal) TerminalReportUnsubmitted() bool         { return true }
func (e *completionRefusal) TerminalReportRejectionReason() string { return e.reason }

type Call func(context.Context, string, json.RawMessage) (json.RawMessage, error)
type Adapter struct {
	CrashEvidence    func(context.Context) *daemonproto.StageCrash
	Implementation   atomic.Pointer[daemonproto.ClaimAssessment]
	GateAudit        daemonproto.GateAuditProfile
	Authority        *adhoclease.Store
	Grant            adhoclease.Grant
	Binding          adhoclease.TaskBinding
	Scope            daemonproto.AdhocEffectScope
	Bootstrap        daemonproto.AdhocIssuerBootstrap
	Call             Call
	SettlementBudget time.Duration
	deferredHold     atomic.Pointer[TaskBindingRecoveryError]
}

func (a *Adapter) Request(kind string, command any) (daemonproto.AdhocEffectParams, error) {
	raw, err := json.Marshal(command)
	if err != nil {
		return daemonproto.AdhocEffectParams{}, err
	}
	return daemonproto.AdhocEffectParams{Operation: daemonproto.AdhocEffectOperation{Version: 2, Scope: a.Scope, AdhocEffectBinding: daemonproto.AdhocEffectBinding{AdhocReceiptBinding: daemonproto.AdhocReceiptBinding{AdhocCorrelation: daemonproto.AdhocCorrelation{OperationID: uuid.NewString(), Kind: kind}}}, Command: raw}}, nil
}
func Operation(p daemonproto.AdhocEffectParams) adhoclease.Operation {
	op, _ := adhoclease.EffectJournalOperation(p)
	return op
}
func method(kind string) string {
	switch kind {
	case "reserve":
		return daemonproto.MethodTaskAdhocReserve
	case "release":
		return daemonproto.MethodTaskAdhocRelease
	default:
		return daemonproto.MethodTaskAdhocApply
	}
}

// CheckScope verifies the provider can resolve this task's ad hoc scope before
// the host records a binding. The coordinator still resolves its own scope when
// it issues effects; this preflight only prevents a refused scope from leaving
// a binding that never reached issuance.
func CheckScope(ctx context.Context, grant adhoclease.Grant, owner, storeID string, call Call) error {
	_, err := resolveTaskScope(ctx, grant.SourceRoot, grant.TaskRef, owner, storeID, call)
	return err
}

func resolveTaskScope(ctx context.Context, sourceRoot, taskRef, owner, storeID string, call Call) (daemonproto.AdhocEffectScope, error) {
	raw, err := call(ctx, daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
	if err != nil {
		return daemonproto.AdhocEffectScope{}, err
	}
	contract, err := daemonproto.DecodeAdhocContractResult(raw)
	if err != nil {
		return daemonproto.AdhocEffectScope{}, err
	}
	if contract.Audience != owner || contract.StoreID != storeID || contract.SourceRoot != sourceRoot {
		return daemonproto.AdhocEffectScope{}, daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	request := daemonproto.AdhocScopeParams{Version: 2, TaskRef: taskRef, ExpectedScope: contract.AdhocAttachmentScope}
	params, err := json.Marshal(request)
	if err != nil {
		return daemonproto.AdhocEffectScope{}, err
	}
	raw, err = call(ctx, daemonproto.MethodTaskAdhocScope, params)
	if err != nil {
		return daemonproto.AdhocEffectScope{}, &scopeLookupError{err}
	}
	result, err := daemonproto.DecodeAdhocScopeResult(raw, request)
	if err != nil {
		return daemonproto.AdhocEffectScope{}, err
	}
	return result.AdhocEffectScope, nil
}

func (a *Adapter) ensureScope(ctx context.Context) error {
	if a.Scope.TaskLifetime != "" {
		return nil
	}
	scope, err := resolveTaskScope(ctx, a.Grant.SourceRoot, a.Grant.TaskRef, a.Binding.PluginOwner, a.Binding.StoreID, a.Call)
	if err != nil {
		return err
	}
	a.Scope = scope
	return nil
}

// Execute issues durably before transport. Uncertain requests are recovered by
// their original journaled reference, never by reminting a retry capability.
func (a *Adapter) Execute(ctx context.Context, p daemonproto.AdhocEffectParams) (daemonproto.AdhocEffectReceipt, error) {
	if failure := a.deferredHold.Load(); failure != nil {
		return daemonproto.AdhocEffectReceipt{}, failure
	}
	if p.Reference.Signature != "" {
		return daemonproto.AdhocEffectReceipt{}, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
	}
	if err := a.ensureScope(ctx); err != nil {
		return daemonproto.AdhocEffectReceipt{}, err
	}
	issued, err := a.Authority.IssueTaskEffect(ctx, a.Grant, a.Binding, adhoclease.TaskEffectRequest{Scope: a.Scope, VerificationKeys: a.Bootstrap.Keys, OperationID: p.Operation.OperationID, Kind: p.Operation.Kind, Command: p.Operation.Command, ReadStage: func(ctx context.Context, q *sql.Conn, r executor.ArtifactRequest) (executor.RunState, error) {
		return runstate.ReadStageBindingIn(ctx, q, r.Binding)
	}})
	if err != nil {
		return daemonproto.AdhocEffectReceipt{}, err
	}
	raw, err := json.Marshal(issued)
	if err != nil {
		return daemonproto.AdhocEffectReceipt{}, err
	}
	if _, scheduled := executor.TerminalPreparationDeadline(ctx); scheduled {
		if err := ctx.Err(); err != nil {
			return daemonproto.AdhocEffectReceipt{}, a.retainAfterTransportFailure(ctx, issued, err, nil)
		}
		if d, ok := ctx.Deadline(); ok && !time.Now().Before(d) {
			return daemonproto.AdhocEffectReceipt{}, a.retainAfterTransportFailure(ctx, issued, context.DeadlineExceeded, nil)
		}
	}
	start := time.Now()
	response, err := a.Call(ctx, method(issued.Operation.Kind), raw)
	executor.RecordTerminalTransport(ctx, time.Since(start))
	if err != nil {
		publicError, _ := err.(*transport.ProtocolError)
		// Expiry is a first-use refusal. Dispatch can settle the issued
		// reference through its ordinary inspect-or-cancel cleanup.
		if issued.Operation.Kind == "reserve" && publicError != nil &&
			publicError.Code == transport.ProtocolCodeConflict && publicError.ErrorKind() == "adhoc_reference_expired" {
			return daemonproto.AdhocEffectReceipt{}, publicError
		}
		return daemonproto.AdhocEffectReceipt{}, a.retainAfterTransportFailure(ctx, issued, err, publicError)
	}
	receipt, err := a.acknowledge(ctx, issued, response)
	if issued.Operation.Kind == "artifact" && receipt.Phase == "refused" && receipt.Event != nil {
		// A decoded question can accompany a failed journal write. Hold the
		// issued reference until settled and never act on inspection alone.
		if err != nil {
			return daemonproto.AdhocEffectReceipt{}, a.retainAfterTransportFailure(ctx, issued, err, nil)
		}
		e := receipt.Event
		return receipt, &executor.ArtifactReviewRequest{Question: e.Question, Options: slices.Clone(e.Options), SessionID: e.Metadata["review_session_id"]}
	}
	if err == nil && receipt.Phase == "refused" {
		err = errors.New(receipt.Refusal)
		if issued.Operation.Kind == "complete" {
			err = &completionRefusal{reason: receipt.Refusal}
		} else if issued.Operation.Kind == "artifact" && receipt.ArtifactReason == "ARTIFACT_VERDICT_INVALID" {
			// A decoded receipt can also accompany a failed journal write.
			// Only a confirmed refusal may request another engine visit.
			err = &executor.ArtifactVerdictRefusal{
				Message: receipt.Refusal,
				Rewrite: receipt.RefusalKind == daemonproto.RefusalKindArtifactOutputRewrite,
			}
		} else if receipt.RefusalKind != "" {
			err = daemonproto.ErrorWithKind(daemonproto.CodeInvalidParams, receipt.Refusal, receipt.RefusalKind)
		}
		if issued.Operation.Kind == "state" || issued.Operation.Kind == "progress" {
			err = &executor.ProgressReportError{Outcome: executor.ProgressReportRefused, Err: err}
		}
	}
	if err != nil && receipt.Version == 0 {
		return receipt, a.retainAfterTransportFailure(ctx, issued, err, nil)
	}
	return receipt, err
}
func (a *Adapter) acknowledge(ctx context.Context, p daemonproto.AdhocEffectParams, raw json.RawMessage) (daemonproto.AdhocEffectReceipt, error) {
	result, err := daemonproto.DecodeAdhocEffectResult(raw, p)
	if err != nil {
		return daemonproto.AdhocEffectReceipt{}, err
	}
	if err = a.Authority.ResolveTaskEffect(ctx, a.Grant, p, raw); err != nil {
		return result.Receipt, err
	}
	return result.Receipt, nil
}
func (a *Adapter) retained(ctx context.Context, p daemonproto.AdhocEffectParams) (daemonproto.AdhocEffectParams, error) {
	original, err := a.Authority.ReadIssuedTaskEffect(ctx, a.Grant, p.Operation.OperationID)
	if err != nil {
		return original, err
	}
	if original.Operation.Kind != p.Operation.Kind {
		return original, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
	}
	left, e1 := daemonproto.DispatchRequestDigest(original.Operation.Command)
	right, e2 := daemonproto.DispatchRequestDigest(p.Operation.Command)
	if e1 != nil || e2 != nil || left != right {
		return original, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
	}
	if p.Reference.Signature != "" {
		left, e1 = daemonproto.AdhocOperationDigest(p.Operation)
		right, e2 = daemonproto.AdhocOperationDigest(original.Operation)
		if e1 != nil || e2 != nil || left != right || p.Reference.Signature != original.Reference.Signature {
			return original, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
		}
	}
	return original, nil
}

// Inspect resolves a recorded outcome, including a policy refusal. Only Execute
// translates a refused outcome into an effect-caller error.
func (a *Adapter) Inspect(ctx context.Context, p daemonproto.AdhocEffectParams) (daemonproto.AdhocEffectReceipt, error) {
	original, err := a.retained(ctx, p)
	if err != nil {
		return daemonproto.AdhocEffectReceipt{}, err
	}
	raw, err := json.Marshal(original)
	if err != nil {
		return daemonproto.AdhocEffectReceipt{}, err
	}
	response, err := a.Call(ctx, daemonproto.MethodTaskAdhocInspect, raw)
	if err != nil {
		return daemonproto.AdhocEffectReceipt{}, err
	}
	return a.acknowledge(ctx, original, response)
}
func (a *Adapter) Cancel(ctx context.Context, p daemonproto.AdhocEffectParams) error {
	original, err := a.retained(ctx, p)
	if err != nil {
		return err
	}
	control, err := a.Authority.CancelTaskEffect(ctx, a.Grant, original)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(control)
	if err != nil {
		return err
	}
	response, err := a.Call(ctx, daemonproto.MethodTaskAdhocCancel, raw)
	if err != nil {
		return a.retainAfterTransportFailure(ctx, original, err, nil)
	}
	return a.Authority.ResolveTaskCancellation(ctx, a.Grant, original, control, response)
}

// ResolveOutstanding uses a transactionally winning receipt or cancellation,
// never a negative read, before dispatch asks the authority to hard-retire.
func (a *Adapter) ResolveOutstanding(ctx context.Context) error {
	// Dispatch has requested revocation. Finish any preservation delayed by
	// a terminal deadline before resolving the already issued references.
	if failure := a.deferredHold.Load(); failure != nil {
		if err := a.Authority.HoldTaskBinding(ctx, a.Grant, a.Binding, failure.Err.Error()); err != nil {
			return errors.Join(failure, sanitizeDiagnostic(err))
		}
	}
	pending, err := a.Authority.UnresolvedTaskEffects(ctx, a.Grant)
	if err != nil {
		return err
	}
	for _, p := range pending {
		if _, e := a.Inspect(ctx, p); e == nil {
			continue
		}
		if e := a.Cancel(ctx, p); e != nil {
			return &TaskBindingRecoveryError{BindingID: a.Binding.ID, OperationID: p.Operation.OperationID, Owner: a.Binding.PluginOwner, Err: sanitizeDiagnostic(e)}
		}
	}
	return nil
}
func (a *Adapter) JournalOperation(ctx context.Context, id string) (adhoclease.Operation, error) {
	p, err := a.Authority.ReadIssuedTaskEffect(ctx, a.Grant, id)
	if err != nil {
		return adhoclease.Operation{}, err
	}
	return adhoclease.EffectJournalOperation(p)
}
func (a *Adapter) Activate(ctx context.Context) error {
	if err := a.Authority.ActivateTaskBinding(ctx, a.Grant, a.Binding); err != nil {
		return err
	}
	p, err := a.Request("activate", struct{}{})
	if err != nil {
		return err
	}
	_, err = a.Execute(ctx, p)
	return err
}

// Deferred unlock records close intent only; it cannot call physical release.
func (a *Adapter) UnlockTask(ctx context.Context, ref, actor string) error {
	if ref != a.Grant.TaskRef || actor != a.Binding.ActorID {
		return adhoclease.ErrConflict
	}
	return a.Authority.CloseTaskIntent(ctx, a.Grant, a.Binding)
}
func (a *Adapter) LockTask(ctx context.Context, ref, actor string) error {
	if ref != a.Grant.TaskRef || actor != a.Binding.ActorID {
		return adhoclease.ErrConflict
	}
	// Reservation and activation already acquired the one policy lock.
	return a.Authority.CheckActiveTaskBinding(ctx, a.Grant, a.Binding)
}
