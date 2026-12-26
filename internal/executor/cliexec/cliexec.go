// Package cliexec runs a CLI binary as an iexecutor.Executor, now backed by
// core/execproc. It owns config→Spec mapping, WEFT_TASK_TOKEN injection,
// evidence assembly, terminal events, and progress pumping.
//
// Generic, shape-agnostic primitive that knows how to spawn a subprocess,
// capture stdout/stderr, emit progress + terminal events, and honor the
// per-call workspace as cwd.
package cliexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"
	"wefthq.dev/weft/internal/executor/engineenv"
	"wefthq.dev/weft/internal/worker/logsink"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

// CLIExecutor wraps a CLI binary as an iexecutor.Executor.
type CLIExecutor struct {
	// AdapterKind identifies the canonical adapter independently of its executable or alias.
	AdapterKind  string
	EnvAllowlist []string
	RunPaths     RunEnvironmentPaths
	// CollectedControls runs after process and output drain. Adapters own control
	// parsing; failure suppresses completion and producer sends honor cancellation.
	CollectedControls func(execproc.Result) ([]iexecutor.Event, error)
	// ClassifyExit matches bounded, sanitized output from a normal nonzero
	// exit. A recipe that supplies it owns classification for all such exits.
	ClassifyExit func(stdout, stderr string) string
	// PrepareOutput installs adapter-specific filtering using the actual child
	// environment. It runs before the process can write to capture or a tee.
	PrepareOutput func([]string) (func(io.Writer) io.WriteCloser, error)
	// PrivatePrompt omits the positional prompt from launch logs.
	PrivatePrompt bool
	// Binary is the absolute path to the CLI binary.
	Binary string
	// CheckBinary verifies the executable using an environment of runtime names.
	CheckBinary func(context.Context, string, []string) (string, error)

	// Args is the full argument list for the binary.
	Args []string

	// PrepareArgs optionally derives invocation-local argv before any goroutine or
	// subprocess starts. The input is an isolated copy of Args; errors refuse launch.
	PrepareArgs func(context.Context, string, []string) ([]string, error)

	// Stdin controls how the prompt reaches the subprocess:
	//   - true:  prompt is written to stdin as JSON (the marshalled Quest).
	//   - false: prompt is appended to Args as the trailing positional argument.
	Stdin bool

	// Prompt, when non-empty, is the exact prompt payload for the
	// subprocess, overriding the default (Task.Description, falling back
	// to the marshalled Quest JSON). In Stdin mode it becomes the
	// stdin payload; otherwise the trailing positional argument.
	Prompt string

	// Timeout bounds the subprocess wall-clock duration.
	Timeout time.Duration
	// TimeoutSource optionally replaces the deadline timer; see execproc.Spec.
	TimeoutSource execproc.TimeoutSource

	// Verbosity controls how the subprocess's stdout/stderr are surfaced.
	Verbosity executor.Verbosity

	// StdoutTransform optionally decodes or filters subprocess stdout. It is
	// handed the capture writer (drives evidence/gate output) and the live tee
	// writer (progress ring / verbosity tee) separately, so it can route
	// incremental decoded text to the tee while writing only the canonical
	// final text to capture. See execproc.Spec.StdoutTransform.
	StdoutTransform func(capture, tee io.Writer) io.Writer
}

// Compile-time check.
var _ iexecutor.Executor = (*CLIExecutor)(nil)

// outputProgressInterval is how often a progress event is emitted.
const outputProgressInterval = 250 * time.Millisecond

// failureStdoutExcerptLimit bounds how many bytes of a failing subprocess's
// stdout are appended to the failure reason. The reason is copied into
// per-attempt failure records, so an unbounded tail would bloat them; 512 bytes
// is enough to carry a CLI's terminal diagnostic line.
const failureStdoutExcerptLimit = 512

// stdoutExcerptForFailure returns a labelled, bounded excerpt of stdout for
// inclusion in a failure reason, or the empty string when stdout is blank.
//
// On FAILURE both streams are evidence, and a non-blank stderr is NOT a reason
// to discard stdout. Measured counter-example that motivated this shape: a CLI
// can write a DEPRECATION notice to stderr (text that also appears on
// successful runs of an older-but-live model) while writing the actual
// rejection to stdout. There the stderr text is not merely unhelpful, it is
// actively misleading: exit status 1 plus a deprecation warning reads like a
// transient or unrelated failure. In the opposite case an unknown model writes a
// clean machine-readable marker to stderr and the same stdout rejection; the
// stdout line is still the operator-legible diagnostic. Both streams are
// therefore reported, each labelled so a reader can tell which is which.
//
// The event reason carries bounded excerpts of both streams.
//
// Shape-agnostic by design: this package knows only that a subprocess has two
// output streams, never what a given CLI writes to them.
func stdoutExcerptForFailure(stdout string) string {
	tail := strings.TrimSpace(stdout)
	if tail == "" {
		return ""
	}
	if len(tail) > failureStdoutExcerptLimit {
		// Keep the TAIL: a CLI's terminal error is at the end of its output.
		// Advance to the next rune boundary so the cut cannot split a rune.
		cut := len(tail) - failureStdoutExcerptLimit
		for cut < len(tail) && !utf8.RuneStart(tail[cut]) {
			cut++
		}
		tail = "…" + tail[cut:]
	}
	return "\nstdout (tail): " + tail
}

// Invocation describes an adapter-prepared CLI subprocess invocation.
//
// Adapters own argument shape and prompt construction. Invocation owns launch,
// WEFT_TASK_TOKEN injection, capture, and tee routing. The task token is never
// logged.
type Invocation struct {
	AdapterKind  string
	EnvAllowlist []string
	RunPaths     RunEnvironmentPaths
	// GitWorkspace must be the absolute effective Git cwd after native workspace
	// flags. Empty uses Dir. Callers own this invariant; Args are opaque here.
	GitWorkspace string
	// Binary is the absolute path to the CLI binary.
	Binary string
	// CheckBinary gets only approved runtime variables and runs within the launch budget.
	CheckBinary func(context.Context, string, []string) (string, error)

	// Args is the full argument list for the binary.
	Args []string

	// Stdin is the optional stdin stream for the subprocess.
	Stdin io.Reader

	// Dir is the optional cwd for the subprocess. Empty inherits the parent cwd.
	Dir string

	// Timeout bounds the subprocess wall-clock duration. Zero means no timeout.
	Timeout time.Duration
	// TimeoutSource optionally replaces the deadline timer; see execproc.Spec.
	TimeoutSource execproc.TimeoutSource

	// TaskToken is injected as WEFT_TASK_TOKEN when non-empty.
	TaskToken string

	// StdoutTee optionally mirrors stdout live while it is captured.
	StdoutTee io.Writer

	// StderrTee optionally mirrors stderr live while it is captured.
	StderrTee io.Writer

	// StdoutTransform optionally routes subprocess stdout to capture and the
	// live tee separately. See execproc.Spec.StdoutTransform.
	StdoutTransform func(capture, tee io.Writer) io.Writer
	PrepareOutput   func([]string) (func(io.Writer) io.WriteCloser, error)
	AdhocScratch    *AdhocLaunchScratch
}

// AdhocLaunchScratch selects the parent of a verified managed launch's scratch
// allocation and prepares the engine's final arguments and cache paths using its
// private temp directory. Prepare must not retain the directory handle.
type AdhocLaunchScratch struct {
	PrepareParent func() (string, error)
	Prepare       func(temp *os.Root, paths AdhocPaths) (args []string, caches RunEnvironmentPaths, err error)
}

// WithInProcessTees routes an in-process engine's live output to stderr. The
// host's stdout carries CLI results or MCP JSON-RPC frames, so an engine
// stream must never reach it. In-process adapter recipes pass their
// invocation through here instead of choosing tees themselves.
func WithInProcessTees(inv Invocation) Invocation {
	inv.StdoutTee = os.Stderr
	inv.StderrTee = os.Stderr
	return inv
}

// Run executes inv through the shared execproc subprocess primitive.
func Run(ctx context.Context, inv Invocation) execproc.Result {
	if _, owned := executor.ExecutionAttemptTimeout(ctx); owned {
		inv.Timeout = 0
	}
	if inv.TimeoutSource == nil {
		inv.TimeoutSource = execproc.TimeoutSourceFromContext(ctx, "cli-attempt")
		if inv.TimeoutSource == nil {
			inv.TimeoutSource = execproc.TimeoutSourceFromContext(ctx)
		}
	}
	started := time.Now()
	inherited := os.Environ()
	launch := inv
	if inv.TimeoutSource != nil {
		// Injected execution time advances independently of launch wall time.
		launch.Timeout = 0
	}
	if inv.CheckBinary != nil {
		checkCtx := ctx
		if launch.Timeout > 0 {
			var cancel context.CancelFunc
			checkCtx, cancel = execproc.DeadlineContext(ctx, started.Add(launch.Timeout), inv.TimeoutSource)
			defer cancel()
		}
		path, err := inv.CheckBinary(checkCtx, inv.Binary, engineenv.RuntimeEnv(inherited))
		if err != nil {
			class := execproc.StartError
			if ctx.Err() != nil {
				class = execproc.Cancelled
			}
			return execproc.Result{Class: class, ExitCode: -1, Err: err, Stderr: err.Error()}
		}
		inv.Binary = path
	}
	prepared, err := PrepareEngineLaunch(ctx, launch, inherited, started)
	if err != nil {
		class := execproc.StartError
		if ctx.Err() != nil {
			class = execproc.Cancelled
		}
		return execproc.Result{Class: class, ExitCode: -1, Err: err, Stderr: err.Error()}
	}
	var result execproc.Result
	var launched bool
	defer func() { prepared.Close(ctx, launched, result.Err) }()
	inv.Dir = prepared.Dir
	engineEnv := prepared.Env
	finished := prepared.finished
	if inv.AdhocScratch != nil {
		var cachePaths RunEnvironmentPaths
		inv.Args, cachePaths, err = prepared.scratch.prepareLaunch(inv.AdhocScratch, selectedAdhocPaths(engineEnv))
		if err != nil {
			return execproc.Result{Class: execproc.StartError, Err: err, ExitCode: -1}
		}
		cacheEnv, err := cachePaths.environment()
		if err != nil {
			return execproc.Result{Class: execproc.StartError, Err: err, ExitCode: -1}
		}
		engineEnv = engineenv.Overlay(engineEnv, cacheEnv)
		finished = time.Now()
		if inv.TimeoutSource == nil && inv.Timeout > 0 && finished.Sub(started) >= inv.Timeout {
			return execproc.Result{Class: execproc.Timeout, Err: context.DeadlineExceeded, ExitCode: -1}
		}
	}
	if inv.TimeoutSource == nil && inv.Timeout > 0 {
		inv.Timeout -= finished.Sub(started)
	}
	var stderrFilter func(io.Writer) io.WriteCloser
	if inv.PrepareOutput != nil {
		stderrFilter, err = inv.PrepareOutput(engineEnv)
		if err != nil {
			return execproc.Result{Class: execproc.StartError, Err: err, ExitCode: -1}
		}
	}
	stdout, closeOut, captureErr := logsink.ResolveCaptureOutput(inv.StdoutTee, "engine.stdout")
	if captureErr != nil {
		return execproc.Result{Err: captureErr, ExitCode: -1, Class: execproc.StartError}
	}
	stderr, closeErr, captureErr := logsink.ResolveCaptureOutput(inv.StderrTee, "engine.stderr")
	if captureErr != nil {
		_ = closeOut()
		return execproc.Result{Err: captureErr, ExitCode: -1, Class: execproc.StartError}
	}
	defer func() { _ = closeOut() }()
	defer func() { _ = closeErr() }()
	spec := execproc.Spec{
		TerminationPolicy: execproc.EngineTermination,
		Env:               engineEnv, ReplaceEnv: true,
		Binary:          inv.Binary,
		Args:            inv.Args,
		Stdin:           inv.Stdin,
		Dir:             inv.Dir,
		Timeout:         inv.Timeout,
		TimeoutSource:   inv.TimeoutSource,
		WaitDelay:       execproc.CLIWaitDelay,
		StdoutTee:       stdout,
		StderrTee:       stderr,
		StdoutTransform: wrapStdoutTransform(inv.StdoutTransform),
		StderrFilter:    wrapStderrFilter(stderrFilter),
	}
	ctx = WithExecutionProcessEvidence(ctx)
	result = execproc.Run(ctx, spec)
	result.Stdout = SanitizeEnvironmentProblemText(result.Stdout)
	result.Stderr = SanitizeEnvironmentProblemText(result.Stderr)
	launched = result.Class != execproc.StartError
	return result
}

// BuildEvidence builds the canonical evidence shape from a subprocess result.
func BuildEvidence(result execproc.Result, source string) []iexecutor.Evidence {
	evidence := []iexecutor.Evidence{
		{
			Type:    iexecutor.EvidenceTypeOutput,
			Content: SanitizeEnvironmentProblemText(result.Stdout),
			Source:  source,
		},
	}
	if result.Stderr != "" {
		evidence = append(evidence, iexecutor.Evidence{
			Type:    iexecutor.EvidenceTypeLogs,
			Content: SanitizeEnvironmentProblemText(result.Stderr),
			Source:  source,
		})
	}
	return evidence
}

// Execute runs the CLI binary and emits events.
func (e *CLIExecutor) Execute(ctx context.Context, workspace string, quest *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	recipe := *e
	if e.PrepareArgs != nil {
		args, err := e.PrepareArgs(ctx, workspace, append([]string(nil), e.Args...))
		if err != nil {
			return nil, err
		}
		recipe.Args = append([]string(nil), args...)
	}
	ch := make(chan iexecutor.Event, 1)
	inv, ring, promptLen := recipe.buildSpec(workspace, quest)
	e.logInvocation(inv, promptLen)

	resultCh := make(chan execproc.Result, 1)
	go func() {
		resultCh <- Run(ctx, inv)
	}()

	finishDrain := executor.TrackEngineDrain(ctx)
	go func() { defer finishDrain(); e.pumpEvents(ctx, ch, quest.Task.ID, ring, resultCh) }()

	return ch, nil
}

func (e *CLIExecutor) buildSpec(workspace string, quest *iexecutor.Quest) (Invocation, *executor.RingBuffer, int) {
	taskSpec, _ := json.Marshal(quest)
	taskSpecPayload := string(taskSpec)
	prompt := quest.Task.Description
	if prompt == "" {
		prompt = taskSpecPayload
	}
	stdinPayload := taskSpecPayload
	if e.Stdin && e.Prompt == "" {
		// Always route the JSON wire through the composition wrapper: it adds
		// runner limits (Quest.Limits is json:"-") as a rendered section and
		// preserves the feedback block for revision and resume rounds.
		wire, _ := json.Marshal(QuestWithFeedbackData(quest))
		stdinPayload = string(wire)
	}
	if e.Prompt != "" {
		prompt = e.Prompt
		stdinPayload = e.Prompt
	}

	prompt = AppendRunnerData(prompt, quest)
	if e.Prompt != "" {
		stdinPayload = prompt
	}

	inv := Invocation{
		AdapterKind:     e.AdapterKind,
		EnvAllowlist:    e.EnvAllowlist,
		RunPaths:        e.RunPaths,
		Binary:          e.Binary,
		CheckBinary:     e.CheckBinary,
		Dir:             workspace,
		Timeout:         e.Timeout,
		TimeoutSource:   e.TimeoutSource,
		TaskToken:       quest.Credentials.TaskToken,
		StdoutTransform: e.StdoutTransform,
		PrepareOutput:   e.PrepareOutput,
	}

	if e.Stdin {
		inv.Stdin = strings.NewReader(stdinPayload)
		inv.Args = e.Args
	} else {
		inv.Args = make([]string, 0, len(e.Args)+1)
		inv.Args = append(inv.Args, e.Args...)
		inv.Args = append(inv.Args, prompt)
	}

	ring := executor.NewRingBuffer(256 * 1024)
	inv.StdoutTee = ring
	inv.StderrTee = ring

	switch e.Verbosity {
	case executor.VerbosityVerbose:
		inv.StdoutTee = logsink.CaptureRoute{Local: ring, Output: os.Stdout}
		inv.StderrTee = logsink.CaptureRoute{Local: ring, Output: os.Stderr}
	case executor.VerbosityQuiet:
		// ring only (already set)
	default: // VerbosityDefault
		inv.StdoutTee = logsink.CaptureRoute{Local: ring, Output: os.Stderr}
		inv.StderrTee = ring
	}

	if e.Stdin {
		return inv, ring, len(stdinPayload)
	}
	return inv, ring, len(prompt)
}

func (e *CLIExecutor) logInvocation(inv Invocation, promptLen int) {
	cwd := inv.Dir
	if cwd == "" {
		if pwd, err := os.Getwd(); err == nil {
			cwd = pwd + " (inherited)"
		}
	}
	args := inv.Args
	if e.PrivatePrompt && !e.Stdin {
		args = args[:len(args)-1]
	}
	slog.Info("executing task via CLI",
		"engine", NewDiagnostic(e.AdapterKind, e.Binary).Identity,
		"args", args,
		"cwd", cwd,
		"prompt_len", promptLen,
		"verbosity", e.Verbosity,
	)
}

func (e *CLIExecutor) pumpEvents(
	ctx context.Context,
	ch chan<- iexecutor.Event,
	taskID string,
	ring *executor.RingBuffer,
	resultCh <-chan execproc.Result,
) {
	defer close(ch)
	diagnostic := NewDiagnostic(e.AdapterKind, e.Binary)

	ticker := time.NewTicker(outputProgressInterval)
	defer ticker.Stop()

	var lastTail string
	for {
		select {
		case result := <-resultCh:
			if ctx.Err() != nil {
				return
			}
			if failure, ok := ProcessObservationEvent(taskID, diagnostic.Identity, result); ok {
				sendEvent(ctx, ch, failure)
				return
			}
			if sendEnvironmentProblem(ctx, ch, taskID, result, diagnostic.Identity) {
				return
			}
			if e.CollectedControls != nil {
				controls, err := e.CollectedControls(result)
				if err != nil {
					var failure *ObservedExitFailure
					if errors.As(err, &failure) {
						if loss := executor.CheckRunAuthority(ctx, nil); loss != nil {
							sendEvent(ctx, ch, iexecutor.FailedEvent{Action: iexecutor.ActionFailed, TaskID: taskID, Err: loss})
							return
						}
						sendEvent(ctx, ch, e.formatExitFailure(taskID, diagnostic, result, failure))
						return
					}
					sendEvent(ctx, ch, iexecutor.FailedEvent{Err: err, Action: iexecutor.ActionFailed, TaskID: taskID, Reason: diagnostic.Error(err).Error(), AttemptCount: 1, Evidence: BuildEvidence(result, diagnostic.Identity)})
					return
				}
				for _, control := range controls {
					if !sendEvent(ctx, ch, control) {
						return
					}
				}
			}
			e.emitTerminal(ctx, ch, taskID, result)
			return
		case <-ctx.Done():
			// Wait for result to avoid leaking goroutine, but do not emit terminal event.
			<-resultCh
			return
		case <-ticker.C:
			tail := string(ring.Bytes())
			if tail == "" || tail == lastTail {
				continue
			}
			lastTail = tail
			if !sendEvent(ctx, ch, iexecutor.ProgressEvent{
				Action:     iexecutor.ActionProgress,
				TaskID:     taskID,
				Percentage: 0,
				Message:    "running",
				Output:     tail,
			}) {
				<-resultCh
				return
			}
		}
	}
}

func (e *CLIExecutor) emitTerminal(ctx context.Context, ch chan<- iexecutor.Event, taskID string, result execproc.Result) {
	diagnostic := NewDiagnostic(e.AdapterKind, e.Binary)
	if failure, ok := ProcessObservationEvent(taskID, diagnostic.Identity, result); ok {
		sendEvent(ctx, ch, failure)
		return
	}
	if sendEnvironmentProblem(ctx, ch, taskID, result, diagnostic.Identity) {
		return
	}
	switch result.Class {
	case execproc.Success:
		if result.Err == nil || errors.Is(result.Err, exec.ErrWaitDelay) {

			sendEvent(ctx, ch, iexecutor.CompleteEvent{
				Action:   iexecutor.ActionComplete,
				TaskID:   taskID,
				Evidence: BuildEvidence(result, diagnostic.Identity),
			})
		}
	case execproc.ExitError:
		if loss := executor.CheckRunAuthority(ctx, nil); loss != nil {
			sendEvent(ctx, ch, iexecutor.FailedEvent{Action: iexecutor.ActionFailed, TaskID: taskID, Err: loss})
			return
		}
		sendEvent(ctx, ch, e.exitFailure(taskID, diagnostic, result))
	case execproc.StartError:
		sendEvent(ctx, ch, iexecutor.FailedEvent{
			Err:          result.Err,
			Action:       iexecutor.ActionFailed,
			TaskID:       taskID,
			Reason:       fmt.Sprintf("failed to start %s: %v", diagnostic.Identity, diagnostic.Error(result.Err)),
			AttemptCount: 1,
		})
	case execproc.Timeout:
		// The spec-level timeout fired and the subprocess was killed; the result
		// arrives here via resultCh (distinct from the parent-ctx cancellation in
		// pumpEvents, which intentionally emits nothing). Emit a terminal Failed so
		// callers waiting on the channel always get a terminal signal — partial
		// stdout/stderr is preserved as evidence.
		sendEvent(ctx, ch, iexecutor.FailedEvent{
			Action:       iexecutor.ActionFailed,
			TaskID:       taskID,
			Reason:       fmt.Sprintf("%s timed out after %s: %v", diagnostic.Identity, result.Duration, diagnostic.Error(result.Err)),
			AttemptCount: 1,
			Evidence:     BuildEvidence(result, diagnostic.Identity),
		})
	case execproc.Cancelled:
		// Cancellation can reach emitTerminal via resultCh even when the parent
		// context was cancelled, because pumpEvents' select between resultCh and
		// ctx.Done() is a race when both are ready (e.g. an already-cancelled
		// parent ctx). Honor the established contract deterministically regardless
		// of which case wins:
		//   - parent ctx cancelled (ctx.Err() != nil): the caller initiated the
		//     cancellation and expects NO terminal event — emit nothing.
		//   - otherwise: a cancellation the caller did not initiate; emit a
		//     terminal Failed so the caller is never left without a signal.
		if ctx.Err() != nil {
			return
		}
		sendEvent(ctx, ch, iexecutor.FailedEvent{
			Action:       iexecutor.ActionFailed,
			TaskID:       taskID,
			Reason:       fmt.Sprintf("%s cancelled: %v", diagnostic.Identity, diagnostic.Error(result.Err)),
			AttemptCount: 1,
			Evidence:     BuildEvidence(result, diagnostic.Identity),
		})
	}
}

func sendEnvironmentProblem(ctx context.Context, ch chan<- iexecutor.Event, taskID string, result execproc.Result, source string) bool {
	problem, status := DecodeEnvironmentProblem(result.Stdout, result.Stderr)
	switch status {
	case EnvironmentProblemFound:
		event := EnvironmentProblemFailedEvent(taskID, problem)
		event.Evidence = BuildEvidence(result, source)
		return sendEvent(ctx, ch, event)
	case EnvironmentProblemMalformed:
		event := MalformedEnvironmentProblemFailedEvent(taskID)
		event.Evidence = BuildEvidence(result, source)
		return sendEvent(ctx, ch, event)
	default:
		return false
	}
}

func sendEvent(ctx context.Context, ch chan<- iexecutor.Event, event iexecutor.Event) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case ch <- event:
		return true
	case <-ctx.Done():
		return false
	}
}
