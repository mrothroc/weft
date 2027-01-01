package daemonproto

import (
	"errors"

	"wefthq.dev/weft/core/plugin/transport"
)

// Closed reasons a provider may return when ad hoc preparation cannot claim the
// task. They are declared once here and carried back to the host as the
// receipt's refusal_kind (or a protocol error's error_kind/reason).
const (
	RefusalKindClaimedByOther     = "claimed_by_other"
	RefusalKindStatusNotClaimable = "status_not_claimable"
)

var errInvalidAdhocClaimRefusal = errors.New("invalid ad hoc claim refusal")

// ValidAdhocClaimRefusalReason reports whether reason is in the closed
// claim-refusal vocabulary.
func ValidAdhocClaimRefusalReason(reason string) bool {
	return reason == RefusalKindClaimedByOther || reason == RefusalKindStatusNotClaimable
}

// DecodeAdhocClaimRefusalReason validates a receipt refusal_kind value.
func DecodeAdhocClaimRefusalReason(reason string) (string, error) {
	if !ValidAdhocClaimRefusalReason(reason) {
		return "", errInvalidAdhocClaimRefusal
	}
	return reason, nil
}

// AdhocClaimRefusalError is the provider-side typed refusal for the two claim
// states that prevent ad hoc reservation. Message stays public and the wrapped
// cause stays local to the provider.
type AdhocClaimRefusalError struct {
	Reason  string
	Message string
	Err     error
}

func NewAdhocClaimRefusalError(reason string, cause error) (*AdhocClaimRefusalError, error) {
	if !ValidAdhocClaimRefusalReason(reason) || cause == nil {
		return nil, errInvalidAdhocClaimRefusal
	}
	return &AdhocClaimRefusalError{Reason: reason, Message: cause.Error(), Err: cause}, nil
}

func (e *AdhocClaimRefusalError) Error() string {
	if e == nil {
		return "ad hoc claim refused"
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return "ad hoc claim refused: " + e.Reason
}

func (e *AdhocClaimRefusalError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *AdhocClaimRefusalError) ReasonCode() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

// AdhocClaimRefusal is the decoded public refusal. Its closed reason identifies
// the claim state without relying on message text or provider details.
type AdhocClaimRefusal struct {
	Reason  string
	Message string
}

// EncodeAdhocClaimRefusal builds the typed protocol refusal carried on the ad
// hoc provider path. Unknown reasons are rejected before any envelope exists.
func EncodeAdhocClaimRefusal(reason, message string) (*transport.ProtocolError, error) {
	if !ValidAdhocClaimRefusalReason(reason) || message == "" {
		return nil, errInvalidAdhocClaimRefusal
	}
	return ErrorWithKind(CodeInvalidParams, message, reason), nil
}

// DecodeAdhocClaimRefusal accepts only a typed claim-refusal reason. A provider
// that supplied the reason only through Details["reason"] keeps working; any
// other protocol error, including no typed reason, stays unclassified.
func DecodeAdhocClaimRefusal(pe *transport.ProtocolError) (AdhocClaimRefusal, error) {
	if pe == nil {
		return AdhocClaimRefusal{}, errInvalidAdhocClaimRefusal
	}
	reason := pe.ErrorKind()
	if reason == "" {
		reason, _ = pe.Details[DeclineReasonDetailKey].(string)
	}
	if !ValidAdhocClaimRefusalReason(reason) {
		return AdhocClaimRefusal{}, errInvalidAdhocClaimRefusal
	}
	return AdhocClaimRefusal{Reason: reason, Message: pe.Message}, nil
}
