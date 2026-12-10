package fleetssh

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	joint "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker"
)

type peer struct {
	wire      *sessionFrames
	ctx       context.Context
	instance  string
	readiness bool
	mu        sync.Mutex
	pending   map[string]chan transport.Response
	normal    chan struct{}
	renewal   chan struct{}
	cancel    context.CancelCauseFunc
}

// ErrPeerPruneRequired is returned before any frame is written when RunPeer is
// called without a Prune callback.
var ErrPeerPruneRequired = errors.New("fleet peer requires a worktree prune callback")

// peerPruneBudget bounds the post-registration worktree prune on the workspace
// host, matching the local worker's worktreePruneBudget.
const peerPruneBudget = 10 * time.Second

// PeerOptions are the required inputs for a lease-bearing peer. The workspace
// host's worktree prune runs once after registration and before ready.
// RunReadinessPeer keeps its own signature and never prunes.
type PeerOptions struct {
	Prune func(ctx context.Context) error
}

// RunPeer negotiates and registers before handing a polling channel to ready.
// The peer launcher runs its launch admission probes before calling RunPeer.
func RunPeer(ctx context.Context, in io.Reader, out io.Writer, contract string, registration Registration, opts PeerOptions, ready func(PeerSession) error) error {
	return runPeer(ctx, in, out, contract, registration, nil, opts, ready)
}

// RunReadinessPeer is the peer entry point for a no-lease readiness channel.
func RunReadinessPeer(ctx context.Context, in io.Reader, out io.Writer, contract string, registration Registration, probe func(context.Context) (joint.ProcessHostIdentity, error), ready func(PeerSession) error) error {
	if probe == nil {
		probe = procidentity.ProcessHostIdentity
	}
	return runPeer(ctx, in, out, contract, registration, probe, PeerOptions{}, ready)
}

func runPeer(ctx context.Context, in io.Reader, out io.Writer, contract string, registration Registration, probe func(context.Context) (joint.ProcessHostIdentity, error), opts PeerOptions, ready func(PeerSession) error) error {
	if probe == nil && opts.Prune == nil {
		return ErrPeerPruneRequired
	}
	if _, found := os.LookupEnv(worker.EnvCredentialVariable); found {
		return refusalCode(codeWrongMode)
	}
	if contract == "" || ready == nil {
		return refusalCode(codeContractMismatch)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	p := &peer{
		wire: newFrames(in, out), ctx: ctx, cancel: cancel, readiness: probe != nil,
		pending: make(map[string]chan transport.Response),
		normal:  make(chan struct{}, maxFleetNormalCalls), renewal: make(chan struct{}, 1),
	}
	capabilities := map[string]bool{strictJSONContract: true}
	if p.readiness {
		capabilities[readinessDiagnosticCapability] = true
	}
	if err := p.wire.write(ctx, transport.InitMessage{
		Type: transport.TypeInit, ProtocolVersion: contract,
		Capabilities: capabilities,
	}); err != nil {
		return err
	}
	raw, err := p.wire.read(ctx)
	if err != nil {
		return err
	}
	var init transport.InitResponse
	if !decodeFrame(raw, &init) || init.Type != transport.TypeInitResponse {
		return refusalCode(transport.ProtocolCodeInvalidMessage)
	}
	if init.ProtocolVersion != contract || !slices.Contains(init.Components, daemonComponent) {
		return refusalCode(codeContractMismatch)
	}

	if p.readiness {
		host, err := probe(ctx)
		if ctx.Err() != nil {
			// A cancelled channel is not an identity failure; send no diagnostic.
			return context.Cause(ctx)
		}
		if err != nil || !validNativeScope(host.ScopeID) {
			return p.sendReadinessDiagnostic(ctx, err)
		}
		registration.NativeOrigin = host.ScopeID
	}
	params, err := json.Marshal(registration)
	if err != nil {
		return refusalCode(transport.ProtocolCodeInvalid)
	}
	result, err := p.exchange(ctx, daemonproto.MethodWorkerRegister, params)
	if err != nil {
		return err
	}
	var registered RegisterResult
	if !decodeFrame(result, &registered) || strings.TrimSpace(registered.SessionInstance) == "" {
		return refusalCode(transport.ProtocolCodeInvalid)
	}
	p.instance = registered.SessionInstance
	defer p.wire.abort()
	// Readiness is a single exchange at a time, with no live worker poller.
	if !p.readiness {
		pruneCtx, cancelPrune := context.WithTimeout(p.ctx, peerPruneBudget)
		if err := opts.Prune(pruneCtx); err != nil {
			slog.Warn("worktree prune failed", "cause", pruneFailureCause(err))
		}
		cancelPrune()
		go p.poll()
	}
	return ready(p)
}

// pruneFailureCause names a bounded error class so a workspace-host value such
// as a lease token can never reach the log line.
func pruneFailureCause(err error) string {
	if code := errorCode(err); declaredFleetCode(code) {
		return code
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "error"
	}
}

func (p *peer) Instance() string         { return p.instance }
func (p *peer) Context() context.Context { return p.ctx }

func (p *peer) Call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	if p.readiness {
		return nil, refusalCode(codeReadinessOnly)
	}
	if _, code := decodeWorkerOperation(method, params); code != "" {
		return nil, refusalCode(code)
	}
	slots := p.normal
	if method == joint.MethodWorkerRenew {
		slots = p.renewal
	}
	if p.ctx.Err() != nil {
		return nil, executor.ErrLeaseLost
	}
	select {
	case slots <- struct{}{}:
	default:
		return nil, refusalCode(transport.ProtocolCodeConflict)
	}
	defer func() { <-slots }()
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}

	request := newPeerRequest(method, params)
	id := request.RequestID
	p.mu.Lock()
	result := make(chan transport.Response, 1)
	p.pending[id] = result
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
	}()

	if err := p.wire.writeChecked(p.ctx, request, func() error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return checkFleetEffect(ctx)
	}); err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Cause(ctx)) || errors.Is(err, executor.ErrLeaseLost) {
			return nil, err
		}
		p.cancel(err)
		p.wire.abort()
		return nil, p.leaseLost()
	}
	timer := time.NewTimer(frameWait)
	defer timer.Stop()
	select {
	case response := <-result:
		if p.ctx.Err() != nil {
			return nil, executor.ErrLeaseLost
		}
		raw, err := peerResult(response)
		if err == nil && method == daemonproto.MethodWorkerHeartbeat && !validPollResult(raw) {
			return nil, refusalCode(transport.ProtocolCodeInvalid)
		}
		return raw, err
	case <-p.ctx.Done():
		return nil, p.leaseLost()
	case <-ctx.Done():
		// Keep the pending ID until the reply is read or the channel dies.
		// Reusing this slot earlier could create an unbounded remote backlog.
		select {
		case <-result:
		case <-p.ctx.Done():
		case <-timer.C:
			p.cancel(executor.ErrLeaseLost)
			p.wire.abort()
		}
		if p.ctx.Err() != nil {
			return nil, executor.ErrLeaseLost
		}
		return nil, context.Cause(ctx)
	case <-timer.C:
		p.cancel(executor.ErrLeaseLost)
		p.wire.abort()
		return nil, executor.ErrLeaseLost
	}
}

// leaseLost reports the channel's loss with the coded cause that ended it,
// whichever of the writer or the reader observed the cancellation first.
func (p *peer) leaseLost() error {
	if cause := context.Cause(p.ctx); errorCode(cause) != "" {
		return errors.Join(executor.ErrLeaseLost, cause)
	}
	return executor.ErrLeaseLost
}

// poll is the sole post-registration reader. Idle EOF is observable even when
// no RPC is pending. Individual sent requests have their own frame-wait limit.
func (p *peer) poll() {
	defer p.wire.abort()
	defer p.cancel(executor.ErrLeaseLost)
	for p.ctx.Err() == nil {
		raw, err := frameReadResult(p.wire.reader.ReadFrame())
		if err != nil {
			if !errors.Is(err, io.EOF) {
				p.cancel(err)
			}
			return
		}
		response, err := decodePeerResponse(raw)
		if err != nil {
			p.cancel(err)
			return
		}
		p.mu.Lock()
		result := p.pending[response.RequestID]
		delete(p.pending, response.RequestID)
		p.mu.Unlock()
		if result == nil {
			p.cancel(refusalCode(transport.ProtocolCodeInvalidMessage))
			return
		}
		result <- response
	}
}

func (p *peer) exchange(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	request := newPeerRequest(method, params)
	id := request.RequestID
	if err := p.wire.writeChecked(ctx, request, nil); err != nil {
		return nil, err
	}
	raw, err := p.wire.read(ctx)
	if err != nil {
		return nil, err
	}
	response, err := decodePeerResponse(raw)
	if err != nil || response.RequestID != id {
		return nil, refusalCode(transport.ProtocolCodeInvalidMessage)
	}
	if p.readiness && response.Error != nil && response.Error.Code == codeReadinessOnly {
		return nil, refusalCode(codeReadinessOnly)
	}
	return peerResult(response)
}

// newPeerRequest mints a fresh invocation id for every request, so an id never
// repeats across reconnects and a late response cannot match a newer call.
func newPeerRequest(method string, params json.RawMessage) transport.Request {
	return transport.Request{
		Type: transport.TypeRequest, Component: daemonComponent, Method: method, Params: params, RequestID: uuid.NewString(),
	}
}

func decodePeerResponse(raw []byte) (transport.Response, error) {
	var response transport.Response
	if !decodeFrame(raw, &response) || response.Type != transport.TypeResponse ||
		!validRequestID(response.RequestID) || (response.Error == nil) == (len(response.Result) == 0) {
		return transport.Response{}, refusalCode(transport.ProtocolCodeInvalidMessage)
	}
	return response, nil
}

func peerResult(response transport.Response) (json.RawMessage, error) {
	if response.Error != nil {
		return nil, safeWorkerRefusal(response.Error.Code)
	}
	return response.Result, nil
}
