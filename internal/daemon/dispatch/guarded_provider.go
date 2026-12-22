package dispatch

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

// GuardedProvider keeps receipt authority separate from the retired task-only
// submission port. Production wrappers must forward the complete capability.
type GuardedProvider interface {
	LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error)
	SubmitGuarded(context.Context, hostproto.EnqueueParams) (hostproto.EnqueueResult, error)
}

// GuardedSubmissionRequest validates before an inventory callback or provider
// call. The complete frozen body is preserved, including its chosen engine.
func GuardedSubmissionRequest(params hostproto.EnqueueParams) (json.RawMessage, EnqueueRequest, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, EnqueueRequest{}, rejectedSubmission(SafeLifecycleDiagnostic(err))
	}
	decoded, err := hostproto.DecodeGuardedEnqueueParams(raw)
	if err != nil {
		return nil, EnqueueRequest{}, rejectedSubmission(SafeLifecycleDiagnostic(err))
	}
	var body EnqueueRequest
	if err = jsonstrict.Decode(decoded.Request, &body, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); err == nil {
		err = CheckPoolExecutionRequest(body)
	}
	if err != nil {
		return nil, EnqueueRequest{}, rejectedSubmission(SafeLifecycleDiagnostic(err))
	}
	return raw, body, nil
}

// GuardedSubmissionFailure treats remote errors as uncertain unless their
// original response proved a closed rejection. Map-only errors cannot authorize
// compensation, even when they use a familiar pre-receipt rejection code.
func GuardedSubmissionFailure(cause error, params hostproto.EnqueueParams) error {
	disposition := SubmissionUnknown
	var pe *transport.ProtocolError
	if errors.As(cause, &pe) && pe.HasValidatedErrorEvidence() {
		// A typed guarded-dispatch refusal is the provider's definite
		// pre-admission rejection, decoded before the generic code switch.
		if guarded := decodeGuardedRefusal(pe, enqueueRefusal); guarded != nil {
			return rejectedSubmission(guarded)
		}
		switch pe.Code {
		case transport.ProtocolCodeInvalid, transport.ProtocolCodeUnauthorized, transport.ProtocolCodeForbidden, transport.ProtocolCodeNotFound:
			disposition = SubmissionRejected
		case transport.ProtocolCodeConflict:
			if params.LifecycleBinding != nil && params.LifecycleHandle != nil {
				expected := daemonproto.DispatchAdmissionPolicyRefusal{Binding: *params.LifecycleBinding, Generation: params.LifecycleHandle.Generation, ClaimID: params.LifecycleHandle.ClaimID, AcceptanceEffectID: params.AcceptanceEffectID, RequestDigest: params.RequestDigest}
				if refusal, err := daemonproto.DecodeDispatchAdmissionPolicyRefusal(pe, expected); err == nil {
					return rejectedSubmission(&admissionPolicyDiagnostic{reason: refusal.Reason})
				}
			}
		}
	}
	return &SubmissionError{Disposition: disposition, Cause: SafeLifecycleDiagnostic(cause)}
}
