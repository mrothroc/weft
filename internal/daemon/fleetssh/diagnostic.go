package fleetssh

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/procidentity"
)

const (
	readinessDiagnosticMethod     = "fleet_readiness_diagnostic"
	readinessDiagnosticCapability = "fleet-readiness-diagnostic-v1"
	codeNativeIdentityUnavailable = "FLEET_NATIVE_IDENTITY_UNAVAILABLE"
	maxReadinessDiagnosticBytes   = 1024
)

type ReadinessDiagnosticRefusal struct {
	Diagnostic procidentity.MachineIdentityDiagnostic
}

func (e *ReadinessDiagnosticRefusal) Error() string { return e.Diagnostic.Format() }

func (*ReadinessDiagnosticRefusal) ErrorCode() string { return codeNativeIdentityUnavailable }

func receiveReadinessDiagnostic(ctx context.Context, wire *sessionFrames, req transport.Request) error {
	var diag procidentity.MachineIdentityDiagnostic
	if jsonstrict.Decode(req.Params, &diag, jsonstrict.WithMaxBytes(maxReadinessDiagnosticBytes)) != nil || !diag.Valid() {
		return wire.refuse(ctx, req.RequestID, transport.ProtocolCodeInvalid)
	}
	_ = wire.write(ctx, transport.Response{
		Type: transport.TypeResponse, RequestID: req.RequestID, Error: refusalCode(codeNativeIdentityUnavailable),
	})
	return &ReadinessDiagnosticRefusal{Diagnostic: diag}
}

func (p *peer) sendReadinessDiagnostic(ctx context.Context, cause error) error {
	diag := procidentity.UnavailableMachineIdentityDiagnostic()
	var typed *procidentity.MachineIdentityDiagnostic
	if errors.As(cause, &typed) && typed != nil && typed.Valid() {
		diag = *typed
	}
	params, err := json.Marshal(diag)
	if err == nil {
		// The status is terminal regardless of the coordinator's response.
		_, _ = p.exchange(ctx, readinessDiagnosticMethod, params)
	}
	return refusalCode(codeNativeIdentityUnavailable)
}
