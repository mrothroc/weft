package daemonproto

import (
	"errors"

	"wefthq.dev/weft/core/plugin/transport"
)

const (
	ErrorKindProviderOptionsInvalid = "provider_options_invalid"
	PoolOptionsMissing              = "missing"
	PoolOptionsInvalid              = "invalid"
	PoolOptionsIncompatible         = "incompatible"
	PoolOptionsConfigUnavailable    = "config_unavailable"
	PoolOptionsShape                = "shape"
	PoolOptionsSize                 = "size"
	poolOptionsMessage              = "pool options refused"
)

var errInvalidPoolOptionsRefusal = errors.New("invalid pool options refusal")

type ResolvePoolOptionsRefusal struct {
	ErrorKind string `json:"error_kind"`
	Reason    string `json:"reason"`
}

func validPoolOptionsReason(reason string) bool {
	switch reason {
	case PoolOptionsMissing, PoolOptionsInvalid, PoolOptionsIncompatible, PoolOptionsConfigUnavailable, PoolOptionsShape, PoolOptionsSize:
		return true
	}
	return false
}

// EncodeResolvePoolOptionsRefusal accepts only a reason from the closed set.
// Neither caller options nor underlying errors are diagnostic inputs.
func EncodeResolvePoolOptionsRefusal(reason string) (*transport.ProtocolError, error) {
	if !validPoolOptionsReason(reason) {
		return nil, errInvalidPoolOptionsRefusal
	}
	return ErrorWithKindAndReason(CodeInvalidParams, poolOptionsMessage, ErrorKindProviderOptionsInvalid, reason), nil
}

// DecodeResolvePoolOptionsRefusal requires strict original response evidence.
// The message is checked separately because the evidence binds code and details.
func DecodeResolvePoolOptionsRefusal(pe *transport.ProtocolError) (ResolvePoolOptionsRefusal, error) {
	if pe == nil || pe.Code != CodeInvalidParams || pe.Message != poolOptionsMessage || len(pe.Details) != 2 {
		return ResolvePoolOptionsRefusal{}, errInvalidPoolOptionsRefusal
	}
	kind, _ := pe.Details[ErrorKindDetailKey].(string)
	reason, _ := pe.Details[DeclineReasonDetailKey].(string)
	if kind != ErrorKindProviderOptionsInvalid || !validPoolOptionsReason(reason) || !pe.HasValidatedErrorEvidence() {
		return ResolvePoolOptionsRefusal{}, errInvalidPoolOptionsRefusal
	}
	return ResolvePoolOptionsRefusal{ErrorKind: kind, Reason: reason}, nil
}
