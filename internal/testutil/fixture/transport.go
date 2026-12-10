package fixture

import (
	"context"
	"encoding/json"
	"sync"

	"wefthq.dev/weft/internal/plugin"
)

type Transport struct {
	mu       sync.Mutex
	requests []plugin.Request
	resp     *plugin.Response
	err      error
	wait     bool
	send     func(context.Context, *plugin.Request) (*plugin.Response, error)
}

type TransportOption func(*Transport)

func WithResponse(resp *plugin.Response) TransportOption {
	return func(t *Transport) {
		t.resp = resp
	}
}

func WithError(err error) TransportOption {
	return func(t *Transport) {
		t.err = err
	}
}

func WithWaitForContext() TransportOption {
	return func(t *Transport) {
		t.wait = true
	}
}

func WithSendFunc(send func(context.Context, *plugin.Request) (*plugin.Response, error)) TransportOption {
	return func(t *Transport) {
		t.send = send
	}
}

func NewTransport(opts ...TransportOption) *Transport {
	t := &Transport{}
	for _, opt := range opts {
		opt(t)
	}
	return t
}

func (t *Transport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	t.mu.Lock()
	t.requests = append(t.requests, cloneRequest(req))
	send := t.send
	wait := t.wait
	err := t.err
	resp := t.resp
	t.mu.Unlock()

	if send != nil {
		return send(ctx, req)
	}
	if wait {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	if resp != nil {
		out := *resp
		out.RequestID = req.RequestID
		return &out, nil
	}
	return &plugin.Response{Type: plugin.TypeResponse, Result: json.RawMessage(`{"ok":true}`), RequestID: req.RequestID}, nil
}

func (t *Transport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (t *Transport) Close() error {
	return nil
}

func (t *Transport) LastRequest() *plugin.Request {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.requests) == 0 {
		return nil
	}
	req := cloneRequest(&t.requests[len(t.requests)-1])
	return &req
}

func (t *Transport) Requests() []plugin.Request {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]plugin.Request, 0, len(t.requests))
	for i := range t.requests {
		out = append(out, cloneRequest(&t.requests[i]))
	}
	return out
}

func cloneRequest(req *plugin.Request) plugin.Request {
	if req == nil {
		return plugin.Request{}
	}
	out := *req
	if req.Params != nil {
		out.Params = append([]byte(nil), req.Params...)
	}
	return out
}
