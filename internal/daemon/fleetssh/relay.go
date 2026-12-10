package fleetssh

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

const maxFleetNormalCalls = 8

type workerRelay struct {
	ctx     context.Context
	parent  context.Context
	poller  PeerSession
	normal  chan struct{}
	renewal chan struct{}
	lose    func()
}

// The supervisor submits work through separate bounded lanes. Only the poller
// reads or writes SSH frames. A stalled operation keeps its lane slot until it
// returns, including when its caller stops waiting.
func newRelay(ctx context.Context, poller PeerSession, capacity int) *workerRelay {
	lifetime, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	lose := func() { cancel(executor.ErrLeaseLost) }
	stopParent := context.AfterFunc(ctx, lose)
	context.AfterFunc(lifetime, func() { stopParent() })
	if ctx.Err() != nil || pollerClosed(poller) {
		lose()
	}
	if source, ok := poller.(interface{ Context() context.Context }); ok {
		stopPoller := context.AfterFunc(source.Context(), lose)
		context.AfterFunc(lifetime, func() { stopPoller() })
	}
	return &workerRelay{
		ctx: lifetime, parent: ctx, poller: poller, lose: lose,
		normal: make(chan struct{}, min(max(capacity, 2)-1, maxFleetNormalCalls)), renewal: make(chan struct{}, 1),
	}
}

func (r *workerRelay) Instance() string         { return r.poller.Instance() }
func (r *workerRelay) Context() context.Context { return r.ctx }

func (r *workerRelay) Call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	slots := r.normal
	if method == daemonproto.MethodWorkerRenew {
		slots = r.renewal
	}
	select {
	case slots <- struct{}{}:
	case <-r.ctx.Done():
		return nil, executor.ErrLeaseLost
	case <-ctx.Done():
		if r.lost() {
			return nil, executor.ErrLeaseLost
		}
		return nil, context.Cause(ctx)
	}
	if r.lost() {
		<-slots
		return nil, executor.ErrLeaseLost
	}

	if err := checkFleetEffect(ctx); err != nil {
		<-slots
		return nil, err
	}

	type reply struct {
		raw json.RawMessage
		err error
	}
	done := make(chan reply, 1)
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	raw = append(json.RawMessage(nil), raw...)
	go func() {
		result, err := r.poller.Call(call, method, raw)
		if errors.Is(err, io.EOF) || pollerClosed(r.poller) || isDefinitive(errorCode(err)) {
			r.lose()
		}
		<-slots
		done <- reply{result, err}
	}()
	select {
	case <-r.ctx.Done():
		return nil, executor.ErrLeaseLost
	case <-ctx.Done():
		if !r.lost() {
			return nil, context.Cause(ctx)
		}
		return nil, executor.ErrLeaseLost
	case result := <-done:
		if r.lost() {
			return nil, executor.ErrLeaseLost
		}
		return result.raw, result.err
	}
}

func (r *workerRelay) lost() bool {
	if r.ctx.Err() != nil || r.parent.Err() != nil || pollerClosed(r.poller) {
		r.lose()
		return true
	}
	return false
}

func pollerClosed(poller PeerSession) bool {
	source, ok := poller.(interface{ Context() context.Context })
	return ok && source.Context().Err() != nil
}
