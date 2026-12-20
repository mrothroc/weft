package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"

	"github.com/google/uuid"
	coretransport "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/redaction"
)

// prepareStdioRequest keeps encoding and size refusal ahead of any context-based
// refusal, including wrapper admission. Invocation metadata belongs here too.
func prepareStdioRequest(ctx context.Context, req *Request, credential ...*coretransport.GateExecutionCredential) ([]byte, error) {
	if req.RequestID == "" {
		req.RequestID = uuid.NewString()
	}
	// Invocation metadata must not stick to a request reused by a later call.
	wireRequest := *req
	wireRequest.Deadline = ""
	if deadline, ok := ctx.Deadline(); ok {
		wireRequest.Deadline = timefmt.Format(deadline)
	}
	if wire, ok := WireDeadline(ctx); ok {
		if d, has := ctx.Deadline(); !has || wire.Before(d) {
			wireRequest.Deadline = timefmt.Format(wire)
		}
	}
	var frame bytes.Buffer
	var secret *coretransport.GateExecutionCredential
	if len(credential) != 0 {
		secret = credential[0]
		if err := refuseCredentialInGateFields(&wireRequest, secret); err != nil {
			return nil, err
		}
	}
	if err := coretransport.WriteGateRequest(coretransport.NewWriter(&frame), wireRequest, secret); err != nil {
		return nil, fmt.Errorf("marshaling request: %w", err)
	}
	data := frame.Bytes()
	encodedBytes := len(data) - 1 // Writer includes the LF; the limit excludes it.
	if encodedBytes > coretransport.DefaultMaxFrameBytes {
		return nil, frameSizeProtocolError(&coretransport.FrameSizeError{
			Limit: coretransport.DefaultMaxFrameBytes, Observed: int64(encodedBytes),
		}, "request")
	}
	return data, nil
}

func (t *StdioTransport) sendPrepared(ctx context.Context, req *Request, data []byte, delegated *delegatedGateSend) (response *Response, resultErr error) {
	if req.RuntimeContext != nil && !t.runtimeContextSupport.Load() {
		legacy := *req
		legacy.RuntimeContext = nil
		req = &legacy
		data = nil // Re-encode for this child, including after recovery.
	}
	if t.requestAdmission != nil {
		if err := t.requestAdmission(req); err != nil {
			return nil, err
		}
	}
	atomic.AddInt32(&t.activeRequests, 1)
	defer atomic.AddInt32(&t.activeRequests, -1)
	var credential *coretransport.GateExecutionCredential
	var writeMayHaveReachedChild bool
	if delegated != nil {
		secret, deadline, authority, err := readDelegatedGateCredential(ctx, delegated.reader)
		if err != nil {
			return nil, err
		}
		if !t.delegatedGateSupport.Load() {
			return nil, &ProtocolError{Code: "FORBIDDEN", Message: "gate provider did not negotiate delegated credentials", Details: map[string]any{"error_kind": "delegated_gate_protocol_unsupported"}}
		}
		credential = secret
		caller := ctx
		defer func() {
			// A closed authority can cancel lock admission before the final read.
			// Classify that refusal without reclassifying caller cancellation or
			// a write that may already have reached the child.
			if writeMayHaveReachedChild || (!errors.Is(resultErr, context.Canceled) && !errors.Is(resultErr, context.DeadlineExceeded)) {
				return
			}
			_, _, _, err := readDelegatedGateCredential(caller, delegated.reader)
			var refusal *ProtocolError
			if errors.As(err, &refusal) && refusal.ErrorKind() == "worker_session_unavailable" {
				resultErr = err
			}
		}()
		bounded, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		stop := context.AfterFunc(authority, cancel)
		defer stop()
		ctx = bounded
		// The wrapper's preflight frame contains only ordinary fields.
		data, err = prepareStdioRequest(ctx, req, credential)
		if err != nil {
			return nil, err
		}
	}
	// Early cancellation must not wait on diagnosticRedactor's state mutex.
	childEnv, admissionErr := t.cmdEnvironment(ctx)
	if admissionErr != nil {
		return nil, admissionErr
	}
	redactor, admissionErr := t.admitDiagnosticInventory(requestSecretValues(req, append(os.Environ(), childEnv...), credential))
	if admissionErr != nil {
		return nil, admissionErr
	}
	ingress := delegated == nil
	defer func() {
		if ingress {
			response, resultErr = sanitizePluginIngress(t.diagnosticInventory.Matcher(), response, resultErr)
		}
		if credential != nil && resultErr == nil && response != nil && redaction.ValidateGenerated(redaction.New(credential.Token()), string(response.Result)) != nil {
			response, resultErr = nil, &ProtocolError{Code: "INVALID_RESULT", Message: "gate result contains a delegated credential"}
		}
	}()
	if data == nil {
		var err error
		data, err = prepareStdioRequest(ctx, req)
		if err != nil {
			return nil, err
		}
	}
	if err := t.writeMu.LockContext(ctx); err != nil {
		return nil, err
	}
	writing := true
	defer func() {
		if writing {
			t.writeMu.Unlock()
		}
	}()
	if err := t.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	if hasPrivateDiagnostics(ctx) {
		t.privateDiagnostics = true
		t.discardDiagnosticStreamsLocked()
	}
	// Use the same combined snapshot for diagnostics created during this request.
	t.stderrRedactor = redactor
	t.inventoryProvider = t.diagnosticInventory.Matcher
	for _, stream := range t.progressStreams {
		stream.sanitizer.UpdateMatcher(redactor)
	}
	if t.stderrStream != nil {
		t.stderrStream.sanitizer.UpdateMatcher(redactor)
	}
	if t.fallbackStream != nil {
		t.fallbackStream.sanitizer.UpdateMatcher(redactor)
	}
	if err := t.sendStateErrorLocked(); err != nil {
		t.mu.Unlock()
		return nil, err
	}
	ch := make(chan *Response, 1)
	t.pending[req.RequestID] = ch
	if fn := ProgressFromContext(ctx); fn != nil {
		t.progressCallbacks[req.RequestID] = fn
	}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.finishProgressLocked(req.RequestID)
		delete(t.pending, req.RequestID)
		delete(t.progressCallbacks, req.RequestID)
		t.mu.Unlock()
		t.drainDiagnostics()
	}()
	if delegated != nil {
		if delegated.validate != nil {
			if err := delegated.validate(); err != nil {
				return nil, err
			}
		}
		current, _, _, err := readDelegatedGateCredential(ctx, delegated.reader)
		if err != nil {
			return nil, err
		}
		if current.TaskID() != credential.TaskID() || current.Token() != credential.Token() {
			return workerSessionUnavailable()
		}
	}
	ingress = true
	var err error
	torn, err := t.writeStdinLocked(ctx, data)
	// A full or torn frame may have reached the child; only a zero-byte refusal
	// attributable solely to the request's own cancellation leaves it untouched.
	writeMayHaveReachedChild = err == nil || torn
	if err != nil {
		if torn {
			t.abortStdio("plugin stdin frame could not be completed")
		}
		return nil, fmt.Errorf("writing to plugin stdin: %w", err)
	}
	t.writeMu.Unlock()
	writing = false
	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp, nil
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			if t.onDeadlineWait != nil {
				t.onDeadlineWait()
			}
			// Preserve a completed answer when deadline and response are both ready.
			// Errors retain this arm's existing crash/deadline classification.
			select {
			case resp := <-ch:
				if resp != nil && resp.Type == TypeResponse && resp.RequestID == req.RequestID && resp.Error == nil {
					return resp, nil
				}
			default:
			}
		}
		t.mu.Lock()
		exited, waitDone := t.exited, t.waitDone
		var proc *os.Process
		if t.cmd != nil {
			proc = t.cmd.Process
		}
		t.mu.Unlock()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && t.deadlineMeansCrash(exited, waitDone, proc) {
			return nil, &ProtocolError{Code: ProtocolCodePluginCrashed, Message: "plugin process exited unexpectedly"}
		}
		return nil, ctx.Err()
	}
}

func (t *StdioTransport) sendStateErrorLocked() error {
	if t.terminalErr != nil {
		return t.terminalErr
	}
	if t.closed {
		return ErrTransportClosed
	}
	if t.exited || t.cmd != nil && t.cmd.Process != nil && !processAlive(t.cmd.Process) {
		return &ProtocolError{Code: ProtocolCodePluginCrashed, Message: "plugin process exited unexpectedly"}
	}
	return nil
}

func (t *StdioTransport) cmdEnvironment(ctx context.Context) ([]string, error) {
	if err := t.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer t.mu.Unlock()
	if t.cmd == nil {
		return nil, nil
	}
	return append([]string(nil), t.cmd.Env...), nil
}
