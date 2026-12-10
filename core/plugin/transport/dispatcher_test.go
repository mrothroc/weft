package transport

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type fakeShutdownDispatcher struct {
	called bool
	err    error
}

var _ ShutdownDispatcher = (*fakeShutdownDispatcher)(nil)

func (f *fakeShutdownDispatcher) HandleRequest(ctx context.Context, requestID, component, method string, params json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}

func (f *fakeShutdownDispatcher) HandleShutdown(ctx context.Context) error {
	f.called = true
	return f.err
}

type fakeRequestOnlyDispatcher struct{}

var _ Dispatcher = (*fakeRequestOnlyDispatcher)(nil)

func (f *fakeRequestOnlyDispatcher) HandleRequest(ctx context.Context, requestID, component, method string, params json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}

func TestShutdownDispatcherHandleShutdown(t *testing.T) {
	dispatcher := &fakeShutdownDispatcher{}
	if err := dispatcher.HandleShutdown(context.Background()); err != nil {
		t.Fatalf("HandleShutdown() error = %v", err)
	}
	if !dispatcher.called {
		t.Fatal("HandleShutdown() did not mark dispatcher as called")
	}

	wantErr := errors.New("close failed")
	dispatcher = &fakeShutdownDispatcher{err: wantErr}
	if err := dispatcher.HandleShutdown(context.Background()); !errors.Is(err, wantErr) {
		t.Fatalf("HandleShutdown() error = %v, want %v", err, wantErr)
	}
}

func TestRequestOnlyDispatcherDoesNotImplementShutdownDispatcher(t *testing.T) {
	dispatcher := &fakeRequestOnlyDispatcher{}
	if _, ok := any(dispatcher).(ShutdownDispatcher); ok {
		t.Fatal("request-only dispatcher implements ShutdownDispatcher")
	}
}
