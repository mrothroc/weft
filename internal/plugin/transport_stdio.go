package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"wefthq.dev/weft/internal/redaction"

	"wefthq.dev/weft/core/execproc"
	coreplugin "wefthq.dev/weft/core/plugin"
	coretransport "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/plugin/initdiag"
)

// ErrTransportClosed is returned when Send is called on a closed transport.
var ErrTransportClosed = errors.New("transport is closed")

// maxCapturedStderrBytes caps the captured plugin stderr retained for crash
// diagnostics. The capture is a ring buffer that retains the MOST RECENT bytes
// up to this cap and evicts the oldest — for crash diagnostics the last thing a
// plugin printed before dying (the panic/fatal line) is the most useful, so a
// newest-wins policy beats the earlier append-then-drop (oldest-wins) one.
const maxCapturedStderrBytes = 64 * 1024

const (
	maxPluginStderrLineBytes   = 64 * 1024
	stderrLineTruncationFormat = " [weft: stderr line truncated: %d bytes dropped]"
)

// StdioTransport communicates with a plugin binary over stdin/stdout
// using line-delimited JSON.
type StdioTransport struct {
	requestAdmission func(*Request) error
	lifetime         *os.File // host-only writer; never inherited by a child
	cmd              *exec.Cmd
	stdin            io.WriteCloser
	stdout           *os.File // host-owned: cmd.Wait must not discard unread handshake bytes
	reader           *coretransport.Reader
	stderr           io.ReadCloser

	mu                   transportMutex
	writeMu              transportMutex
	terminalErr          *ProtocolError
	pending              map[string]chan *Response
	progressCallbacks    map[string]ProgressFunc
	closed               bool
	exited               bool
	readLoopStarted      bool
	pluginName           string
	activeRequests       int32
	delegatedGateSupport atomic.Bool
	reapOnce             sync.Once
	stderrBuf            []byte
	initDiagnostics      *initdiag.Collector
	stderrDone           chan struct{}
	stdoutDone           chan struct{}
	waitDone             chan struct{}
	waitErr              error
	stderrRedactor       *secretValueRedactor
	inventoryProvider    func() *redaction.Matcher
	diagnosticInventory  redaction.Inventory
	stderrRedactorSet    bool
	privateDiagnostics   bool
	progressStreams      map[string]*diagnosticStream
	fallbackStream       *diagnosticStream
	stderrStream         *diagnosticStream
	diagnosticQueue      []sanitizedDiagnostic
	diagnosticDraining   bool

	runtimeContextSupport atomic.Bool

	// onDeadlineWait is an instance-local test barrier on the deadline path only.
	onDeadlineWait func()

	// envMode selects how cmd.Env is constructed when first initialised.
	// Defaults to EnvModeEnforce (fail-closed, allowlisted ambient env only).
	envMode PluginEnvMode
	// baseEnvDone guards the one-time audit + base-env construction so repeated
	// SetEnv/UnsetEnv calls do not re-audit or rebuild the base.
	baseEnvDone bool
}

// NewStdioTransport creates a StdioTransport that will spawn the given binary.
// It resolves the plugin env mode from WEFT_PLUGIN_ENV_MODE.
func NewStdioTransport(binary string, args ...string) *StdioTransport {
	return NewStdioTransportNamed(binary, filepath.Base(binary), args...)
}

// NewStdioTransportNamed creates a StdioTransport with an explicit plugin name
// for diagnostics. It resolves the plugin env mode from WEFT_PLUGIN_ENV_MODE.
func NewStdioTransportNamed(binary, pluginName string, args ...string) *StdioTransport {
	return NewStdioTransportWithMode(binary, pluginName, ResolvePluginEnvMode(), args...)
}

// NewStdioTransportWithMode creates a StdioTransport with an explicit plugin
// name and an explicit env mode. Used by RecoverableTransport so a restarted
// subprocess reconstructs the identical env-construction policy.
func NewStdioTransportWithMode(binary, pluginName string, mode PluginEnvMode, args ...string) *StdioTransport {
	return &StdioTransport{
		cmd:               exec.Command(binary, args...),
		pluginName:        pluginName,
		pending:           make(map[string]chan *Response),
		progressCallbacks: make(map[string]ProgressFunc),
		envMode:           mode,
	}
}

// SetEnv sets an environment variable on the child process. Must be called
// before Start(). If cmd.Env is nil (inheriting parent env), it is initialised
// from the clean base first so that existing variables are preserved. Taking the
// transport mutex keeps cmd.Env / baseEnvDone consistent with Start(), which
// reads cmd.Env under the same lock; a SetEnv racing Start() can therefore not
// start the child before the env mutation lands. Mutating env after the process
// has started has no effect on the already-spawned child and is logged.
func (t *StdioTransport) SetEnv(key, value string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stdin != nil {
		slog.Warn("SetEnv called after plugin start; ignored (no effect on running child)",
			slog.String("plugin", t.pluginName), slog.String("key", key))
		return
	}
	if t.cmd.Env == nil {
		t.cmd.Env = t.baseEnvLocked()
	}
	// Replace any existing entries for key so a variable is not set twice (the
	// last value wins for exec, but a single authoritative entry is clearer and
	// avoids unbounded growth when SetEnv is called repeatedly for the same key).
	t.cmd.Env = append(removeEnvKey(t.cmd.Env, key), key+"="+value)
}

// UnsetEnv removes an environment variable from the child process environment.
// Must be called before Start(). If cmd.Env is nil (inheriting parent env), it
// is initialised from os.Environ() first so that existing variables are
// preserved (minus the removed key). Used to enforce credential scoping:
// without this, a child stdio process that inherits os.Environ() would receive
// the operator's WEFT_API_TOKEN even when its manifest does not declare
// consumes_credentials.
func (t *StdioTransport) UnsetEnv(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stdin != nil {
		slog.Warn("UnsetEnv called after plugin start; ignored (no effect on running child)",
			slog.String("plugin", t.pluginName), slog.String("key", key))
		return
	}
	if t.cmd.Env == nil {
		t.cmd.Env = t.baseEnvLocked()
	}
	t.cmd.Env = removeEnvKey(t.cmd.Env, key)
}

// baseEnvLocked returns the base environment slice the child process starts
// from, before any host-injected keys (SetEnv) or blocked keys (UnsetEnv) are
// applied. The caller MUST hold t.mu. It is computed at most once per transport
// (guarded by baseEnvDone):
//
//   - EnvModeEnforce (default): returns only the PluginEnvAllowlist ∩ host env,
//     dropping all other ambient keys, and emits an audit record naming the
//     dropped keys.
//     Host-injected keys (neutral contract + declared credentials) are layered
//     on top by SetEnv afterwards, so they always reach the child regardless of
//     the allowlist.
//   - EnvModeObserve: opt-in escape hatch that returns the full host
//     os.Environ() unchanged and emits an audit record naming the ambient keys
//     that WOULD be dropped under enforcement.
func (t *StdioTransport) baseEnvLocked() []string {
	host := os.Environ()
	for _, key := range coreplugin.LeaseRootEnvKeys {
		host = removeEnvKey(host, key)
	}
	kept, dropped := filterEnvByAllowlist(host, PluginEnvAllowlistSet)
	if !t.baseEnvDone {
		t.baseEnvDone = true
		auditPluginEnv(t.pluginName, t.envMode, kept, dropped)
	}
	if t.envMode == EnvModeEnforce {
		// envModeVar is not in the allowlist, so enforce already excludes it.
		return kept
	}
	// Observe mode strips the mode selector and reserved boot-policy key.
	// Only explicit transport injection may supply the boot policy.
	return removeEnvKey(removeEnvKey(host, envModeVar), StoreAbsentReadsEnvKey)
}

// removeEnvKey returns a NEW slice with all entries matching "key=..." filtered
// out; the input slice and its backing array are left unmodified (no in-place
// compaction), so callers that retain the original — e.g. an os.Environ()
// snapshot reused for a second spawn — are never aliased into the filtered
// result. Matching is case-insensitive on Windows (where env keys are
// case-insensitive), so a credential strip of "WEFT_API_TOKEN" also removes a
// "weft_api_token" entry. On POSIX the comparison is exact.
func removeEnvKey(env []string, key string) []string {
	if key == "" {
		return env
	}
	wantKey := canonicalEnvKey(key)
	out := make([]string, 0, len(env))
	for _, kv := range env {
		i := strings.IndexByte(kv, '=')
		if i > 0 && canonicalEnvKey(kv[:i]) == wantKey {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// Start spawns the plugin binary and sets up pipes. It does NOT start the
// background read loop — call StartReadLoop after any handshake is complete.
// It is safe to call Start multiple times — subsequent calls are no-ops
// when the process is already running.
func (t *StdioTransport) Start() error {
	for attempt := 0; attempt < 16; attempt++ {
		t.mu.Lock()
		if t.stdin != nil {
			t.mu.Unlock()
			return nil
		}
		if t.cmd.Env == nil {
			t.cmd.Env = t.baseEnvLocked()
		}
		snapshot := append([]string(nil), t.cmd.Env...)
		t.mu.Unlock()
		matcher, err := t.admitDiagnosticInventory(redaction.EnvValues(append(os.Environ(), snapshot...)))
		if err != nil {
			return err
		}
		t.mu.Lock()
		if !slices.Equal(snapshot, t.cmd.Env) {
			t.mu.Unlock()
			continue
		}
		return t.startAdmittedLocked(matcher)
	}
	return errors.New("plugin environment changed during admission")
}

// Admit through the shared authority before retaining the applicable union for
// this identifiable transport. Unrelated historical issuances never belonged
// to this stream and must not delay a progress frame on a coincidental prefix.
// Retain this transport's old environment/reference versions through Close.
func (t *StdioTransport) admitDiagnosticInventory(values []string) (*redaction.Matcher, error) {
	if err := redaction.Issued.Admit(values...); err != nil {
		return nil, err
	}
	if err := t.diagnosticInventory.Admit(values...); err != nil {
		return nil, err
	}
	return t.diagnosticInventory.Matcher(), nil
}

func (t *StdioTransport) startAdmittedLocked(matcher *redaction.Matcher) error {
	defer t.mu.Unlock()

	if t.stdin != nil {
		return nil // already started
	}
	t.exited = false
	t.stderrDone = make(chan struct{})
	t.stdoutDone = nil
	t.waitDone = make(chan struct{})
	t.waitErr = nil

	// Ensure the child env is constructed from the clean base even when no
	// SetEnv/UnsetEnv call ever ran. Without this, cmd.Env stays nil and Go's
	// exec inherits the full host environment, silently bypassing enforcement.
	// t.mu is held here (Start locks it), satisfying baseEnvLocked's contract.
	if t.cmd.Env == nil {
		t.cmd.Env = t.baseEnvLocked()
	}
	if err := validateInheritedTaskToken(); err != nil {
		return err
	}
	for _, entry := range t.cmd.Env {
		key, value, ok := strings.Cut(entry, "=")
		if ok && canonicalEnvKey(key) == canonicalEnvKey(coreplugin.TaskTokenEnvKey) {
			if err := coreplugin.ValidateTaskToken(value, "environment"); err != nil {
				return err
			}
		}
	}
	if !t.stderrRedactorSet {
		t.stderrRedactor = matcher
		t.stderrRedactorSet = true
	}
	t.inventoryProvider = t.diagnosticInventory.Matcher
	stderrRedactor := t.stderrRedactor

	if t.cmd.Stdin != nil {
		return fmt.Errorf("creating stdin pipe: stdin already set")
	}
	stdinReader, stdin, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("creating stdin pipe: %w", err)
	}
	defer func() { _ = stdinReader.Close() }()
	if _, err := probeStdinDeadline(stdin); err != nil {
		_ = stdin.Close()
		return err
	}
	t.cmd.Stdin = stdinReader

	// StdoutPipe lets cmd.Wait close the read end before the handshake has
	// consumed the child's final line. An *os.File assigned to Stdout remains
	// ours to close, so reaping cannot discard bytes still buffered in the pipe.
	stdout, stdoutWriter, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("creating stdout pipe: %w", err)
	}
	t.cmd.Stdout = stdoutWriter

	t.stderr, err = t.cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stdoutWriter.Close()
		return fmt.Errorf("creating stderr pipe: %w", err)
	}

	t.initDiagnostics = initdiag.NewCollector(time.Now(), nil)
	lifetime, afterStart, err := prepareStdioProcess(t.cmd)
	if err != nil {
		_ = stdin.Close()
		_ = t.stderr.Close()
		_ = stdout.Close()
		_ = stdoutWriter.Close()
		return fmt.Errorf("preparing plugin lifetime: %w", err)
	}
	t.lifetime = lifetime
	err = t.cmd.Start()
	afterStart()
	// Only the child may keep a writer open, otherwise the reader never sees EOF.
	_ = stdoutWriter.Close()
	if err != nil {
		_ = stdin.Close()
		_ = t.stderr.Close()
		_ = stdout.Close()
		t.closeLifetime()
		return fmt.Errorf("starting plugin binary: %w", err)
	}

	t.stdout = stdout
	t.reader = coretransport.NewReader(stdout)

	// Read stderr in background.
	stderr := t.stderr
	stderrDone := t.stderrDone
	go func() {
		defer close(stderrDone)
		defer t.finishDiagnostics(false, true)
		drainPluginStderr(stderr, func(line string) {
			t.observeStderr(line, stderrRedactor)
		})
	}()

	t.startReaperLocked()

	t.stdin = stdin
	return nil
}

// drainPluginStderr keeps a bounded prefix of each diagnostic line and reads
// through the remainder before delivering the line to the existing consumer.
func drainPluginStderr(stderr io.Reader, observe func(string)) {
	reader := bufio.NewReader(stderr)
	prefix := make([]byte, 0, maxPluginStderrLineBytes)
	var dropped int64
	var last byte
	for {
		part, err := reader.ReadSlice('\n')
		if err == nil {
			part = part[:len(part)-1]
		}
		if len(part) > 0 {
			last = part[len(part)-1]
			keep := min(len(part), cap(prefix)-len(prefix))
			prefix = append(prefix, part[:keep]...)
			dropped += int64(len(part) - keep)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err == nil || len(prefix) > 0 {
			// Match ScanLines for CRLF and an unterminated final line.
			if last == '\r' {
				if dropped > 0 {
					dropped--
				} else {
					prefix = prefix[:len(prefix)-1]
				}
			}
			line := string(prefix)
			if dropped > 0 {
				line += fmt.Sprintf(stderrLineTruncationFormat, dropped)
			}
			observe(line)
		}
		if err != nil {
			return
		}
		prefix, dropped, last = prefix[:0], 0, 0
	}
}

func (t *StdioTransport) diagnosticRedactor() *secretValueRedactor {
	t.mu.Lock()
	redactor := t.stderrRedactor
	t.mu.Unlock()
	if redactor == nil {
		return newSecretValueRedactor(os.Environ())
	}
	return redactor
}
func (t *StdioTransport) redactDiagnosticString(s string) string {
	return redactSecretValues(t.diagnosticRedactor(), s)
}

// StartWithTimeout starts the plugin process. cmd.Start itself is non-blocking,
// so startup timeout handling is reserved for future blocking startup work.
func (t *StdioTransport) StartWithTimeout(timeout time.Duration) error {
	_ = timeout
	return t.Start()
}

func (t *StdioTransport) startReaper() {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.startReaperLocked()
}

// startReaperLocked starts the process reaper. t.mu must be held by the caller.
func (t *StdioTransport) startReaperLocked() {
	if t.waitDone == nil {
		t.waitDone = make(chan struct{})
	}
	done := t.waitDone
	stderrDone := t.stderrDone
	stderr := t.stderr
	pluginName := t.pluginName
	var pid int
	if t.cmd != nil && t.cmd.Process != nil {
		pid = t.cmd.Process.Pid
	}

	go func() {
		t.reapOnce.Do(func() {
			if stderrDone != nil && waitPluginExitOrStderrDrain(pid, stderrDone) {
				if executor.AwaitStderrDrain(context.Background(), stderrDone, stderr, execproc.StdioWaitDelay) {
					slog.Warn("plugin stdio: stderr stayed open past the stdio wait delay and was closed unread",
						"plugin", pluginName)
				}
			}
			t.mu.Lock()
			stdoutDone := t.stdoutDone
			t.mu.Unlock()
			// A stdout drain exists only after StartReadLoop. Handshake failure
			// paths close the transport before starting it, so they must skip
			// this wait to avoid blocking forever on a reader that never runs.
			if stdoutDone != nil {
				<-stdoutDone
			}
			err := t.cmd.Wait()
			t.closeLifetime()
			t.mu.Lock()
			t.waitErr = err
			t.exited = true
			t.mu.Unlock()
			close(done)
		})
	}()
}

const pluginExitPollInterval = 250 * time.Millisecond

// waitPluginExitOrStderrDrain waits for the stderr drain to finish naturally or
// for the direct child to exit without reaping it the way cmd.Wait would. It
// returns true only when the child exited while stderr was still open, which is
// the point from which closing stderr is safe: a live plugin, however quiet,
// must keep its stderr open. If non-reaping exit readiness is unsupported, it
// preserves the old unbounded drain wait.
func waitPluginExitOrStderrDrain(pid int, stderrDone <-chan struct{}) bool {
	if pid <= 0 {
		<-stderrDone
		return false
	}
	// Stderr normally closes with the plugin and ends the wait directly. The
	// poll only finds the rare held pipe, so it can be slow: it runs for the
	// plugin's whole life.
	tick := time.NewTicker(pluginExitPollInterval)
	defer tick.Stop()
	for {
		ready, err := pluginProcessExited(pid)
		if err == nil && ready {
			return true
		}
		if err != nil {
			<-stderrDone
			return false
		}
		select {
		case <-stderrDone:
			return false
		case <-tick.C:
		}
	}
}

// StartReadLoop begins reading responses from the plugin's stdout in the
// background. Must be called after Start() and after any handshake that
// reads directly from the shared reader. Safe to call multiple times.
func (t *StdioTransport) StartReadLoop() {
	t.mu.Lock()
	if t.readLoopStarted {
		t.mu.Unlock()
		return
	}
	stdoutDone := make(chan struct{})
	t.stdoutDone = stdoutDone
	t.readLoopStarted = true
	t.mu.Unlock()

	go t.readLoop(stdoutDone)
}

func (t *StdioTransport) readLoop(stdoutDone chan struct{}) {
	defer close(stdoutDone)
	defer t.finishDiagnostics(true, false)
	defer t.closeStdout()

	var readErr error
	for {
		line, err := t.reader.ReadFrame()
		if err != nil {
			var size *coretransport.FrameSizeError
			if errors.As(err, &size) {
				t.refuseOversizedResponse(size)
				continue
			}
			readErr = err
			break
		}

		frame, err := decodeStdioFrame(line)
		if err != nil {
			continue // malformed JSON, skip
		}

		// Handle progress messages: route to registered callback if one
		// exists for the request_id, otherwise write to stderr as fallback.
		if frame.Type == TypeProgress {
			t.deliverProgress(frame)
			continue
		}

		if frame.RequestID == "" {
			continue
		}

		resp := &Response{
			Type:      frame.Type,
			Result:    frame.Result,
			Error:     frame.Error,
			RequestID: frame.RequestID,
		}

		t.mu.Lock()
		ch, ok := t.pending[frame.RequestID]
		if ok {
			t.finishProgressLocked(frame.RequestID)
			delete(t.pending, frame.RequestID)
		}
		t.mu.Unlock()

		t.drainDiagnostics()
		if ok {
			if resp.Error != nil {
				resp.Error.MarkReceivedFromPlugin()
				resp.Error.CaptureResponseErrorWire(line, frame.RequestID)
			}
			ch <- resp
		}
	}

	// Process exited or stdout closed — fail all pending requests. Treat
	// teardown's os.ErrClosed the same as EOF, and only surface distinct
	// reader errors.
	crashMessage := "plugin process exited unexpectedly"
	if readErr != nil && !isEOFLikeReadError(readErr) {
		crashMessage = fmt.Sprintf("plugin stdout read failed: %v", readErr)
	}
	t.mu.Lock()
	for id, ch := range t.pending {
		ch <- &Response{
			RequestID: id,
			Error: &ProtocolError{
				Code:    ProtocolCodePluginCrashed,
				Message: crashMessage,
			},
		}
		t.finishProgressLocked(id)
		delete(t.pending, id)
	}
	t.exited = true
	t.mu.Unlock()
}

type stdioFrame struct {
	Type       string          `json:"type"`
	RequestID  string          `json:"request_id"`
	Percentage int             `json:"percentage,omitempty"`
	Message    string          `json:"message,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      *ProtocolError  `json:"error,omitempty"`
}

func decodeStdioFrame(line []byte) (stdioFrame, error) {
	var frame stdioFrame
	err := json.Unmarshal(line, &frame)
	return frame, err
}

// Send writes a request to the plugin and waits for its response.
func (t *StdioTransport) Send(ctx context.Context, req *Request) (*Response, error) {
	return t.sendPrepared(ctx, req, nil, nil)
}

func frameSizeProtocolError(size *coretransport.FrameSizeError, direction string) *ProtocolError {
	return &ProtocolError{
		Code: coretransport.ProtocolCodeFrameTooLarge, Message: size.Error(),
		Details: map[string]any{"limit_bytes": size.Limit, "observed_bytes": size.Observed, "direction": direction},
	}
}

// deadlineMeansCrash decides, after a request deadline elapsed, whether the
// cause was the plugin process going away (=> PLUGIN_CRASHED) rather than a
// genuinely slow-but-alive plugin (=> plain timeout). It is deliberately
// race-free with respect to goroutine scheduling and adds no latency to the
// common slow-but-alive timeout:
//
//   - exited: the read loop already observed stdout close, so the process is
//     provably gone => crash.
//   - proc reports NOT alive (Signal(0) errored): the process is reaped/gone.
//     Signal(0) only errors when the process is truly gone — a zombie still
//     answers it — so this is a sound fast positive for a crash and never a
//     false crash for a live plugin.
//   - otherwise the process appears alive, which is ambiguous: it is EITHER a
//     genuinely running plugin (=> timeout) OR an exited-but-not-yet-reaped
//     zombie that still answers Signal(0) (=> crash). Disambiguate with a
//     bounded wait on the reaper's waitDone close: a dead process's reaper fires
//     in microseconds, while a live plugin never closes waitDone, so the bound
//     elapses and we report a timeout. crashConfirmWindow caps the only added
//     latency, and only on the already-timed-out path.
//
// This removes the old unconditional processAlive(Signal(0)) classifier, which
// returned a false "alive" for a zombie and — under scheduler starvation that
// also delayed the read loop's crash-failover and the reaper — misclassified a
// real crash as a plain timeout (the residual
// TestLifecycle_CrashDuringActiveCommand flake).
func (t *StdioTransport) deadlineMeansCrash(exited bool, waitDone chan struct{}, proc *os.Process) bool {
	if exited {
		return true
	}
	// Fast positive: the process is already gone/reaped. (A zombie answers
	// Signal(0), so this never fires for an unreaped exit — that case is handled
	// by the bounded reaper-confirm below.)
	if proc != nil && !processAlive(proc) {
		return true
	}
	if waitDone == nil {
		return false
	}
	// Ambiguous (process appears alive): confirm exit via the reaper signal,
	// bounded so a genuinely live-but-slow plugin returns a timeout promptly.
	select {
	case <-waitDone:
		return true
	case <-time.After(crashConfirmWindow):
		return false
	}
}

// crashConfirmWindow bounds how long deadlineMeansCrash waits for the process
// reaper to confirm an exit before concluding the plugin is merely slow. It is
// NOT a request-timeout extension: it runs only on the already-timed-out path,
// only for the narrow zombie-ambiguous case (process answers Signal(0) but has
// actually exited), and for a genuinely dead process the reaper signal arrives
// near-instantly — the bound exists solely to cap the rare case where the
// reaper goroutine is momentarily starved. A clearly-alive plugin takes the
// fast path above and never trips it.
const crashConfirmWindow = 250 * time.Millisecond

// Listen returns a channel of async messages from the plugin.
// Currently forwards progress messages; the readLoop routes responses by request_id.
func (t *StdioTransport) Listen(ctx context.Context) <-chan Message {
	ch := make(chan Message)
	// Messages are routed by readLoop via pending map. Async messages without
	// request_id are not yet captured. Close the channel when context is done.
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

// Close sends a shutdown message and waits for the process to exit.
// If the process doesn't exit within shutdownTimeout (5s), it is killed.
// Safe to call on a transport that was never started.
func (t *StdioTransport) Close() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	started := t.stdin != nil
	t.mu.Unlock()
	defer t.finishDiagnostics(true, true)

	if !started {
		return nil
	}

	defer t.closeLifetime()
	return GracefulShutdown(t)
}

// closeStdout releases the host-owned read end after reading or teardown.
// os.File.Close is safe when the read loop and shutdown both reach cleanup.
func (t *StdioTransport) closeStdout() {
	if t.stdout != nil {
		_ = t.stdout.Close()
	}
}

// appendStderrLocked appends one captured stderr line (with a trailing
// newline) to the ring buffer, evicting the oldest bytes so the retained buffer
// never exceeds maxCapturedStderrBytes. t.mu MUST be held by the caller.
//
// Newest-wins eviction: when a line plus its newline pushes the buffer over the
// cap, the oldest bytes at the front are dropped. A single line longer than the
// cap is truncated to its trailing maxCapturedStderrBytes (its tail), so even a
// pathologically long final panic line keeps its most-recent end. The result is
// always a (possibly partial-leading-line) suffix of the plugin's stderr — the
// bytes most relevant to a crash.
func (t *StdioTransport) appendStderrLocked(line string) {
	t.stderrBuf = append(t.stderrBuf, line...)
	t.stderrBuf = append(t.stderrBuf, '\n')
	if len(t.stderrBuf) > maxCapturedStderrBytes {
		// Drop the oldest bytes (front) so the most-recent cap bytes remain.
		drop := len(t.stderrBuf) - maxCapturedStderrBytes
		t.stderrBuf = append(t.stderrBuf[:0], t.stderrBuf[drop:]...)
	}
}

// Stderr returns the captured plugin stderr — the most recent
// maxCapturedStderrBytes of newline-delimited output (see appendStderrLocked
// for the ring-buffer/newest-wins semantics).
func (t *StdioTransport) Stderr() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]byte, len(t.stderrBuf))
	copy(out, t.stderrBuf)
	return out
}

// ActiveRequests returns the number of in-flight requests.
func (t *StdioTransport) ActiveRequests() int32 {
	return atomic.LoadInt32(&t.activeRequests)
}

func processAlive(p *os.Process) bool {
	if p == nil {
		return false
	}
	err := p.Signal(syscall.Signal(0))
	return err == nil
}

// refuseOversizedResponse runs only after Reader drains a complete line.
// Untrusted routing cannot safely select a caller, so conservatively refuse
// the current pending snapshot without poisoning the process or later calls.
func (t *StdioTransport) refuseOversizedResponse(size *coretransport.FrameSizeError) {
	defer t.drainDiagnostics()
	slog.Debug("discarded oversized plugin frame", "code", coretransport.ProtocolCodeFrameTooLarge,
		"limit_bytes", size.Limit, "observed_bytes", size.Observed, "direction", "response")
	t.mu.Lock()
	defer t.mu.Unlock()
	if size.Correlated {
		if size.Type != TypeResponse {
			return
		}
		if ch, ok := t.pending[size.RequestID]; ok {
			delete(t.pending, size.RequestID)
			t.finishProgressLocked(size.RequestID)
			delete(t.progressCallbacks, size.RequestID)
			ch <- &Response{Type: TypeResponse, RequestID: size.RequestID, Error: frameSizeProtocolError(size, "response")}
		}
		return
	}
	refusal := frameSizeProtocolError(size, "response")
	refusal.Message += "; correlation unavailable: conservatively refusing all pending requests"
	refusal.Details["correlation"] = "unavailable"
	refusal.Details["affected_requests"] = len(t.pending)
	for id, ch := range t.pending {
		t.finishProgressLocked(id)
		delete(t.pending, id)
		delete(t.progressCallbacks, id)
		ch <- &Response{Type: TypeResponse, RequestID: id, Error: refusal}
	}
}

// closeLifetime is idempotent even when abort, shutdown and reap race.
func (t *StdioTransport) closeLifetime() {
	if t.lifetime != nil {
		_ = t.lifetime.Close()
	}
}
