package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

type dispatchContextWriter interface {
	WriteContext(context.Context, []byte) (int, error)
}

type dispatchOutput struct {
	writer      io.Writer
	closeWriter func() error
	cancel      context.CancelFunc
	live        context.Context
	stopLive    context.CancelFunc
	shutdown    context.Context
	stopDrain   context.CancelFunc
	drainOnce   sync.Once
	dropped     atomic.Int64
	events      chan dispatchDisplayEvent
	done        chan struct{}
	mu          sync.Mutex
	err         error
}
type dispatchDisplayEvent struct {
	event     executor.RunEvent
	confirmed bool
}
type dispatchDisplaySink struct {
	executor.EventSink
	output *dispatchOutput
}

func (s *dispatchDisplaySink) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	r, err := s.EventSink.Deliver(ctx, e)
	switch e.Kind {
	case "state_ack", "gate_evaluation", "workspace_disposition", "recovery_hold":
		frozen, freezeErr := executor.FreezeRunEvent(e)
		if freezeErr != nil {
			s.output.dropped.Add(1)
			s.output.fail(freezeErr)
			break
		}
		confirmed := err == nil && executor.ValidateEventReceipt(e, r) == nil
		select {
		case s.output.events <- dispatchDisplayEvent{frozen, confirmed}:
		default:
			s.output.dropped.Add(1)
			s.output.fail(errors.New("foreground output queue saturated"))
		}
	}
	return r, err
}
func newDispatchOutput(ctx context.Context, out io.Writer, cancel context.CancelFunc) (*dispatchOutput, error) {
	if cancel == nil {
		return nil, errors.New("foreground output requires an invocation cancel function")
	}
	if out == nil {
		out = io.Discard
	}
	closeWriter := func() error { return nil }
	if file, ok := out.(*os.File); ok {
		writer, close, err := dispatchFileWriter(file)
		if err != nil {
			return nil, err
		}
		out, closeWriter = writer, close
	}
	live, stopLive := context.WithCancel(ctx)
	s := &dispatchOutput{writer: out, cancel: cancel, live: live, stopLive: stopLive, events: make(chan dispatchDisplayEvent, 256), done: make(chan struct{})}
	watchDone := make(chan struct{})
	stopWatch := context.AfterFunc(ctx, func() { s.beginShutdown(); close(watchDone) })
	var closeOnce sync.Once
	var closeErr error
	s.closeWriter = func() error {
		closeOnce.Do(func() {
			s.beginShutdown()
			if !stopWatch() {
				<-watchDone
			}
			s.stopDrain()
			closeErr = closeWriter()
		})
		return closeErr
	}
	go func() {
		defer close(s.done)
		for e := range s.events {
			if s.failure() != nil {
				s.dropped.Add(1)
				continue
			}
			text, err := dispatchEventText(e)
			if err == nil && text != "" {
				err = s.writeLive(text)
			}
			if err != nil {
				s.dropped.Add(1)
				s.fail(err)
			}
		}
	}()
	return s, nil
}

// Close releases the watcher, shutdown timer and writer after finish and final
// rendering. Repeated calls return the original cleanup result.
func (s *dispatchOutput) Close() error { return s.closeWriter() }

func (s *dispatchOutput) wrap(base executor.EventSink) executor.EventSink {
	return &dispatchDisplaySink{base, s}
}
func (s *dispatchOutput) fail(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
		s.cancel()
	}
	s.mu.Unlock()
}
func (s *dispatchOutput) failure() error { s.mu.Lock(); defer s.mu.Unlock(); return s.err }

// Cancellation and normal completion share one deadline for queued events and
// final rendering. A write never extends this invocation's shutdown budget.
func (s *dispatchOutput) beginShutdown() context.Context {
	s.drainOnce.Do(func() {
		s.shutdown, s.stopDrain = context.WithTimeout(context.WithoutCancel(s.live), executor.TerminalDrainBudget)
	})
	s.stopLive()
	return s.shutdown
}

type dispatchDrainError struct{ error }

func (e *dispatchDrainError) Unwrap() error { return e.error }

func (s *dispatchOutput) writeLive(text string) error {
	if s.live.Err() != nil {
		return s.write(text)
	}
	n, err := s.writeContext(s.live, text)
	if errors.Is(err, context.Canceled) && s.live.Err() != nil {
		if n == 0 {
			return s.write(text)
		}
		// A cancelled partial write cannot be replayed without duplicating bytes.
		s.dropped.Add(1)
		return nil
	}
	return err
}

func (s *dispatchOutput) write(text string) error {
	_, err := s.writeContext(s.beginShutdown(), text)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return &dispatchDrainError{err}
	}
	return err
}

func (s *dispatchOutput) writeContext(ctx context.Context, text string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var n int
	var err error
	if out, ok := s.writer.(dispatchContextWriter); ok {
		n, err = out.WriteContext(ctx, []byte(text))
	} else {
		n, err = s.writer.Write([]byte(text))
	}
	if err == nil && n != len(text) {
		err = io.ErrShortWrite
	}
	return n, err
}
func (s *dispatchOutput) finish() { s.beginShutdown(); close(s.events); <-s.done }
func dispatchEventText(item dispatchDisplayEvent, scalarSanitizers ...func(string) string) (string, error) {
	// Capture sanitizes payload scalar representations before formatting.
	// Other presentation consumers preserve their existing numeric spelling.
	scalar := func(value any) string {
		raw := fmt.Sprint(value)
		if len(scalarSanitizers) > 0 {
			return scalarSanitizers[0](raw)
		}
		return raw
	}
	e := item.event
	ack := "unconfirmed"
	if item.confirmed {
		ack = "confirmed"
	}
	// Envelope identity and correlation fields retain their journal-owned values.
	prefix := fmt.Sprintf("run=%q attempt=%d seq=%d ", e.RunID, e.Attempt, e.Sequence)
	switch e.Kind {
	case "state_ack":
		var state struct {
			From, State string
			Visit       uint64
		}
		if err := json.Unmarshal(e.Payload, &state); err != nil {
			return "", err
		}
		return prefix + fmt.Sprintf("state=%q from=%q visit=%s ack=%s\n", state.State, state.From, scalar(state.Visit), ack), nil
	case "gate_evaluation":
		var g executor.GateEvaluationRecord
		if err := json.Unmarshal(e.Payload, &g); err != nil {
			return "", err
		}
		text := prefix + fmt.Sprintf("gate=%q provider=%q edge=%q evaluation_attempt=%s outcome=%s policy=%s audit=%s class=%q error_class=%q reason=%q diagnostic=%q gate_reason=%q\n", g.GateName, g.Provider, g.FromState+"->"+g.ToState, scalar(g.Attempt), g.Outcome, g.PolicyAction, ack, g.UnavailabilityClass, g.ErrorClass, g.UnavailableReason, g.Diagnostic, g.GateReason)
		if g.Outcome == "unavailable" || g.Outcome == "error" {
			text += "evaluation=unanswered no_verdict=true\n"
		}
		if g.ToState == "" && g.DisputeDiagnostic != nil {
			text += formatDisputeDiagnostic(*g.DisputeDiagnostic)
		}
		for _, v := range g.Violations {
			text += fmt.Sprintf("finding type=%q severity=%q message=%q\n", v.Type, v.Severity, v.Description)
		}
		return text, nil
	case "workspace_disposition", "recovery_hold":
		var p struct {
			Workspace *struct{ RootDir string }
			Value     string
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return "", err
		}
		if p.Workspace != nil {
			return prefix + fmt.Sprintf("workspace=%q retention=%q ack=%s\n", p.Workspace.RootDir, p.Value, ack), nil
		}
	}
	return "", nil
}
func formatDisputeDiagnostic(d executor.GateDisputeDiagnostic) string {
	return fmt.Sprintf("%s gate=%q provider=%q evaluation_id=%q message=%q\n",
		d.Code, d.GateName, d.ProviderID, d.EvaluationID, d.Message)
}

func renderDispatchOutcome(out io.Writer, result dispatch.DispatchOutcome, err error, options ...dispatchRenderOptions) error {
	opts := dispatchRenderOptionsFor(options)
	if refusal := dispatch.PlacementRefusalForDisplay(err); refusal != nil && result.Placement != "adhoc" {
		retryable, _ := refusal.Details["retryable"].(bool)
		line := fmt.Sprintf("%s code=%s placement=%q retryable=%t", refusal.Message, refusal.Code, refusal.Details["placement"], retryable)
		if owner, _ := refusal.Details["task_owner"].(string); owner != "" {
			line += fmt.Sprintf(" task_owner=%q", owner)
		}
		if providerCode, _ := refusal.Details["provider_code"].(string); providerCode != "" {
			line += " provider_code=" + providerCode
		}
		if reason, _ := refusal.Details["reason"].(string); reason != "" {
			line += " reason=" + reason
		}
		cause := errors.New(refusal.Message)
		if writeErr := dispatchWriteText(out, line+"\n"); writeErr != nil {
			cause = errors.Join(errors.New(line), writeErr)
		}
		return &DispatchExitError{Outcome: "refused", Code: 2, Cause: cause}
	}
	outcome, code := classifyDispatch(result, err)
	var writeErr error
	if result.Observation != nil {
		observation := result.Observation
		source := dispatchGateRosterSource(observation)
		roster, rosterErr := json.Marshal(append([]string{}, observation.GateNames...))
		writeErr = rosterErr
		if rosterErr == nil {
			if source != "contract" && source != "evaluations" {
				roster = []byte("unresolved")
			}
			writeErr = dispatchWriteText(out, fmt.Sprintf("mode=%q gates=%s gate_roster_source=%s\n", observation.Mode, roster, source))
		}
		t := result.Observation.Terminal
		if t.Confirmed {
			if t.Kind == executor.TerminalReportFail {
				writeErr = errors.Join(writeErr, renderConfirmedEngineFailure(out, observation.Events))
			}
			if t.Kind == executor.TerminalReportEscalate {
				writeErr = errors.Join(writeErr, renderConfirmedCompletionEvidence(out, observation.Events))
			}
		}
		writeErr = errors.Join(writeErr, renderUnattributedEffectObservations(out, observation.Events))
	}
	if a := result.Authorship; a != nil {
		outcomeToken := a.Outcome
		if strings.IndexFunc(outcomeToken, func(r rune) bool { return (r < 'A' || r > 'Z') && r != '_' }) >= 0 {
			outcomeToken = fmt.Sprintf("%q", outcomeToken)
		}
		writeErr = errors.Join(writeErr, dispatchWriteText(out, fmt.Sprintf("authorship.outcome=%s authorship.reason=%q\n", outcomeToken, a.Reason)))
	} else if result.AuthorshipStatus != "" {
		writeErr = errors.Join(writeErr, dispatchWriteText(out, "authorship_status="+result.AuthorshipStatus+"\n"))
	}
	for _, diagnostic := range dispatchDisputeDiagnostics(result) {
		writeErr = errors.Join(writeErr, dispatchWriteText(out, formatDisputeDiagnostic(diagnostic)))
	}
	if effect := externalEffectOutput(err); effect != "" {
		writeErr = errors.Join(writeErr, dispatchWriteText(out, effect))
	}
	if command := gateEvaluationsCommand(result.TaskID, opts.gateEvaluationsActionDeclared); command != "" {
		writeErr = errors.Join(writeErr, dispatchWriteText(out, fmt.Sprintf("gate_evaluations_command=%q\n", command)))
	} else if hint := gateEvaluationsHint(result.TaskID, result.RunID, opts.gateEvaluationsActionDeclared); hint != "" {
		writeErr = errors.Join(writeErr, dispatchWriteText(out, fmt.Sprintf("gate_verdicts_hint=%q\n", hint)))
	}
	if result.Result != nil {
		status := "partial"
		if outcome == "completed" || outcome == "range_completed" {
			status = "validated"
		}
		r := result.Result
		if r.ResultKind == executor.UncommittedSnapshotReason {
			status = r.ResultKind
		}
		resultErr := dispatchWriteText(out, fmt.Sprintf("result=%s repository=%q ref=%q base=%q head=%q\n", status, r.RepositoryLocator, r.RefName, r.BaseCommit, retainedResultHead(result, outcome)))
		writeErr = errors.Join(writeErr, resultErr)
	}
	if branch := result.LeaseBranchDisposition; branch != nil {
		line := fmt.Sprintf("lease_branch=%s state=%s", branch.Ref, branch.State)
		if branch.Reason != "" {
			line += " reason=" + string(branch.Reason)
		}
		writeErr = errors.Join(writeErr, dispatchWriteText(out, line+"\n"))
	}
	if result.SnapshotStatus != "" {
		writeErr = errors.Join(writeErr, dispatchWriteText(out, fmt.Sprintf("snapshot_status=%s snapshot_deadline_exceeded=%t\n", result.SnapshotStatus, result.SnapshotDeadline)))
	} else if result.SnapshotDeadline {
		writeErr = errors.Join(writeErr, dispatchWriteText(out, "snapshot_deadline_exceeded=true\n"))
	}
	if result.ArtifactRecovery != nil {
		raw, recoveryErr := json.Marshal(result.ArtifactRecovery)
		if recoveryErr == nil {
			recoveryErr = dispatchWriteText(out, "artifact_recovery="+string(raw)+"\n")
		}
		writeErr = errors.Join(writeErr, recoveryErr)
	}
	if provenance := result.EngineProvenance; provenance != nil {
		writeErr = errors.Join(writeErr, dispatchWriteText(out, fmt.Sprintf("engine_provenance run=%q executor=%q adapter=%q provider=%q model=%q\n", provenance.RunID, provenance.Executor, provenance.Adapter, provenance.Provider, provenance.Model)))
	}
	if timeout := result.RunTimeout; timeout != nil {
		line := fmt.Sprintf("run_timeout=%s run_timeout_source=%q", timeout.Effective, timeout.Source)
		if timeout.Gate != "" {
			line += fmt.Sprintf(" run_timeout_gate=%q", timeout.Gate)
		}
		if timeout.Required != "" {
			line += fmt.Sprintf(" run_timeout_required=%s", timeout.Required)
		}
		if timeout.Margin != "" {
			line += fmt.Sprintf(" run_timeout_margin=%s", timeout.Margin)
		}
		writeErr = errors.Join(writeErr, dispatchWriteText(out, line+"\n"))
	}
	if result.Observation != nil {
		for _, stage := range result.Observation.StageProvenance {
			writeErr = errors.Join(writeErr, dispatchWriteText(out, fmt.Sprintf("stage_provenance stage=%q engine=%q model=%q source=%q\n", stage.Stage, stage.Engine, stage.Model, stage.Source)))
		}
	}
	for _, diagnostic := range result.GateDiagnostics() {
		line := fmt.Sprintf("gate_diagnostic=%q provider=%q edge=%q evaluation_attempt=%d gate_outcome=%s passed=%t evaluated_pass=%t policy_action=%s message=%q\n",
			diagnostic.GateName, diagnostic.Provider, diagnostic.FromState+"->"+diagnostic.ToState, diagnostic.Attempt, diagnostic.Outcome,
			diagnostic.Passed, diagnostic.EvaluatedPass, diagnostic.PolicyAction, diagnostic.Message)
		writeErr = errors.Join(writeErr, dispatchWriteText(out, line))
	}
	if writeErr != nil {
		err = errors.Join(err, writeErr)
		if code != 8 && code != 130 {
			outcome, code = "infrastructure_error", 2
		}
	}
	view := result.TerminalView(outcome, code, err)
	code = view.Code
	if writer, ok := out.(dispatchFinalWriter); ok {
		view.Dropped = writer.output.dropped.Load()
	}
	if publishErr := result.PublishTerminal(view); publishErr != nil {
		return outcomePublicationError(publishErr, err)
	}
	// Best-effort display only, after the terminal decision has been published.
	if warning := result.DetachedWarning; warning != nil {
		if len(warning.Processes) == 0 {
			_, _ = fmt.Fprintln(out, "WARNING", warning.Message)
		}
		for _, p := range warning.Processes {
			// timefmt-format-allow: human-readable CLI output, not a SQLite column
			_, _ = fmt.Fprintf(out, "WARNING pid=%d started_at=%s executable=%q %s Check with %s\n", p.PID, p.StartedAt.Format(time.RFC3339Nano), p.Executable, warning.Message, p.CheckCommand)
		}
	}
	terminalErr := dispatchWriteText(out, runTerminalLine(result.RunID, view))
	if terminalErr != nil {
		err = errors.Join(err, terminalErr)
		if code != 8 && code != 130 {
			outcome, code = "infrastructure_error", 2
		}
	}
	if writeErr != nil || terminalErr != nil {
		err = fmt.Errorf("foreground output incomplete: outcome=%s exit_code=%d: %w", outcome, code, err)
	}
	if code == 0 {
		return nil
	}
	return &DispatchExitError{Outcome: outcome, Code: code, Cause: err}
}

// retainedResultHead returns the head named by an escalated dispatch result.
// When the advisory branch head was not captured, the retained ref can still
// prove a commit beyond the base; an unmoved branch names no head.
func retainedResultHead(result dispatch.DispatchOutcome, outcome string) string {
	r := result.Result
	if r == nil {
		return ""
	}
	if outcome != "escalated" {
		return r.HeadCommit
	}
	if r.HeadCommit != "" && r.HeadCommit != r.BaseCommit {
		return r.HeadCommit
	}
	tip := retainedBranchTip(r.RepositoryLocator, r.RefName)
	if tip != "" && tip != r.BaseCommit {
		return tip
	}
	if r.HeadCommit == r.BaseCommit {
		return ""
	}
	return r.HeadCommit
}

// retainedBranchTip reads the exact retained ref tip from its repository. The
// snapshot marker is intentionally not inspected: a snapshot commit is a
// retained branch head like any other for result disclosure.
func retainedBranchTip(repository, ref string) string {
	if repository == "" || ref == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	refs := []string{ref}
	if !strings.HasPrefix(ref, "refs/") {
		refs = append(refs, "refs/heads/"+ref)
	}
	for _, candidate := range refs {
		cmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", repository, "rev-parse", "--verify", "--quiet", candidate+"^{commit}")
		out, err := cmd.Output()
		if err == nil {
			if tip := strings.TrimSpace(string(out)); tip != "" {
				return tip
			}
		}
		if ctx.Err() != nil {
			return ""
		}
	}
	return ""
}

func renderConfirmedEngineFailure(out io.Writer, events []executor.EventReceipt) error {
	for _, receipt := range events {
		if !receipt.Accepted || receipt.Event == nil || receipt.Event.Kind != "terminal_outcome" {
			continue
		}
		var terminal executor.TerminalPayload
		if json.Unmarshal(receipt.Event.Payload, &terminal) != nil || terminal.Kind != executor.TerminalReportFail {
			continue
		}
		if problem, ok := executor.EnvironmentProblemFromReason(terminal.Reason); ok && terminal.Diagnostic != nil &&
			terminal.Diagnostic.Reason == executor.EnvironmentProblemCode+"/"+problem.Kind && terminal.Diagnostic.Message == problem.Detail {
			return dispatchWriteText(out, fmt.Sprintf("environment_problem kind=%q detail=%q\n", problem.Kind, problem.Detail))
		}
		if diagnostic := terminal.Diagnostic; diagnostic != nil && executor.IsEngineExitReason(diagnostic.Reason) {
			return dispatchWriteText(out, fmt.Sprintf("engine_failure reason=%q stderr_tail=%q stderr_truncated=%t\n", diagnostic.Reason, diagnostic.Message, diagnostic.MessageTruncated))
		}
	}
	return nil
}

func renderConfirmedCompletionEvidence(out io.Writer, events []executor.EventReceipt) error {
	for _, receipt := range events {
		if !receipt.Accepted || receipt.Event == nil || receipt.Event.Kind != "terminal_outcome" {
			continue
		}
		var terminal executor.TerminalPayload
		if json.Unmarshal(receipt.Event.Payload, &terminal) == nil &&
			terminal.Kind == executor.TerminalReportEscalate && terminal.Event.Reason == executor.EscalationReasonNoEvaluatedGatePass {
			return dispatchWriteText(out, fmt.Sprintf("escalation reason=%q question=%q\n", terminal.Event.Reason, terminal.Event.Question))
		}
	}
	return nil
}

func outcomePublicationError(publication, runErr error) error {
	return &DispatchExitError{Outcome: "infrastructure_error", Code: 2, Cause: fmt.Errorf("outcome_unavailable: %w", errors.Join(publication, runErr))}
}

func runTerminalLine(id string, v dispatch.RunTerminal) string {
	line := dispatchTerminalLine(v.Outcome, v.Code, id, v.Provider, string(v.Kind))
	line = formatDispatchDiagnosticLine(line, v.Diagnostic, v.Recovery, v.BindingSettlement)
	if v.CodeReviewStatus != "" {
		line = strings.TrimSuffix(line, "\n") + " code_review_status=" + v.CodeReviewStatus
		if v.CodeReviewStatus == dispatch.CodeReviewStatusNotPerformed && v.Outcome == "completed" {
			line += " notice=\"completed without code review\""
		}
		line += "\n"
	}
	switch v.Enqueue {
	case "failed":
		line = strings.TrimSuffix(line, "\n") + fmt.Sprintf(" run_exit_code=%d enqueue=failed enqueue_reason=%s\n", *v.RunExitCode, v.EnqueueReason)
	case "pending_review":
		line = strings.TrimSuffix(line, "\n") + " enqueue=pending_review enqueue_key=" + v.EnqueueKey + "\n"
	}
	if v.Dropped > 0 {
		line = strings.TrimSuffix(line, "\n") + fmt.Sprintf(" dropped_live_events=%d display=truncated\n", v.Dropped)
	}
	return line
}

func dispatchTerminalLine(outcome string, code int, runID, provider, kind string) string {
	return fmt.Sprintf("outcome=%s exit_code=%d run=%q placement=adhoc provider_terminal=%s report_kind=%q\n", outcome, code, runID, provider, kind)
}

// gateEvaluationsCommand names the read-only command that lists a stored run's
// gate evaluations when the plugin serving tasks declares that action. A
// taskless prompt has no task id, and a serving plugin without the action gets
// no command, so either returns "".
func gateEvaluationsCommand(taskID string, actionDeclared bool) string {
	if taskID == "" || !actionDeclared {
		return ""
	}
	return "weft tasks list_gate_evaluations --task-id " + taskID
}

// gateEvaluationsHint points a stored-task run at the run inspection surface
// when the serving plugin does not declare list_gate_evaluations. The run output
// and `weft run inspect` remain the places to read the run's gate verdicts.
func gateEvaluationsHint(taskID, runID string, actionDeclared bool) string {
	if taskID == "" || actionDeclared {
		return ""
	}
	return "gate verdicts are shown by weft run inspect --run-id " + runID
}

func dispatchWriteText(out io.Writer, text string) error {
	n, err := out.Write([]byte(text))
	if err == nil && n != len(text) {
		return io.ErrShortWrite
	}
	return err
}

// externalEffectOutput keeps recovery locations visible even without a confirmed
// terminal receipt or validated result descriptor. Quoting preserves line framing.
func externalEffectOutput(err error) string {
	var recovery *executor.ExternalEffectRecoveryError
	var violation *executor.ExternalEffectViolationError
	var unavailable *executor.ExternalEffectCheckError
	var evidence executor.ExternalEffectEvidence
	code := ""
	switch {
	case errors.As(err, &recovery):
		evidence = recovery.Evidence
		code = "EXTERNAL_EFFECT_RECOVERY_REQUIRED"
	case errors.As(err, &violation):
		evidence = violation.Evidence
		code = "EXTERNAL_EFFECT_VIOLATION"
	case errors.As(err, &unavailable):
		evidence = unavailable.Evidence
		code = "EXTERNAL_EFFECT_CHECK_UNAVAILABLE"
	default:
		return ""
	}
	line := fmt.Sprintf("external_effect=%s scope=%q reason=%q retained_branch=%q retained_worktree=%q", code, evidence.Scope, evidence.Reason, evidence.Branch, evidence.Worktree)
	if evidence.ErrorClass != "" {
		line += fmt.Sprintf(" error_class=%q", evidence.ErrorClass)
	}
	if ref := evidence.TriggeringRef(); ref != "" {
		line += fmt.Sprintf(" ref=%q", ref)
	}
	return line + evidence.ObservationFailureDiagnostic() + formatUnattributedEffectRefs(evidence) + "\n"
}

func renderUnattributedEffectObservations(out io.Writer, receipts []executor.EventReceipt) error {
	for _, receipt := range receipts {
		if receipt.Event == nil || receipt.Event.Kind != "external_effect_observation" {
			continue
		}
		var observation struct {
			Scope               string                       `json:"scope"`
			Status              string                       `json:"status"`
			Invocation          uint64                       `json:"invocation"`
			UnattributedChanges []executor.ExternalRefChange `json:"unattributed_changes"`
		}
		if json.Unmarshal(receipt.Event.Payload, &observation) != nil || observation.Status != "unchanged" {
			continue
		}
		fields := formatUnattributedEffectRefs(executor.ExternalEffectEvidence{UnattributedChanges: observation.UnattributedChanges})
		if fields != "" {
			line := fmt.Sprintf("external_effect=unchanged scope=%q invocation=%d%s\n", observation.Scope, observation.Invocation, fields)
			if err := dispatchWriteText(out, line); err != nil {
				return err
			}
		}
	}
	return nil
}

func formatUnattributedEffectRefs(evidence executor.ExternalEffectEvidence) string {
	var fields string
	if refs := evidence.UnattributedRefs(); len(refs) > 0 {
		fields += fmt.Sprintf(" unattributed_refs=%q", strings.Join(refs, ","))
	}
	if refs := evidence.UnknownRefs(); len(refs) > 0 {
		fields += fmt.Sprintf(" unknown_refs=%q", strings.Join(refs, ","))
	}
	return fields
}
