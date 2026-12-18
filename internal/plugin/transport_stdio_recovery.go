package plugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	coretransport "wefthq.dev/weft/core/plugin/transport"
)

// RecoveryConfig holds timeout and restart configuration for stdio transports.
type RecoveryConfig struct {
	// RequestTimeout is the per-request backstop. DefaultRecoveryConfig
	// supplies the host default and RecoveryRequestTimeout derives a plugin's
	// value from its declared tool timeouts; a zero value falls back inside
	// NewRecoverableTransport.
	RequestTimeout time.Duration
	MaxRestarts    int           // max restart attempts (default 3)
	BaseDelay      time.Duration // base delay for exponential backoff (default 1s)
	FailedCooldown time.Duration // delay before a latched-failed plugin is re-attempted (default 30s)
	Logger         *slog.Logger
}

// DefaultRecoveryConfig returns sensible defaults.
func DefaultRecoveryConfig() RecoveryConfig {
	return RecoveryConfig{
		RequestTimeout: 10 * time.Minute,
		MaxRestarts:    3,
		BaseDelay:      1 * time.Second,
		Logger:         slog.Default(),
	}
}

// recoveryRequestGrace is the margin added to a plugin's largest declared tool
// timeout when deriving its per-request plugin backstop, so the transport
// envelope stays a little wider than the slowest tool it is asked to serve.
const recoveryRequestGrace = coretransport.RequestGrace

// RecoveryRequestTimeout derives a plugin's per-request stdio/HTTP backstop from
// its manifest: the largest declared tool timeout plus a 60s grace margin,
// floored at DefaultRecoveryConfig().RequestTimeout. A plugin that declares no
// tool timeouts — or only unparsable or non-positive ones — keeps the floor.
//
// The backstop is only an outer bound: stdio recovery and HTTP requests wrap the
// caller's context in it, so a shorter caller deadline still cancels first.
//
// The floor is read from DefaultRecoveryConfig so the default lives in exactly
// one place. Unparsable and non-positive values are treated as "not declared",
// matching the other tool-timeout consumers (internal/mcp,
// internal/cli/pluginproxy, internal/app), which ignore parse errors.
func RecoveryRequestTimeout(m *Manifest) time.Duration {
	floor := DefaultRecoveryConfig().RequestTimeout
	if m == nil || m.Bundle == nil {
		return floor
	}
	var maxDeclared time.Duration
	for _, tool := range m.Bundle.Tools {
		if tool.Timeout == "" {
			continue
		}
		d, err := time.ParseDuration(tool.Timeout)
		if err != nil || d <= 0 {
			continue
		}
		if d > maxDeclared {
			maxDeclared = d
		}
	}
	if derived := maxDeclared + recoveryRequestGrace; derived > floor {
		return derived
	}
	return floor
}

// RecoverableTransport wraps a StdioTransport with timeout and crash recovery.
type RecoverableTransport struct {
	requestAdmission   func(*Request) error
	mu                 transportMutex
	binary             string
	args               []string
	config             RecoveryConfig
	env                map[string]string
	blockedEnv         []string
	envMode            PluginEnvMode
	transport          *StdioTransport
	restartCount       int
	failed             bool
	failedAt           time.Time
	activeRequests     int32 // atomic; incremented in Send before the underlying call
	privateDiagnostics bool
	// timeoutContext is an instance-local clock seam; nil uses the real clock.
	timeoutContext func(context.Context, time.Duration) (context.Context, context.CancelFunc)
}

// NewRecoverableTransport creates a RecoverableTransport.
func NewRecoverableTransport(binary string, config RecoveryConfig, args ...string) *RecoverableTransport {
	if config.RequestTimeout == 0 {
		config.RequestTimeout = 120 * time.Second
	}
	if config.MaxRestarts == 0 {
		config.MaxRestarts = 3
	}
	if config.BaseDelay == 0 {
		config.BaseDelay = 1 * time.Second
	}
	if config.FailedCooldown == 0 {
		config.FailedCooldown = 30 * time.Second
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	return &RecoverableTransport{
		binary:  binary,
		args:    args,
		config:  config,
		env:     make(map[string]string),
		envMode: ResolvePluginEnvMode(),
	}
}

// SetEnv sets an environment variable on future plugin subprocesses.
func (rt *RecoverableTransport) SetEnv(key, value string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	rt.env[key] = value
	if rt.transport != nil {
		rt.transport.SetEnv(key, value)
	}
}

// UnsetEnv blocks an environment variable from being inherited by future
// plugin subprocesses. The key is recorded so subsequent restarts also strip
// the variable. See StdioTransport.UnsetEnv for the rationale.
func (rt *RecoverableTransport) UnsetEnv(key string) {
	if key == "" {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()

	for _, existing := range rt.blockedEnv {
		if existing == key {
			if rt.transport != nil {
				rt.transport.UnsetEnv(key)
			}
			return
		}
	}
	rt.blockedEnv = append(rt.blockedEnv, key)
	if rt.transport != nil {
		rt.transport.UnsetEnv(key)
	}
}

// Start ensures the underlying plugin subprocess is running.
func (rt *RecoverableTransport) Start() error {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	if rt.transport != nil {
		return nil
	}
	if err := rt.startLocked(); err != nil {
		return err
	}
	rt.transport.StartReadLoop()
	return nil
}

// StartForHandshake starts the subprocess without beginning the read loop.
// Callers can perform the init handshake directly on CurrentTransport().
func (rt *RecoverableTransport) StartForHandshake() error {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	if rt.transport != nil {
		return nil
	}
	return rt.startLocked()
}

// Send sends a request with timeout. Active command crashes fail without restart.
func (rt *RecoverableTransport) Send(ctx context.Context, req *Request) (*Response, error) {
	return rt.send(ctx, req, nil)
}

func (rt *RecoverableTransport) sendDelegatedGate(ctx context.Context, req *Request, reader coretransport.GateCredentialReader, validate func() error) (*Response, error) {
	return rt.send(ctx, req, &delegatedGateSend{reader: reader, validate: validate})
}

func (rt *RecoverableTransport) send(ctx context.Context, req *Request, delegated *delegatedGateSend) (*Response, error) {
	if rt.requestAdmission != nil {
		if err := rt.requestAdmission(req); err != nil {
			return nil, err
		}
	}
	// Increment before acquiring the mutex so heartbeat sees active > 0
	// as soon as Send is entered, not just after the underlying transport's
	// own counter is incremented.
	atomic.AddInt32(&rt.activeRequests, 1)
	defer atomic.AddInt32(&rt.activeRequests, -1)
	private := hasPrivateDiagnostics(ctx)

	requestTimeout, declared := requestLimit(ctx, req, rt.config.RequestTimeout)
	timeoutContext := rt.timeoutContext
	if timeoutContext == nil {
		timeoutContext = context.WithTimeout
	}
	timeoutCtx, cancel := timeoutContext(ctx, requestTimeout)
	defer cancel()
	// Preflight the ordinary frame before wrapper admission. The child
	// encodes the negotiated context after its handshake.
	runtimeContext := req.RuntimeContext
	req.RuntimeContext = nil
	data, err := prepareStdioRequest(timeoutCtx, req)
	req.RuntimeContext = runtimeContext
	if req.RuntimeContext != nil {
		data = nil
	}
	if err != nil {
		return nil, err
	}
	if err := rt.mu.LockContext(timeoutCtx); err != nil {
		return nil, requestError(ctx, timeoutCtx, err, requestTimeout, declared)
	}
	if private {
		rt.privateDiagnostics = true
	}
	if rt.failed {
		if time.Since(rt.failedAt) >= rt.config.FailedCooldown {
			rt.config.Logger.Info("plugin failure cooldown elapsed - reattempting start", "binary", rt.binary)
			if err := rt.startAndHandshakeContextLocked(timeoutCtx); err != nil {
				rt.failedAt = time.Now()
				rt.mu.Unlock()
				if timeoutCtx.Err() != nil {
					return nil, requestError(ctx, timeoutCtx, timeoutCtx.Err(), requestTimeout, declared)
				}
				return nil, &ProtocolError{Code: "PLUGIN_CRASHED", Message: fmt.Sprintf("plugin restart after cooldown failed: %v", err)}
			}
			// startAndHandshakeLocked cleared failed and reset the budget; fall through.
		} else {
			maxRestarts := rt.config.MaxRestarts
			rt.mu.Unlock()
			return nil, &ProtocolError{
				Code:    "PLUGIN_CRASHED",
				Message: fmt.Sprintf("plugin has crashed after %d restart attempts", maxRestarts),
			}
		}
	}

	if rt.transport == nil {
		if err := rt.startLocked(); err != nil {
			rt.mu.Unlock()
			return nil, err
		}
		rt.transport.StartReadLoop()
	}
	transport := rt.transport
	rt.mu.Unlock()

	resp, err := transport.sendPrepared(timeoutCtx, req, data, delegated)
	if err != nil {
		// A completed admission refusal keeps its identity even if the
		// wrapper's deadline expired concurrently.
		var pe *ProtocolError
		if errors.As(err, &pe) && (pe.Code == coretransport.ProtocolCodeFrameTooLarge || pe.ErrorKind() == "worker_session_unavailable") {
			return nil, err
		}
		// A confirmed plugin crash wins over a coincidental deadline. The
		// underlying StdioTransport.Send can now classify the request-deadline
		// path as PLUGIN_CRASHED (deadlineMeansCrash gates on the read-loop
		// exited flag / reaper signal) when the plugin died but its crash-failover
		// goroutine was starved past the request timeout. In that exact race
		// timeoutCtx.Err() is DeadlineExceeded AND err is a PLUGIN_CRASHED
		// ProtocolError; checking isPluginCrash FIRST routes it to the crash
		// handler instead of masking it as a TIMEOUT. A genuinely slow-but-alive
		// plugin returns ctx.Err() (a context error, not a ProtocolError), so
		// isPluginCrash is false and it correctly falls through to the TIMEOUT
		// branch below.
		if isPluginCrash(err) {
			return rt.handleCrash(timeoutCtx, transport)
		}

		return nil, requestError(ctx, timeoutCtx, err, requestTimeout, declared)
	}

	return resp, nil
}

// Listen delegates to the underlying transport.
func (rt *RecoverableTransport) Listen(ctx context.Context) <-chan Message {
	rt.mu.Lock()
	transport := rt.transport
	rt.mu.Unlock()

	if transport != nil {
		return transport.Listen(ctx)
	}
	ch := make(chan Message)
	close(ch)
	return ch
}

// Close shuts down the underlying transport.
func (rt *RecoverableTransport) Close() error {
	rt.mu.Lock()
	transport := rt.transport
	rt.mu.Unlock()

	if transport != nil {
		return transport.Close()
	}
	return nil
}

func (rt *RecoverableTransport) start() error {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	return rt.startLocked()
}

// startLocked starts a new subprocess and records it as the current transport.
// rt.mu must be held by the caller.
func (rt *RecoverableTransport) startLocked() error {
	if rt.transport != nil {
		_ = rt.transport.Close()
	}
	transport := NewStdioTransportWithMode(rt.binary, filepath.Base(rt.binary), rt.envMode, rt.args...)
	transport.requestAdmission = rt.requestAdmission
	if rt.privateDiagnostics {
		transport.EnablePrivateDiagnostics()
	}
	for k, v := range rt.env {
		transport.SetEnv(k, v)
	}
	// Apply blocked-env removals after SetEnv so the strip wins regardless
	// of inherited or just-added entries.
	for _, k := range rt.blockedEnv {
		transport.UnsetEnv(k)
	}
	if err := transport.Start(); err != nil {
		rt.transport = nil
		return err
	}
	rt.transport = transport
	return nil
}

// latchFailedLocked marks the plugin failed, records the latch time, and
// detaches the current transport so the caller can reap the child outside
// the lock. rt.mu must be held.
func (rt *RecoverableTransport) latchFailedLocked() *StdioTransport {
	rt.failed = true
	rt.failedAt = time.Now()
	t := rt.transport
	rt.transport = nil
	return t
}

// startAndHandshakeLocked spawns a fresh child, performs the init handshake,
// and starts the read loop. On handshake failure the child is closed and the
// transport cleared. On success the restart budget resets: a plugin that
// handshakes and reports ready is healthy by definition. rt.mu must be held.
func (rt *RecoverableTransport) startAndHandshakeLocked() error {
	return rt.startAndHandshakeContextLocked(context.Background())
}

func (rt *RecoverableTransport) startAndHandshakeContextLocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := rt.startLocked(); err != nil {
		return err
	}
	resp, err := exchangeHandshakeContext(ctx, rt.transport, rt.config.Logger, handshakeTimeout)
	if err != nil {
		if ctx.Err() != nil {
			rt.transport.abortStdio("plugin startup cancelled")
		} else {
			_ = rt.transport.Close()
		}
		rt.transport = nil
		return fmt.Errorf("plugin restart handshake failed: %w", err)
	}
	rt.config.Logger.Debug("plugin restart handshake succeeded",
		"plugin", resp.Name,
	)
	rt.transport.StartReadLoop()
	rt.restartCount = 0
	rt.failed = false
	return nil
}

// CurrentTransport returns the active stdio transport for handshake/diagnostics.
func (rt *RecoverableTransport) CurrentTransport() *StdioTransport {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	return rt.transport
}

// StartReadLoop begins the response dispatch loop on the active subprocess.
func (rt *RecoverableTransport) StartReadLoop() {
	rt.mu.Lock()
	transport := rt.transport
	rt.mu.Unlock()

	if transport != nil {
		transport.StartReadLoop()
	}
}

// Stderr returns buffered stderr from the active subprocess, if any.
func (rt *RecoverableTransport) Stderr() []byte {
	rt.mu.Lock()
	transport := rt.transport
	rt.mu.Unlock()

	if transport == nil {
		return nil
	}
	return transport.Stderr()
}

// ActiveRequests returns the number of in-flight requests. The counter is
// maintained on the wrapper itself (not delegated to the current subprocess
// transport) so the heartbeat monitor sees active > 0 for the full duration of
// RecoverableTransport.Send, including the window before the underlying
// transport increments its own counter.
func (rt *RecoverableTransport) ActiveRequests() int32 {
	return atomic.LoadInt32(&rt.activeRequests)
}

func (rt *RecoverableTransport) markFailed() {
	rt.mu.Lock()
	old := rt.latchFailedLocked()
	rt.mu.Unlock()

	if old != nil {
		_ = old.Close()
	}
}

func (rt *RecoverableTransport) restartIdle() error {
	rt.mu.Lock()

	if rt.failed {
		rt.mu.Unlock()
		return fmt.Errorf("plugin permanently failed")
	}
	if rt.restartCount >= rt.config.MaxRestarts {
		old := rt.latchFailedLocked()
		rt.mu.Unlock()
		if old != nil {
			_ = old.Close()
		}
		return fmt.Errorf("max restarts (%d) exceeded", rt.config.MaxRestarts)
	}
	rt.restartCount++

	if err := rt.startAndHandshakeLocked(); err != nil {
		if rt.restartCount >= rt.config.MaxRestarts {
			old := rt.latchFailedLocked()
			rt.mu.Unlock()
			if old != nil {
				_ = old.Close()
			}
		} else {
			rt.mu.Unlock()
		}
		return err
	}
	rt.mu.Unlock()
	return nil
}

func (rt *RecoverableTransport) handleCrash(_ context.Context, observed *StdioTransport) (*Response, error) {
	// Crash during active command dispatch must not restart. The idle-restart
	// path is OnPluginUnhealthy, called by the heartbeat seam.
	// Retirement cannot depend on the failed request's lifetime. It also stops
	// reuse while another owner holds the wrapper's lifecycle lock.
	observed.abortStdio("plugin stream failed during active command")
	// Never make a cancelled caller wait for startup/handshake under rt.mu.
	// If held, its owner applies this coalesced state-only action before unlock;
	// no request context or lock-waiting goroutine survives the handoff.
	rt.mu.runOrDefer(observed, func() {
		if rt.transport == observed {
			rt.latchFailedLocked()
		}
	})

	return nil, &ProtocolError{
		Code:    "PLUGIN_CRASHED",
		Message: "plugin process exited during active command - not restarting (idle-only restart policy)",
	}
}

func isPluginCrash(err error) bool {
	if pe, ok := err.(*ProtocolError); ok {
		return pe.Code == "PLUGIN_CRASHED"
	}
	// I/O errors indicate the plugin process has died.
	if errors.Is(err, syscall.EPIPE) || errors.Is(err, ErrTransportClosed) {
		return true
	}
	// An active crash can also race the WRITE to the plugin's stdin: the
	// process reaper closes the pipe FD before/while we write, surfacing as
	// os.ErrClosed ("file already closed") or io.EOF rather than EPIPE —
	// depending on which side of the race wins. Mirror the read-path
	// normalization (handshake.go isEOFLikeReadError) so an active crash maps
	// deterministically to PLUGIN_CRASHED regardless of read-vs-write timing.
	// Without this, "writing to plugin stdin: write |1: file already closed"
	// escapes as a raw error and TestRecoverable_ActiveCrashDoesNotBackoff
	// flakes under load.
	if isEOFLikeReadError(err) {
		return true
	}
	return false
}

// requestError keeps caller cancellation distinct from the wrapper's backstop.
func requestError(caller, bounded context.Context, err error, limit time.Duration, declared bool) error {
	if (errors.Is(err, context.DeadlineExceeded) || bounded.Err() == context.DeadlineExceeded) && caller.Err() == nil {
		deadline, boundedDeadline := bounded.Deadline()
		callerDeadline, callerBounded := caller.Deadline()
		if !callerBounded || boundedDeadline && deadline.Before(callerDeadline) {
			if declared && (bounded.Err() == context.DeadlineExceeded || boundedDeadline && !time.Now().Before(deadline)) {
				return declaredDeadline(limit)
			}
			return &ProtocolError{Code: "TIMEOUT", Message: fmt.Sprintf("request timed out after %s", limit)}
		}
	}
	return err
}
