package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin/initdiag"
)

const (
	protocolVersion      = transport.ProtocolVersion
	handshakeTimeout     = transport.DefaultHandshakeTimeout
	shutdownTimeout      = transport.DefaultShutdownTimeout
	terminateGracePeriod = transport.DefaultTerminateGracePeriod
)

var hostPersistent atomic.Bool

// DeclareHostPersistent declares the process lifetime described by
// transport.CapHostPersistent for all subsequent plugin handshakes, including
// crash recovery. Call before booting plugins. The declaration is process-wide
// and irreversible; repeated calls are harmless.
func DeclareHostPersistent() {
	hostPersistent.Store(true)
}

// Handshake performs the init handshake with a stdio plugin.
// It sends an InitMessage and waits for an InitResponse.
func Handshake(t *StdioTransport, logger *slog.Logger) (*InitResponse, error) {
	return ExchangeHandshake(t, logger, handshakeTimeout)
}

// ExchangeHandshake performs the init handshake with an explicit exchange
// timeout. It validates protocol compatibility through the shared stdio
// transport negotiation contract. Callers must not run the read loop
// concurrently with the handshake. Timeout retires the transport and joins the
// reader; callers must not start its read loop afterward.
func ExchangeHandshake(t *StdioTransport, logger *slog.Logger, timeout time.Duration) (*InitResponse, error) {
	return exchangeHandshakeContext(context.Background(), t, logger, timeout)
}

func exchangeHandshakeContext(ctx context.Context, t *StdioTransport, logger *slog.Logger, timeout time.Duration) (*InitResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if logger == nil {
		logger = slog.Default()
	}

	initMsg := InitMessage{
		Type:            TypeInit,
		ProtocolVersion: transport.ProtocolVersion,
		Capabilities:    transport.DefaultHostCapabilities(),
	}

	if hostPersistent.Load() {
		initMsg.Capabilities[transport.CapHostPersistent] = true
	}

	var frame bytes.Buffer
	if err := transport.NewWriter(&frame).WriteFrame(initMsg); err != nil {
		return nil, fmt.Errorf("marshaling init message: %w", err)
	}

	if err := t.writeControlFrame(ctx, frame.Bytes()); err != nil {
		if isPluginCrash(err) || (t.cmd != nil && t.cmd.Process != nil && !processAlive(t.cmd.Process)) {
			return nil, fmt.Errorf("plugin exited during handshake: %w", ErrPluginEOF)
		}
		return nil, fmt.Errorf("sending init message: %w", err)
	}

	response, err := readInitResponseContext(ctx, t, logger, timeout)
	if err == nil {
		t.delegatedGateSupport.Store(response.DelegatedGateCredentialV1)
		t.runtimeContextSupport.Store(transport.SupportsRuntimeContext(initMsg.ProtocolVersion, response.ProtocolVersion))
	}
	return response, err
}

// readInitResponse consumes and validates the handshake response. Keeping the
// read phase separate lets tests force process reaping before the first read.
// Like ExchangeHandshake, it must not run concurrently with the read loop.
func readInitResponse(t *StdioTransport, logger *slog.Logger, timeout time.Duration) (*InitResponse, error) {
	return readInitResponseContext(context.Background(), t, logger, timeout)
}

func readInitResponseContext(ctx context.Context, t *StdioTransport, logger *slog.Logger, timeout time.Duration) (response *InitResponse, resultErr error) {
	if logger == nil {
		logger = slog.Default()
	}
	redactor := t.diagnosticRedactor()
	defer func() { _, resultErr = sanitizePluginIngress(redactor, nil, resultErr) }()
	logger = slog.New(&secretLogHandler{next: logger.Handler(), redactor: redactor})
	// Wait for init_response with timeout.
	type readResult struct {
		line []byte
		err  error
	}
	done := make(chan struct{})
	defer close(done)
	respCh := make(chan readResult, 1)
	sendResult := func(result readResult) {
		select {
		case respCh <- result:
		case <-done:
		}
	}
	readerDone := make(chan struct{})
	defer func() { <-readerDone }()
	go func() {
		defer close(readerDone)
		line, err := t.reader.ReadFrame()
		sendResult(readResult{line: line, err: err})
	}()

	responseStarted := time.Now()
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case result := <-respCh:
		if result.err != nil {
			var size *transport.FrameSizeError
			if errors.As(result.err, &size) {
				return nil, frameSizeProtocolError(size, "response")
			}
			if isEOFLikeReadError(result.err) {
				return nil, fmt.Errorf("plugin exited during handshake: %w", ErrPluginEOF)
			}
			return nil, fmt.Errorf("reading init response: %w", result.err)
		}

		var env MessageEnvelope
		if err := json.Unmarshal(result.line, &env); err != nil {
			return nil, fmt.Errorf("parsing init response: %w", err)
		}
		if env.Type != TypeInitResponse {
			return nil, fmt.Errorf("expected init_response, got %q", env.Type)
		}

		var resp InitResponse
		if err := json.Unmarshal(result.line, &resp); err != nil {
			return nil, fmt.Errorf("parsing init response body: %w", err)
		}

		outcome := transport.Negotiate(transport.ProtocolVersion, resp.ProtocolVersion)
		if !outcome.Compatible {
			return nil, fmt.Errorf("%w: host=%q plugin=%q: %w", ErrVersionMismatch, transport.ProtocolVersion, resp.ProtocolVersion, outcome.Err)
		}
		if outcome.Warning != "" {
			logger.Warn("plugin protocol negotiation warning",
				"warning", outcome.Warning,
				"plugin", resp.Name,
			)
		}

		return &resp, nil
	case <-ctx.Done():
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.abortStdio("plugin init handshake cancelled")
			return nil, ctx.Err()
		}
	case <-timer.C:
	}
	t.mu.Lock()
	var snapshot initdiag.Snapshot
	if t.initDiagnostics != nil {
		snapshot = t.initDiagnostics.Snapshot()
	} else {
		snapshot = initdiag.NewCollector(responseStarted, nil).Snapshot()
	}
	t.mu.Unlock()
	logger.Error("plugin init handshake timed out",
		"plugin", t.pluginName, "init_phase", snapshot.Phase, "init_phase_elapsed_ms", snapshot.ElapsedMS,
		"init_phase_timings", snapshot.Timings, "timeout", timeout,
		"handshake_elapsed_ms", float64(time.Since(responseStarted))/float64(time.Millisecond),
		"process_elapsed_ms", snapshot.ProcessElapsedMS, "init_phase_state", snapshot.State,
		"init_phase_elapsed_source", snapshot.ElapsedSource, "progress_age_ms", snapshot.ProgressAgeMS,
		"diagnostics_truncated", snapshot.Truncated, "diagnostics_dropped", snapshot.Dropped)
	// Close the transport so the reader goroutine blocked on ReadFrame()
	// unblocks (ReadFrame returns once stdout closes) instead of leaking for the
	// lifetime of the process. A timed-out handshake means the transport is
	// unusable anyway.
	t.abortStdio("plugin init handshake timed out")
	return nil, fmt.Errorf("%w: init_phase=%s init_phase_elapsed_ms=%.3f timeout=%s", ErrHandshakeTimeout, snapshot.Phase, snapshot.ElapsedMS, timeout)
}

func isEOFLikeReadError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, os.ErrClosed) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "file already closed") || strings.Contains(msg, "use of closed file")
}

// GracefulShutdown sends a shutdown message and waits for the process to exit.
// If the process doesn't exit within shutdownTimeout, it is killed.
func GracefulShutdown(t *StdioTransport) error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	t.mu.Lock()
	retired := t.terminalErr != nil
	t.mu.Unlock()
	if retired {
		return nil
	}
	if t.cmd == nil || t.cmd.Process == nil {
		if t.stdin != nil {
			_ = t.stdin.Close()
		}
		return nil
	}
	t.startReaper()
	t.mu.Lock()
	waitDone := t.waitDone
	t.mu.Unlock()
	defer func() {
		// The read loop drains before waitDone. Without a read loop (including
		// handshake timeout), teardown owns closing the reader and unblocking
		// any handshake goroutine still in Scan.
		select {
		case <-waitDone:
			t.closeStdout()
		default:
			// A hard kill can return before the reaper finishes. Keep shutdown
			// bounded while leaving the reader open until that drain completes.
			go func() {
				<-waitDone
				t.closeStdout()
			}()
		}
	}()

	waitErr := func() error {
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.waitErr
	}

	select {
	case <-waitDone:
		return nil
	default:
	}

	shutdownDelivered := false
	shutdown := ShutdownMessage{Type: TypeShutdown}
	var frame bytes.Buffer
	encodeErr := transport.NewWriter(&frame).WriteFrame(shutdown)
	if t.stdin != nil {
		if encodeErr == nil {
			shutdownDelivered = t.writeControlFrame(ctx, frame.Bytes()) == nil
		}
		_ = t.stdin.Close()
	}

	select {
	case <-waitDone:
		if !shutdownDelivered {
			return nil
		}
		return waitErr()
	case <-ctx.Done():
		// Ask the process to terminate before falling back to a hard kill.
		if t.cmd.Process != nil {
			_ = t.cmd.Process.Signal(terminateSignal)
			select {
			case <-waitDone:
				return waitErr()
			case <-time.After(terminateGracePeriod):
			}
			_ = t.cmd.Process.Kill()
		}
		return fmt.Errorf("plugin did not exit within %s, killed", shutdownTimeout)
	}
}
