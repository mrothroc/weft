package fleetssh

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"

	"wefthq.dev/weft/core/plugin/transport"
)

const codeReadinessOnly = "FLEET_READINESS_ONLY"

type ReadinessResult struct {
	ScopeID string
	Build   string
}

// ScopeChanged carries coordinator-local enrollment evidence for the store adapter.
type ScopeChanged struct {
	ExpectedScopeID  string
	PresentedScopeID string
}

func (*ScopeChanged) Error() string {
	return "fleet worker native scope changed. Run weft worker fleet re-enroll"
}

func (*ScopeChanged) ErrorCode() string { return codeEnrollmentMismatch }

type readinessAuthority struct {
	// Retain the supplied authority as the boundary's test witness. Readiness
	// owns its proof and never delegates registration, requests, or cleanup.
	inner Authority
	proof ReadinessResult
}

var _ Authority = (*readinessAuthority)(nil)

func (a *readinessAuthority) Register(_ context.Context, _ Enrollment, reg Registration) (string, error) {
	if !validNativeScope(reg.NativeOrigin) {
		return "", refusalCode(codeEnrollmentMismatch)
	}
	a.proof = ReadinessResult{ScopeID: reg.NativeOrigin, Build: reg.Build}
	return "readiness", nil
}

func (*readinessAuthority) Request(context.Context, SessionBinding, transport.Request) (json.RawMessage, error) {
	return nil, refusalCode(codeReadinessOnly)
}

func (*readinessAuthority) Disconnect(SessionBinding) {}

func validNativeScope(scope string) bool {
	if len(scope) != 2*sha256.Size {
		return false
	}
	var digest [sha256.Size]byte
	_, err := hex.Decode(digest[:], []byte(scope))
	return err == nil && hex.EncodeToString(digest[:]) == scope
}

// ProbeReadiness verifies the proposed SSH configuration and worker binding
// with a channel that never registers a pool session.
func ProbeReadiness(ctx context.Context, cfg SSHConfig, enrollment Enrollment, inner Authority) (ReadinessResult, error) {
	ctx, cancel := context.WithTimeout(ctx, frameWait)
	defer cancel()
	authority := &readinessAuthority{inner: inner}
	return authority.result(ServeSSH(ctx, cfg, enrollment, authority))
}

func serveReadiness(ctx context.Context, in io.Reader, out io.Writer, enrollment Enrollment, inner Authority) (ReadinessResult, error) {
	authority := &readinessAuthority{inner: inner}
	return authority.result(ServeSession(ctx, in, out, enrollment, authority))
}

func (a *readinessAuthority) result(err error) (ReadinessResult, error) {
	if errors.Is(err, io.EOF) {
		if a.proof != (ReadinessResult{}) {
			return a.proof, nil
		}
		return ReadinessResult{}, refusalCode(codePreflightFailed)
	}
	return ReadinessResult{}, err
}

// A preflight rejects requests before the live worker dispatch or grant path.
func (a *readinessAuthority) serve(ctx context.Context, wire *sessionFrames, binding SessionBinding) error {
	for {
		req, err := wire.readRequest(ctx)
		if err != nil {
			return err
		}
		result, denied := a.Request(ctx, binding, req)
		response := transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: result}
		if denied != nil {
			response.Error = refusalCode(codeReadinessOnly)
		}
		if err := wire.write(ctx, response); err != nil {
			return err
		}
	}
}
