package fleetssh

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"

	joint "wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

const (
	strictJSONContract = "strict-json-v1"
	daemonComponent    = "daemon"
)

type Enrollment struct {
	ID, Project, Build, Contract, Profile, NativeOrigin string
	Revision, AuthorityEpoch                            uint64
	Worker                                              daemonproto.WorkerRegisterParams
}

type Registration struct {
	EnrollmentID string                           `json:"enrollment_id"`
	Build        string                           `json:"build"`
	Profile      string                           `json:"profile"`
	NativeOrigin string                           `json:"native_origin"`
	Worker       daemonproto.WorkerRegisterParams `json:"worker"`
}

type SessionBinding struct {
	EnrollmentID, Project, Instance string
	Revision, AuthorityEpoch        uint64
}

type RegisterResult struct {
	SessionInstance string `json:"session_instance"`
}

// Authority issues a fresh session instance for each registration. Disconnect
// fences the exact instance, with no inference about remote process drain.
type Authority interface {
	Register(context.Context, Enrollment, Registration) (string, error)
	Request(context.Context, SessionBinding, transport.Request) (json.RawMessage, error)
	Disconnect(SessionBinding)
}

// ScopeChangeObserver is the optional coordinator hook for a live enrollment.
type ScopeChangeObserver interface {
	OnScopeChanged(context.Context, Enrollment, ScopeChanged) error
}

type PeerSession interface {
	Instance() string
	Call(context.Context, string, json.RawMessage) (json.RawMessage, error)
}

// ServeSession serves one already authenticated channel. Identity for every
// post-register request comes from the binding made on this channel.
func ServeSession(ctx context.Context, in io.Reader, out io.Writer, enrollment Enrollment, authority Authority) error {
	return serveSession(ctx, newFrames(in, out), enrollment, authority, ctx, nil, nil)
}

func serveSession(ctx context.Context, wire *sessionFrames, enrollment Enrollment, authority Authority, startup context.Context, onInit func() error, onReady func()) error {
	if authority == nil || !validEnrollment(enrollment) {
		return refusalCode(codeEnrollmentMismatch)
	}

	raw, err := wire.read(startup)
	if err != nil {
		return err
	}
	var init transport.InitMessage
	if !decodeFrame(raw, &init) || init.Type != transport.TypeInit {
		return refusalCode(transport.ProtocolCodeInvalidMessage)
	}
	if init.ProtocolVersion != enrollment.Contract || !init.Capabilities[strictJSONContract] {
		return refusalCode(codeContractMismatch)
	}
	if onInit != nil {
		if err := onInit(); err != nil {
			return err
		}
	}
	err = wire.write(ctx, transport.InitResponse{
		Type: transport.TypeInitResponse, Name: "weft-fleet", Version: "1",
		Components: []string{daemonComponent}, ProtocolVersion: enrollment.Contract,
	})
	if err != nil {
		return err
	}

	request, err := wire.readRequest(ctx)
	if err != nil {
		return err
	}
	preflight, isReadiness := authority.(*readinessAuthority)
	if isReadiness && init.Capabilities[readinessDiagnosticCapability] && request.Method == readinessDiagnosticMethod {
		return receiveReadinessDiagnostic(ctx, wire, request)
	}
	if request.Method != daemonproto.MethodWorkerRegister {
		return wire.refuse(ctx, request.RequestID, daemonproto.CodeNotRegistered)
	}
	binding, err := register(ctx, enrollment, authority, request.Params)
	if err != nil {
		var changed *ScopeChanged
		if errors.As(err, &changed) {
			// Only an otherwise matching live registration can reach the store hook.
			if observer, ok := authority.(ScopeChangeObserver); ok {
				if observeErr := observer.OnScopeChanged(ctx, enrollment, *changed); observeErr != nil {
					err = errors.Join(err, observeErr)
				}
			}
			_ = wire.refuse(ctx, request.RequestID, changed.ErrorCode())
			return err
		}
		return wire.refuse(ctx, request.RequestID, errorCode(err))
	}
	defer authority.Disconnect(binding)
	result, err := json.Marshal(RegisterResult{SessionInstance: binding.Instance})
	if err != nil {
		return wire.refuse(ctx, request.RequestID, transport.ProtocolCodeInternal)
	}
	if err := wire.reply(ctx, request.RequestID, result); err != nil {
		return err
	}
	if onReady != nil {
		onReady()
	}
	if isReadiness {
		return preflight.serve(ctx, wire, binding)
	}
	dispatch := &workerDispatch{
		authority: authority, session: binding, grants: make(map[string]issuedGrant),
	}
	return serveWorkerRequests(ctx, wire, dispatch)
}

func serveWorkerRequests(parent context.Context, wire *sessionFrames, dispatch *workerDispatch) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	normal, renewal := make(chan struct{}, maxFleetNormalCalls), make(chan struct{}, 1)
	var mu sync.Mutex
	var send sync.Mutex
	active := make(map[string]struct{})
	for {
		request, err := wire.readRequest(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			return err
		}
		if request.Method == daemonproto.MethodWorkerRegister {
			return wire.refuse(ctx, request.RequestID, transport.ProtocolCodeInvalidRequest)
		}
		op, code := decodeWorkerOperation(request.Method, request.Params)
		if code != "" {
			return wire.refuse(ctx, request.RequestID, code)
		}
		slots := normal
		if request.Method == joint.MethodWorkerRenew {
			slots = renewal
		}
		mu.Lock()
		if _, duplicate := active[request.RequestID]; duplicate {
			mu.Unlock()
			return refusalCode(transport.ProtocolCodeInvalidRequest)
		}
		select {
		case slots <- struct{}{}:
			active[request.RequestID] = struct{}{}
		default:
			mu.Unlock()
			// A saturated lane is a request refusal. Keep the renewal lane open.
			if err := wire.write(ctx, transport.Response{
				Type: transport.TypeResponse, RequestID: request.RequestID,
				Error: refusalCode(transport.ProtocolCodeConflict),
			}); err != nil {
				return err
			}
			continue
		}
		mu.Unlock()
		go func() {
			raw, err := dispatch.request(ctx, request, op)
			// Retain admission while waiting to write. The writer itself
			// holds at most one additional completed request.
			send.Lock()
			defer send.Unlock()
			mu.Lock()
			delete(active, request.RequestID)
			<-slots
			mu.Unlock()
			response := transport.Response{Type: transport.TypeResponse, RequestID: request.RequestID, Result: raw}
			if err != nil {
				response.Result = nil
				response.Error = safeWorkerRefusal(errorCode(err))
			}
			if err := wire.write(ctx, response); err != nil && ctx.Err() == nil {
				cancel(err)
			}
		}()
	}
}

func register(ctx context.Context, enrollment Enrollment, authority Authority, raw json.RawMessage) (SessionBinding, error) {
	// Keep the original worker fragment for the owned worker_register codec.
	var wire struct {
		Registration
		Worker json.RawMessage `json:"worker"`
	}
	if err := decodeParams(raw, &wire, "fleet register"); err != nil {
		return SessionBinding{}, refusalCode(transport.ProtocolCodeInvalid)
	}
	reg := wire.Registration
	var err error
	reg.Worker, err = daemonproto.DecodeWorkerRegisterParams(wire.Worker)
	if err != nil {
		return SessionBinding{}, refusalCode(transport.ProtocolCodeInvalid)
	}
	if reg.Build != enrollment.Build {
		return SessionBinding{}, refusalCode(codeBuildMismatch)
	}
	if reg.EnrollmentID != enrollment.ID || reg.Profile != enrollment.Profile ||
		!matchingWorker(reg.Worker, enrollment.Worker) {
		return SessionBinding{}, refusalCode(codeEnrollmentMismatch)
	}
	if reg.NativeOrigin != enrollment.NativeOrigin {
		if !validNativeScope(reg.NativeOrigin) {
			return SessionBinding{}, refusalCode(codeEnrollmentMismatch)
		}
		return SessionBinding{}, &ScopeChanged{ExpectedScopeID: enrollment.NativeOrigin, PresentedScopeID: reg.NativeOrigin}
	}
	instance, err := authority.Register(ctx, enrollment, reg)
	if err != nil {
		return SessionBinding{}, safeRefusal(errorCode(err))
	}
	if strings.TrimSpace(instance) == "" {
		return SessionBinding{}, refusalCode(transport.ProtocolCodeInternal)
	}
	return SessionBinding{
		Instance: instance, EnrollmentID: enrollment.ID, Project: enrollment.Project,
		Revision: enrollment.Revision, AuthorityEpoch: enrollment.AuthorityEpoch,
	}, nil
}

func validEnrollment(e Enrollment) bool {
	return e.ID != "" && e.Project != "" && e.Build != "" && e.Contract != "" && e.Profile != "" &&
		e.NativeOrigin != "" && e.Revision > 0 && e.AuthorityEpoch > 0 &&
		e.Worker.Identity.WorkerID != "" && e.Worker.Identity.MaxParallel > 0 && len(e.Worker.Identity.Engines) > 0
}

func matchingWorker(got, want daemonproto.WorkerRegisterParams) bool {
	a, b := got.Identity, want.Identity
	if a.WorkerID != b.WorkerID || a.MaxParallel != b.MaxParallel || len(a.Engines) != len(b.Engines) {
		return false
	}
	engines := slices.Clone(a.Engines)
	slices.Sort(engines)
	return engines[0] != "" && len(slices.Compact(slices.Clone(engines))) == len(engines) &&
		slices.Equal(engines, slices.Sorted(slices.Values(b.Engines)))
}
