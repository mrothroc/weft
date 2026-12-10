package dispatch

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// checkedLifecycleBackend keeps the direct provider boundary as strict as the
// stdio boundary. It adds no transport, framing or independent store opener.
type checkedLifecycleBackend struct {
	backend  daemonproto.DispatchLifecycleBackend
	validate func(string) error
}

func NewCheckedLifecycleBackend(backend daemonproto.DispatchLifecycleBackend) daemonproto.DispatchLifecycleBackend {
	return &checkedLifecycleBackend{backend: backend}
}

// NewBoundLifecycleBackend retains the selected owner check for every call,
// including calls through a backend acquired before an owner change.
func NewBoundLifecycleBackend(backend daemonproto.DispatchLifecycleBackend, validate func(string) error) daemonproto.DispatchLifecycleBackend {
	return &checkedLifecycleBackend{backend: backend, validate: validate}
}
func checkedLifecycleCall[P, R any](ctx context.Context, validate func(string) error, method string, params P, call func(context.Context, P) (R, error)) (out R, err error) {
	return checkedContractCall(ctx, validate, method, params, call, daemonproto.DecodeDispatchLifecycleRequest, daemonproto.DecodeDispatchLifecycleResponse)
}
func checkedContractCall[P, R any](ctx context.Context, validate func(string) error, method string, params P, call func(context.Context, P) (R, error), decodeRequest func(string, json.RawMessage) (any, error), decodeResponse func(any, json.RawMessage) (any, error)) (out R, err error) {
	if validate != nil {
		if err := validate("dispatch lifecycle"); err != nil {
			return out, SafeLifecycleDiagnostic(err)
		}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return out, SafeLifecycleDiagnostic(err)
	}
	request, err := decodeRequest(method, raw)
	if err != nil {
		return out, SafeLifecycleDiagnostic(err)
	}
	result, err := call(ctx, params)
	if err != nil {
		return out, SafeLifecycleDiagnostic(err)
	}
	raw, err = json.Marshal(result)
	if err != nil {
		return out, SafeLifecycleDiagnostic(err)
	}
	response, err := decodeResponse(request, raw)
	if err != nil {
		return out, SafeLifecycleDiagnostic(err)
	}
	out, ok := response.(R)
	if !ok {
		return out, errors.New("provider lifecycle result type unavailable")
	}
	return out, nil
}
func (b *checkedLifecycleBackend) Contract(ctx context.Context) (daemonproto.DispatchLifecycleContractResult, error) {
	return checkedLifecycleCall(ctx, b.validate, daemonproto.MethodDispatchLifecycleContract, daemonproto.DispatchLifecycleContractParams{Version: 1}, func(ctx context.Context, _ daemonproto.DispatchLifecycleContractParams) (daemonproto.DispatchLifecycleContractResult, error) {
		return b.backend.Contract(ctx)
	})
}
func (b *checkedLifecycleBackend) Open(ctx context.Context, p daemonproto.DispatchLifecycleOpenParams) (daemonproto.DispatchLifecycleOpenResult, error) {
	return checkedLifecycleCall(ctx, b.validate, daemonproto.MethodDispatchLifecycleOpen, p, b.backend.Open)
}
func (b *checkedLifecycleBackend) Read(ctx context.Context, p daemonproto.DispatchLifecycleReadParams) (daemonproto.DispatchLifecycleReadResult, error) {
	return checkedLifecycleCall(ctx, b.validate, daemonproto.MethodDispatchLifecycleRead, p, b.backend.Read)
}
func (b *checkedLifecycleBackend) Apply(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams) (daemonproto.DispatchLifecycleApplyResult, error) {
	return checkedLifecycleCall(ctx, b.validate, daemonproto.MethodDispatchLifecycleApply, p, b.backend.Apply)
}
func (b *checkedLifecycleBackend) Reserve(ctx context.Context, p daemonproto.WorkSessionReserveParams) (daemonproto.WorkSessionReserveResult, error) {
	return checkedLifecycleCall(ctx, b.validate, daemonproto.MethodWorkSessionReserve, p, b.backend.Reserve)
}
func (b *checkedLifecycleBackend) Release(ctx context.Context, p daemonproto.WorkSessionReleaseParams) (daemonproto.WorkSessionReleaseResult, error) {
	return checkedLifecycleCall(ctx, b.validate, daemonproto.MethodWorkSessionRelease, p, b.backend.Release)
}
