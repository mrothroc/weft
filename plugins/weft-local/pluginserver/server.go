package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin/initdiag"
)

// Server is the plugin-side stdio server. It handles the init handshake, routes
// plugin.ping heartbeat, and dispatches JSON-RPC requests via the Dispatcher.
type Server struct {
	initTrace  *initdiag.Trace
	name       string
	version    string
	components []string
	dispatcher transport.Dispatcher
}

// NewServer creates a Server.
func NewServer(name, version string, components []string, dispatcher transport.Dispatcher) *Server {
	return &Server{
		name:       name,
		version:    version,
		components: append([]string(nil), components...),
		dispatcher: dispatcher,
	}
}

// SetInitTrace observes only the first-frame handshake. Set before Serve.
func (s *Server) SetInitTrace(trace *initdiag.Trace) { s.initTrace = trace }

// Serve runs one stdio session. Dispatchers must support concurrent requests.
// A borrowed output that can block must provide write deadlines or a Close
// that interrupts Write. Only forced shutdown interrupts a borrowed endpoint.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	session := newServeSession(ctx, w)
	defer session.stopIntake(nil)
	stopReader := closeReaderOnCancel(session.intake, r)
	defer stopReader()
	explicit, err := s.serveFrames(session, transport.NewReader(r))
	if err := session.finish(s.dispatcher, explicit, err); err != nil {
		return err
	}
	return ctx.Err()
}

func (s *Server) serveFrames(session *serveSession, reader *transport.Reader) (bool, error) {
	ctx := session.intake
	if ctx.Err() != nil {
		return false, context.Cause(ctx)
	}
	done := s.initTrace.Begin("server.init_read")
	frame, err := readFrame(ctx, reader)
	done()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, context.Cause(ctx)
		}
		if err == io.EOF {
			return false, nil
		}
		return false, fmt.Errorf("read init frame: %w", err)
	}

	done = s.initTrace.Begin("server.init_parse")
	var init transport.InitMessage
	if err := json.Unmarshal(frame, &init); err != nil {
		done()
		return false, fmt.Errorf("parse init frame: %w", err)
	}
	done()
	if init.Type != transport.TypeInit {
		return false, fmt.Errorf("expected init frame, got %q", init.Type)
	}

	session.runtimeContext = transport.SupportsRuntimeContext(init.ProtocolVersion, transport.ProtocolVersion)
	done = s.initTrace.Begin("server.init_response_write")
	if err := session.send(ctx, transport.InitResponse{
		Type:            transport.TypeInitResponse,
		Name:            s.name,
		Version:         s.version,
		Components:      s.components,
		ProtocolVersion: transport.ProtocolVersion,
	}); err != nil {
		done()
		return false, fmt.Errorf("write init response: %w", err)
	}

	done()
	for {
		if err := ctx.Err(); err != nil {
			return false, context.Cause(ctx)
		}
		if err := session.queue.reserve(ctx); err != nil {
			return false, err
		}
		frame, err := readFrame(ctx, reader)
		if err != nil {
			session.queue.release()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return false, context.Cause(ctx)
			}
			if err == io.EOF {
				return false, nil
			}
			var size *transport.FrameSizeError
			if errors.As(err, &size) {
				requestID := ""
				if size.Correlated && size.Type == transport.TypeRequest {
					requestID = size.RequestID
				}
				if writeErr := session.send(ctx, transport.Response{
					Type: transport.TypeResponse, RequestID: requestID,
					Error: &transport.ProtocolError{Code: transport.ProtocolCodeFrameTooLarge, Message: size.Error(),
						Details: map[string]any{"limit_bytes": size.Limit, "observed_bytes": size.Observed, "direction": "request"}},
				}); writeErr != nil {
					return false, writeErr
				}
				continue
			}
			return false, fmt.Errorf("read frame: %w", err)
		}

		msgType, err := reader.PeekType(frame)
		if err != nil {
			session.queue.release()
			if writeErr := session.send(ctx, protocolErrorResponse("", transport.ProtocolCodeInvalidMessage, fmt.Sprintf("parse envelope: %v", err))); writeErr != nil {
				return false, writeErr
			}
			continue
		}

		switch msgType {
		case transport.TypeRequest:
			if err := s.admitRequest(session, frame); err != nil {
				return false, err
			}
		case transport.TypeShutdown:
			session.queue.release()
			return true, nil
		default:
			session.queue.release()
			if err := session.send(ctx, protocolErrorResponse("", transport.ProtocolCodeInvalidMessage, fmt.Sprintf("unrecognized message type: %s", msgType))); err != nil {
				return false, err
			}
		}
	}
}

type frameReadResult struct {
	frame []byte
	err   error
}

func readFrame(ctx context.Context, reader *transport.Reader) ([]byte, error) {
	done := make(chan frameReadResult, 1)
	go func() {
		frame, err := reader.ReadFrame()
		done <- frameReadResult{frame: frame, err: err}
	}()

	select {
	case result := <-done:
		return result.frame, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func closeReaderOnCancel(ctx context.Context, r io.Reader) func() {
	closer, ok := r.(io.Closer)
	if !ok {
		return func() {}
	}
	done := make(chan struct{})
	var stopOnce sync.Once
	var closeOnce sync.Once
	var mu sync.Mutex
	stopped := false
	closeReader := func() {
		closeOnce.Do(func() {
			_ = closer.Close()
		})
	}
	go func() {
		select {
		case <-ctx.Done():
			mu.Lock()
			shouldClose := !stopped
			mu.Unlock()
			if shouldClose {
				closeReader()
			}
		case <-done:
		}
	}()
	return func() {
		stopOnce.Do(func() {
			mu.Lock()
			stopped = true
			cancelled := ctx.Err() != nil
			mu.Unlock()
			// readFrame can observe ctx cancellation before this goroutine closes
			// the input; close here too so the parked reader is always released.
			if cancelled {
				closeReader()
			}
			close(done)
		})
	}
}

func (s *Server) admitRequest(session *serveSession, frame []byte) error {
	raw, err := transport.RequestRuntimeContext(frame, session.runtimeContext)
	if err != nil {
		session.queue.release()
		return session.send(session.intake, protocolErrorResponse("", transport.ProtocolCodeInvalidRequest, err.Error()))
	}
	var req transport.Request
	if err := json.Unmarshal(frame, &req); err != nil {
		session.queue.release()
		return session.send(session.intake, protocolErrorResponse("", transport.ProtocolCodeInvalidRequest, fmt.Sprintf("parse request: %v", err)))
	}
	req.RuntimeContext = raw
	ctx, cancel, err := transport.RequestContext(session.handlers, req)
	if err != nil {
		session.queue.release()
		var protocolErr *transport.ProtocolError
		if errors.As(err, &protocolErr) {
			return session.send(session.intake, protocolErrorResponse(req.RequestID, protocolErr.Code, protocolErr.Message))
		}
		return err
	}

	return s.queueRequest(session, ctx, cancel, req)
}

func (s *Server) respond(session *serveSession, ctx context.Context, req transport.Request, handlerFinished func()) {
	var progressMu sync.Mutex
	finished := false
	progressCtx := coreplugin.WithProgress(ctx, func(message string) {
		progressMu.Lock()
		defer progressMu.Unlock()
		if !finished && ctx.Err() == nil {
			_ = session.send(ctx, transport.Progress{Type: transport.TypeProgress, RequestID: req.RequestID, Message: message})
		}
	})
	response := s.dispatchRequest(progressCtx, req)
	progressMu.Lock()
	finished = true
	progressMu.Unlock()
	// The handler no longer reserves capacity once it returns, even though its
	// reply and completion report still have to finish.
	handlerFinished()
	// A completed result is still eligible for delivery if its request expires.
	_ = session.send(session.output, response)
}

func (s *Server) dispatchRequest(ctx context.Context, req transport.Request) transport.Response {
	if err := ctx.Err(); err != nil {
		return requestErrorResponse(req.RequestID, err)
	}
	if req.Component == "plugin" && req.Method == transport.MethodPing {
		result, err := json.Marshal(transport.NewPingResponse(time.Now()))
		if err != nil {
			return requestErrorResponse(req.RequestID, fmt.Errorf("marshal ping response: %w", err))
		}
		return transport.Response{Type: transport.TypeResponse, Result: result, RequestID: req.RequestID}
	}

	result, err := s.dispatcher.HandleRequest(ctx, req.RequestID, req.Component, req.Method, req.Params)
	if err != nil {
		return requestErrorResponse(req.RequestID, err)
	}
	return transport.Response{Type: transport.TypeResponse, Result: result, RequestID: req.RequestID}
}

func requestErrorResponse(id string, err error) transport.Response {
	var protocolErr *transport.ProtocolError
	if errors.As(err, &protocolErr) {
		return transport.Response{Type: transport.TypeResponse, RequestID: id, Error: protocolErr}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return protocolErrorResponse(id, transport.ProtocolCodeTimeout, "the request exceeded its deadline")
	}
	return protocolErrorResponse(id, transport.ProtocolCodeInternalFallback, err.Error())
}

func protocolErrorResponse(id, code, message string) transport.Response {
	return transport.Response{Type: transport.TypeResponse, RequestID: id, Error: &transport.ProtocolError{Code: code, Message: message}}
}
