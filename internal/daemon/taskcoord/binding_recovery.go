package taskcoord

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

// SettleBinding coordinates the signed operations admitted by a single host
// audit. Opening the provider is deferred until its evidence is needed.
func SettleBinding(ctx context.Context, recovery *adhoclease.BindingRecovery, open func(context.Context, *adhoclease.BindingRecovery) (Call, func() error, error)) (_ adhoclease.BindingRecoveryResult, err error) {
	var zero adhoclease.BindingRecoveryResult
	scope, issued, err := recovery.ReserveScope(ctx)
	if err != nil {
		return zero, err
	}
	if !issued {
		if err := recovery.AbandonUnissued(ctx); err != nil {
			return zero, err
		}
		return recovery.Finish(ctx)
	}
	absent, err := recovery.GuardAbsent(ctx)
	if err != nil {
		return zero, err
	}
	if !absent {
		call, closeProvider, openErr := open(ctx, recovery)
		if openErr != nil {
			return zero, errors.Join(adhoclease.ErrBindingRemoteUnproven, sanitizeDiagnostic(openErr))
		}
		defer func() { err = errors.Join(err, sanitizeDiagnostic(closeProvider())) }()
		if err := settleProviderBinding(ctx, recovery, scope, call); err != nil {
			return zero, err
		}
	}
	if err := recovery.Fence(ctx); err != nil {
		return zero, err
	}
	return recovery.Finish(ctx)
}

func settleProviderBinding(ctx context.Context, recovery *adhoclease.BindingRecovery, scope daemonproto.AdhocEffectScope, call Call) error {
	if err := verifyRecoveryScope(ctx, scope, call, recovery.Audited()); err != nil {
		if errors.Is(err, ErrAuditedReleaseUnsupported) {
			return err
		}
		return errors.Join(adhoclease.ErrBindingRemoteUnproven, sanitizeDiagnostic(err))
	}
	pending, err := recovery.Pending(ctx)
	if err != nil {
		return err
	}
	for _, request := range pending {
		if recovery.Audited() && request.Operation.Kind != daemonproto.AdhocAuditedRelease || request.Operation.Scope != scope {
			return adhoclease.ErrBindingRecoveryConflict
		}
		if err := settleOriginalReference(ctx, recovery, call, request); err != nil {
			return err
		}
	}
	absent, err := recovery.GuardAbsent(ctx)
	if err != nil || absent {
		return err
	}
	if err := recovery.Fence(ctx); err != nil {
		return err
	}
	release, err := recovery.IssueRelease(ctx, scope)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(release)
	if err != nil {
		return err
	}
	method := daemonproto.MethodTaskAdhocRelease
	if recovery.Audited() {
		method = daemonproto.MethodTaskAdhocAuditedRelease
	}
	result, err := call(ctx, method, raw)
	if err != nil {
		return errors.Join(adhoclease.ErrBindingRemoteUnproven, sanitizeDiagnostic(err))
	}
	if err := recovery.Acknowledge(ctx, release, result); err != nil {
		return err
	}
	absent, err = recovery.GuardAbsent(ctx)
	if err != nil {
		return err
	}
	if !absent {
		return adhoclease.ErrBindingReleaseRefused
	}
	return nil
}

var ErrAuditedReleaseUnsupported = errors.New("adhoc_audited_release_unsupported: upgrade the original provider to support audited release")

func verifyRecoveryScope(ctx context.Context, scope daemonproto.AdhocEffectScope, call Call, audited bool) error {
	raw, err := call(ctx, daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
	if err != nil {
		return err
	}
	contract, err := daemonproto.DecodeAdhocContractResult(raw)
	if err != nil {
		return err
	}
	if contract.AdhocAttachmentScope != scope.Attachment() {
		return daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	if audited && !slices.Contains(contract.Methods, daemonproto.MethodTaskAdhocAuditedRelease) {
		return ErrAuditedReleaseUnsupported
	}
	request := daemonproto.AdhocScopeParams{Version: 2, TaskRef: scope.TaskRef, ExpectedScope: contract.AdhocAttachmentScope}
	raw, err = json.Marshal(request)
	if err != nil {
		return err
	}
	raw, err = call(ctx, daemonproto.MethodTaskAdhocScope, raw)
	if err != nil {
		return err
	}
	result, err := daemonproto.DecodeAdhocScopeResult(raw, request)
	if err != nil {
		return err
	}
	if result.AdhocEffectScope != scope {
		return daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	return nil
}

func settleOriginalReference(ctx context.Context, recovery *adhoclease.BindingRecovery, call Call, p daemonproto.AdhocEffectParams) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	raw, err = call(ctx, daemonproto.MethodTaskAdhocInspect, raw)
	if err == nil {
		return recovery.Acknowledge(ctx, p, raw)
	}
	var changed interface{ DaemonRestartRequired() bool }
	if errors.As(err, &changed) && changed.DaemonRestartRequired() {
		return sanitizeDiagnostic(err)
	}
	var typed interface{ ErrorKind() string }
	switch {
	case errors.As(err, &typed) && (typed.ErrorKind() == "adhoc_reference_receipt_missing" || typed.ErrorKind() == "adhoc_reference_cancelled"):
	case errors.As(err, &typed) && typed.ErrorKind() == "adhoc_reference_provider_unavailable":
		if err := recovery.AuthorizeUnavailableCancellation(ctx); err != nil {
			return err
		}
	default:
		return errors.Join(adhoclease.ErrBindingRemoteUnproven, sanitizeDiagnostic(err))
	}
	control, err := recovery.CancelControl(ctx, p)
	if err != nil {
		return err
	}
	raw, err = json.Marshal(control)
	if err != nil {
		return err
	}
	result, err := call(ctx, daemonproto.MethodTaskAdhocCancel, raw)
	if err != nil {
		return errors.Join(adhoclease.ErrBindingRemoteUnproven, sanitizeDiagnostic(err))
	}
	return recovery.AcknowledgeCancellation(ctx, p, control, result)
}
