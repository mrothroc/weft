package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/runfailure"
)

// AttemptTimeoutFact is diagnostic, never a handled outcome or report authority.
// It has no error methods and is not serialized in checkpoints or terminal data.
type AttemptTimeoutFact struct {
	TimedOut         bool
	EffectiveTimeout time.Duration
}

type attemptDrainKey struct{}

// AttemptDrain retains every locally registered process obligation for one run.
// It provides neither durable launch tracking nor crash-recovery authority.
type AttemptDrain struct {
	mu               sync.Mutex
	scopes           map[string]*execproc.ProcessEvidence
	cause            error
	fact             AttemptTimeoutFact
	invocation       uint64
	scopeInvocations map[string]uint64
	started          bool
	startCause       *execproc.StartFailureError
	startResult      *ExecutionFailureError
}

func WithAttemptDrain(ctx context.Context) context.Context {
	if AttemptDrainFromContext(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, attemptDrainKey{}, &AttemptDrain{scopes: make(map[string]*execproc.ProcessEvidence)})
}
func AttemptDrainFromContext(ctx context.Context) *AttemptDrain {
	s, _ := ctx.Value(attemptDrainKey{}).(*AttemptDrain)
	return s
}
func (s *AttemptDrain) Register(_ context.Context, nonce string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.scopes[nonce]; ok {
		return errors.New("duplicate process launch registration")
	}
	s.scopes[nonce] = nil
	if s.scopeInvocations == nil {
		s.scopeInvocations = make(map[string]uint64)
	}
	s.scopeInvocations[nonce] = s.invocation
	return nil
}
func (s *AttemptDrain) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prior, ok := s.scopes[e.Nonce]
	if !ok || prior != nil {
		return errors.New("unregistered or repeated process completion")
	}
	e = execproc.SnapshotProcessEvidence(e)
	s.scopes[e.Nonce] = &e
	if !noStartEvidence(&e) {
		s.started = true
	}
	return nil
}
func (s *AttemptDrain) Unknown() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unknownLocked()
}

func (s *AttemptDrain) unknownLocked() bool {
	if ProcessObservationFailure(s.cause) != nil {
		return true
	}
	for _, e := range s.scopes {
		if e == nil || !e.DrainKnown || (!e.Joined && !e.NotStarted) {
			return true
		}
	}
	return false
}

// noInvocationLocked also excludes partial, unobserved, and failed launches.
func (s *AttemptDrain) noInvocationLocked() bool {
	return s.invocation == 0 && !s.started && len(s.scopes) == 0 &&
		s.startCause == nil && s.startResult == nil && s.cause == nil && s.fact == (AttemptTimeoutFact{})
}
func (s *AttemptDrain) record(err error, fact AttemptTimeoutFact) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ProcessObservationFailure(err) != nil {
		s.cause = errors.Join(s.cause, err)
	}
	if fact.TimedOut {
		s.fact = fact
	}
}
func (s *AttemptDrain) causes() (AttemptTimeoutFact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fact, s.cause
}

// EngineDrainerCount measures actual event/process pump ownership, not channel
// cancellation. WaitEngineDrains supplies the invocation-local completion barrier.
var engineDrainers atomic.Int64

type drainBarrierKey struct{}
type drainBarrier struct {
	wg         sync.WaitGroup
	diagnostic atomic.Pointer[RunEvent]
}

const maxEngineDiagnosticBytes = 512

// PublishEngineDiagnostic offers one bounded, best-effort observation for this
// attempt. The runner publishes it after the engine has returned and drained.
func PublishEngineDiagnostic(ctx context.Context, kind string, payload []byte) bool {
	barrier, _ := ctx.Value(drainBarrierKey{}).(*drainBarrier)
	if barrier == nil || RunEventSessionFromContext(ctx) == nil ||
		kind == "" || len(kind) > maxEngineDiagnosticBytes || RunEventDurability(kind) != "best-effort" ||
		len(payload) == 0 || len(payload) > maxEngineDiagnosticBytes {
		return false
	}
	return barrier.diagnostic.CompareAndSwap(nil, &RunEvent{Kind: kind, Payload: bytes.Clone(payload)})
}

func withDrainBarrier(ctx context.Context) context.Context {
	return context.WithValue(ctx, drainBarrierKey{}, new(drainBarrier))
}
func EngineDrainerCount() int64 { return engineDrainers.Load() }
func TrackEngineDrain(ctx context.Context) func() {
	b, _ := ctx.Value(drainBarrierKey{}).(*drainBarrier)
	if b != nil {
		b.wg.Add(1)
	}
	engineDrainers.Add(1)
	return func() {
		engineDrainers.Add(-1)
		if b != nil {
			b.wg.Done()
		}
	}
}
func WaitEngineDrains(ctx context.Context) {
	if b, _ := ctx.Value(drainBarrierKey{}).(*drainBarrier); b != nil {
		b.wg.Wait()
	}
}

func executeAttempt(runCtx, attemptCtx context.Context, engine RuntimeEngine, lease TaskLease, ws *Workspace) (gate.StageOutput, error) {
	if RunDeadlineExceeded(runCtx) {
		return gate.StageOutput{}, errRunDeadline
	}
	attemptCtx = withDrainBarrier(attemptCtx)
	if s := AttemptDrainFromContext(runCtx); s != nil {
		s.mu.Lock()
		s.invocation++
		s.startCause, s.startResult = nil, nil
		s.mu.Unlock()
		attemptCtx = execproc.WithProcessEvidenceCollector(attemptCtx, s)
	}
	// A launch attempt's execution_timeout runs from here until the engine has
	// returned and drained; see ExecutionLaunchAttemptContext.
	armExecutionAttempt(attemptCtx)
	output, err := engine.Execute(attemptCtx, lease, ws)
	drainStarted := time.Now().UTC()
	WaitEngineDrains(attemptCtx)
	RecordStepTiming(runCtx, "process_drain", "drain", "", 0, drainStarted, time.Now().UTC())
	classificationErr := err
	if classificationErr == nil {
		classificationErr = attemptCtx.Err()
	}
	fact := AttemptTimeoutFact{TimedOut: IsExecutionTimeout(runCtx, attemptCtx, classificationErr), EffectiveTimeout: EffectiveExecutionTimeout(lease)}
	if b := budgetFrom(runCtx); b != nil && context.Cause(attemptCtx) == context.DeadlineExceeded {
		limit, ok := attemptCtx.Deadline()
		fact.TimedOut = ok && limit.Before(b.deadline)
	}
	disarmExecutionAttempt(attemptCtx)
	if s := AttemptDrainFromContext(runCtx); s != nil {
		s.record(err, fact)
		err = s.finishStart(runCtx, output, err, fact)
	}
	barrier := attemptCtx.Value(drainBarrierKey{}).(*drainBarrier)
	if event := barrier.diagnostic.Load(); event != nil && runCtx.Err() == nil && CheckRunAuthority(runCtx, nil) == nil {
		if session := RunEventSessionFromContext(runCtx); session != nil {
			ctx, cancel := context.WithTimeout(runCtx, TerminalDrainBudget)
			_, _ = session.Deliver(ctx, *event)
			cancel()
		}
	}
	return output, err
}

// preserveAttemptResult keeps arbitrary observation causes below one safe
// renderer. An external-effect winner does not acquire ErrExecutionTimeout.
func preserveAttemptResult(ctx context.Context, result error) error {
	s := AttemptDrainFromContext(ctx)
	if s == nil {
		return result
	}
	fact, cause := s.causes()
	if cause == nil && !fact.TimedOut {
		return result
	}
	if externalEffectError(result) {
		message := "external effect requires inspection"
		var violation *ExternalEffectViolationError
		var unavailable *ExternalEffectCheckError
		var recovery *ExternalEffectRecoveryError
		switch {
		case errors.As(result, &violation):
			message = violation.Error()
		case errors.As(result, &unavailable):
			message = unavailable.Error()
		case errors.As(result, &recovery):
			message = recovery.Error()
		}
		if fact.TimedOut {
			message += fmt.Sprintf("; coincident_attempt_timeout=true; effective_execution_timeout=%s", fact.EffectiveTimeout)
		}
		return &ExecutionFailureError{Reason: "EXTERNAL_EFFECT_OBSERVATION", Message: message, InspectionRequired: true, Err: errors.Join(result, cause)}
	}
	if cause != nil {
		return &ExecutionFailureError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Message: "scope=observed_process_tree; process evidence requires inspection", InspectionRequired: true, Err: errors.Join(result, cause)}
	}
	return result
}

// FinalizeAttemptTimeout is shared by both runners. A refused report stays
// primary, while exact trusted causes remain discoverable behind safe rendering.
func FinalizeAttemptTimeout(ctx context.Context, f *RunFinalizer, timeout time.Duration) error {
	var cause error
	unknown := false
	if s := AttemptDrainFromContext(ctx); s != nil {
		_, cause = s.causes()
		unknown = s.Unknown()
	}
	accepted := error(&ExecutionTimeoutError{Timeout: timeout})
	if cause != nil {
		accepted = &ExecutionFailureError{Reason: ExecutionTimeoutReason, Message: fmt.Sprintf("attempt exceeded effective execution_timeout %s; process evidence requires inspection", timeout), InspectionRequired: true, Err: errors.Join(accepted, cause)}
	}
	f.mu.Lock()
	managedWorkspace := f.workspace != nil && f.workspace.ManagedIdentity != nil
	f.mu.Unlock()
	result := f.Finalize(ctx, Finalization{Payload: TerminalPayload{Kind: TerminalReportFail, Reason: ExecutionTimeoutReason}, AcceptedResult: accepted, InspectionRequired: unknown, RetainCheckpoint: unknown, managedTimeoutInspection: managedWorkspace})
	if cause != nil && !errors.Is(result, cause) {
		return &ExecutionFailureError{Reason: ExecutionTimeoutReason, Message: "terminal delivery requires inspection", InspectionRequired: true, Err: errors.Join(result, cause)}
	}
	return result
}

func (s *AttemptDrain) ProcessFailure(_ context.Context, err error) error {
	s.record(err, AttemptTimeoutFact{})
	var start *execproc.StartFailureError
	if errors.As(err, &start) && start.Proof() != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		proof := start.Proof()
		if s.scopeInvocations[proof.Nonce] == s.invocation && noStartEvidence(s.scopes[proof.Nonce]) {
			if s.startCause != nil {
				s.started = true
			} // Ambiguous target; do not pick one.
			s.startCause = start
		}
	}
	return nil
}

func noStartEvidence(e *execproc.ProcessEvidence) bool {
	return e != nil && e.Nonce != "" && e.NotStarted && e.DrainKnown && !e.Joined && e.Leader == (execproc.ProcessIdentity{}) && len(e.Owned) == 0
}

// finishStart runs after the invocation's drain barrier. A successful engine or
// any prior effect disables the special first-launch disposition for this run.
func (s *AttemptDrain) finishStart(ctx context.Context, output gate.StageOutput, err error, fact AttemptTimeoutFact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := s.startCause
	if err == nil || output.Data != nil || output.Stage != "" {
		s.started = true
		return err
	}
	if start == nil {
		s.started = true // An unobserved error cannot prove absence of earlier effects.
		return err
	}
	proof := start.Proof()
	count := 0
	for nonce, invocation := range s.scopeInvocations {
		if invocation == s.invocation {
			count++
			if !noStartEvidence(s.scopes[nonce]) {
				s.started = true
			}
		}
	}
	if s.started || count != 1 || !noStartEvidence(proof) || s.scopeInvocations[proof.Nonce] != s.invocation || s.cause != nil || fact.TimedOut || ctx.Err() != nil {
		return err
	}
	var returned *execproc.StartFailureError
	if errors.As(err, &returned) && returned != start {
		return err
	}
	class, reason := runfailure.Classify(runfailure.Facts{Err: start.Err})
	if class == runfailure.Unknown {
		return err
	}
	s.startResult = &ExecutionFailureError{Reason: string(reason), Message: "engine launch failed before any child started: " + startFailureCause(ctx, start.Err), Err: errors.Join(err, start)}
	return s.startResult
}

// startFailureCause preserves useful OS/context text without publishing the
// executable or working-directory path. This only renders a trusted cmd.Start
// cause; the original typed error remains in the result's cause chain.
func startFailureCause(ctx context.Context, err error) string {
	text := err.Error()
	redactPath := func(path string) {
		if path == "" {
			return
		}
		quoted := strconv.Quote(path)
		text = strings.ReplaceAll(text, quoted[1:len(quoted)-1], "<path>")
		text = strings.ReplaceAll(text, path, "<path>")
	}
	var path *os.PathError
	if errors.As(err, &path) && path != nil {
		redactPath(path.Path)
	}
	var command *exec.Error
	if errors.As(err, &command) && command != nil {
		redactPath(command.Name)
	}
	return commandDiagnostic(ctx, text)
}

// StartFailureDiagnostic recognizes only the current invocation's frozen,
// positively drained no-start result. Runners retain their settlement policy.
func StartFailureDiagnostic(ctx context.Context, err error) *ExecutionFailureError {
	s := AttemptDrainFromContext(ctx)
	if s == nil || ctx.Err() != nil || externalEffectError(err) || ProcessObservationFailure(err) != nil || s.Unknown() {
		return nil
	}
	var failure *ExecutionFailureError
	if !errors.As(err, &failure) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if failure != s.startResult {
		return nil
	}
	return failure
}

// freshLaunchNonce requires one acknowledged, joined launch in this invocation.
func (s *AttemptDrain) freshLaunchNonce() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.invocation == 0 || s.cause != nil {
		return ""
	}
	var found string
	for nonce, inv := range s.scopeInvocations {
		if inv != s.invocation {
			continue
		}
		e := s.scopes[nonce]
		if found != "" || e == nil || !ValidLaunchNonce(nonce) || e.Nonce != nonce || e.NotStarted || !e.Joined || !e.DrainKnown ||
			e.Leader.Nonce != nonce || e.Leader.PID <= 1 || e.Leader.Group != e.Leader.PID || e.Leader.Birth == "" {
			return ""
		}
		found = nonce
	}
	return found
}
