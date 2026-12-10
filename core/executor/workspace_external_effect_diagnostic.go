package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gitcompat"
)

// GitObservationError contains publication-safe command facts. It never retains
// a command, raw capture, environment, endpoint or path-bearing start error.
type GitObservationError struct {
	Subcommand, ArgvClass           string
	Args                            []string
	ExitCode                        *int
	Status                          string
	Stderr                          string
	StderrTruncated, StderrComplete bool
	StderrWithheldReason            string
	message                         string
	refFailure                      string
	cause                           error
	deadline                        time.Time
}

func (e *GitObservationError) head() string {
	head := "git=" + e.Subcommand + " argv_class=" + e.ArgvClass + " status=" + e.Status
	if e.ExitCode != nil {
		head += fmt.Sprintf(" exit=%d", *e.ExitCode)
	}
	return head
}
func (e *GitObservationError) Error() string {
	if e.message != "" {
		return e.message
	}
	return "git observation failed"
}
func (e *GitObservationError) Unwrap() error { return e.cause }

// Preserve a boundary that historically replaced its cause with opaque text.
// Diagnostic fields survive, but discarded classifications must not reappear.
func effectDiagnosticMessage(err error, message string) error {
	var facts *GitObservationError
	if !errors.As(err, &facts) {
		return errors.New(message)
	}
	copy := *facts
	copy.message = message
	if !errors.Is(copy.cause, context.DeadlineExceeded) {
		copy.cause = nil
	}
	return &copy
}

func boundedEffectDiagnostic(text string, limit int) (string, bool) {
	text = strings.ToValidUTF8(text, "�")
	if len(text) <= limit {
		return text, false
	}
	end := limit - len("…")
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "…", true
}

func effectCommandTemplate(args []string) (string, string, []string) {
	classes := map[string]string{"fsck": "repository_integrity", "cat-file": "object_enumeration", "rev-list": "object_closure", "rev-parse": "repository_identity", "config": "destination_configuration", "remote": "destination_discovery", "ls-remote": "ref_advertisement", "reflog": "reflog_inventory", "show-index": "pack_index", "ls-tree": "owned_object_verification", "for-each-ref": "committed_ref_inventory"}
	sub, class := "withheld", "other"
	skip := false
	for _, arg := range args {
		if skip {
			skip = false
			continue
		}
		if arg == "-c" {
			skip = true
			continue
		}
		if c, ok := classes[arg]; ok {
			sub, class = arg, c
			break
		}
	}
	fixed := map[string]bool{}
	for _, arg := range strings.Fields("--no-replace-objects --full --strict --no-references --no-reflogs --no-dangling --no-progress --path-format=absolute --git-common-dir --show-object-format --is-shallow-repository --includes --local --list --git-path --verify -e --batch-all-objects --batch-check=%(objectname) --unordered --all --objects --no-object-names --missing=error --format=%H --null --get-regexp --all --push --refs -- -c get-url show objects shallow info/grafts objects/info/alternates") {
		fixed[arg] = true
	}
	var safe []string
	for i, arg := range args {
		if len(safe) >= 32 {
			break
		}
		switch {
		case i > 0 && args[i-1] == "-c":
			safe = append(safe, "<operand>")
		case arg == sub || fixed[arg]:
			safe = append(safe, arg)
		case sub == "ls-remote" || sub == "remote":
			safe = append(safe, "<destination>")
		case sub == "rev-list":
			safe = append(safe, "<object>")
		default:
			safe = append(safe, "<operand>")
		}
	}
	return sub, class, safe
}

func effectCommandFailure(ctx context.Context, cmd *exec.Cmd, capture *execproc.Capture, runErr error, outputLimit bool) error {
	sub, class, args := effectCommandTemplate(cmd.Args[1:])
	d := &GitObservationError{Subcommand: sub, ArgvClass: class, Args: args, Status: "wait_failed", StderrComplete: capture.Complete(), StderrTruncated: capture.Truncated(), message: "git observation failed"}
	if state := cmd.ProcessState; state != nil {
		if code := state.ExitCode(); code >= 0 {
			d.ExitCode = &code
			d.Status = "exited"
		} else {
			d.Status = "signaled"
		}
	} else {
		d.Status = "start_failed"
	}
	if outputLimit {
		d.Status = "output_limit"
		d.message = "git observation exceeded byte limit"
	} else if runErr != nil && ctx.Err() != nil {
		d.cause = ctx.Err()
		d.message = ctx.Err().Error()
		d.Status = "canceled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			d.Status = "deadline"
			d.deadline, _ = ctx.Deadline()
		}
	}
	// The process error supplies status through ProcessState only. Its raw text
	// can contain an executable path and is deliberately never retained.
	sanitize, _ := ctx.Value(diagnosticSanitizerKey{}).(func(string) string)
	if class == "ref_advertisement" && d.StderrComplete && !d.StderrTruncated && d.Status == "exited" && d.ExitCode != nil && *d.ExitCode == 128 {
		d.refFailure = classifyEffectAdvertisement(capture.String())
	}
	switch {
	case !d.StderrComplete:
		d.StderrWithheldReason = "capture_incomplete"
	case d.StderrTruncated:
		d.StderrWithheldReason = "capture_overflow"
	case class == "ref_advertisement":
		d.StderrWithheldReason = "credential_transport"
	case sanitize == nil:
		d.StderrWithheldReason = "missing_policy"
	default:
		safe := sanitize(capture.String())
		if strings.HasPrefix(safe, "Diagnostic unavailable:") {
			d.StderrWithheldReason = "policy_refused"
		} else {
			var shortened bool
			d.Stderr, shortened = boundedEffectDiagnostic(safe, 4096)
			d.StderrTruncated = d.StderrTruncated || shortened
		}
	}
	if d.StderrWithheldReason != "" {
		d.Stderr = "<stderr withheld: " + d.StderrWithheldReason + ">"
	}
	return d
}

func effectProbeFailure(err error) error {
	var probe *gitcompat.DiagnosticError
	if !errors.As(err, &probe) {
		return err
	}
	d := &GitObservationError{Subcommand: probe.Subcommand, ArgvClass: probe.ArgvClass, Args: append([]string(nil), probe.Args...), Status: probe.Status, Stderr: probe.Stderr, StderrComplete: probe.StderrComplete, StderrTruncated: probe.StderrTruncated, StderrWithheldReason: probe.StderrWithheldReason, message: err.Error(), cause: err}
	if probe.ExitCode != nil {
		code := *probe.ExitCode
		d.ExitCode = &code
	}
	return d
}

func warnEffectCommandFailures(err error, reason string) {
	if endpoint, ok := err.(*effectEndpointFailure); ok {
		warnEffectCommandFailures(endpoint.err, endpoint.reason())
		return
	}
	if d, ok := err.(*GitObservationError); ok {
		var exit any
		if d.ExitCode != nil {
			exit = *d.ExitCode
		}
		slog.Warn("external effect observation unavailable", "code", "EXTERNAL_EFFECT_CHECK_UNAVAILABLE", "reason", reason, "git_subcommand", d.Subcommand, "git_argv_class", d.ArgvClass, "git_args", d.Args, "git_status", d.Status, "git_exit_code", exit, "git_stderr", d.Stderr, "git_stderr_truncated", d.StderrTruncated, "git_stderr_complete", d.StderrComplete, "git_stderr_withheld_reason", d.StderrWithheldReason)
		return
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			warnEffectCommandFailures(cause, reason)
		}
		return
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		warnEffectCommandFailures(wrapped.Unwrap(), reason)
	}
}

func effectTerminalQuestion(code string, evidence ExternalEffectEvidence, cause error) string {
	head := code + " reason=" + evidence.Reason
	if evidence.ErrorClass != "" {
		head += " error_class=" + string(evidence.ErrorClass)
	}
	head += evidence.ObservationFailureDiagnostic()
	head += effectQuestionRefs(evidence)
	var command *GitObservationError
	endpoint := selectEffectEndpoint(cause)
	if endpoint != nil {
		cause = endpoint.err
	}
	if errors.As(cause, &command) {
		head += " " + command.head()
	}
	detail := evidence.diagnostic(code)
	if endpoint != nil {
		detail = endpoint.Error()
	} else if command != nil {
		detail = command.Stderr
	}
	question, _ := boundedEffectDiagnostic(head+"; "+detail, 512)
	return question
}

func effectQuestionRefs(evidence ExternalEffectEvidence) string {
	var text string
	if ref := evidence.TriggeringRef(); ref != "" {
		text = fmt.Sprintf(" ref=%q", ref)
	}
	if refs := evidence.UnattributedRefs(); len(refs) > 0 {
		text += fmt.Sprintf(" unattributed_refs=%q", strings.Join(refs, ","))
	}
	if refs := evidence.UnknownRefs(); len(refs) > 0 {
		text += fmt.Sprintf(" unknown_refs=%q", strings.Join(refs, ","))
	}
	return text
}

type effectReadError struct {
	read string
	at   time.Time
	err  error
}

func (e *effectReadError) Error() string { return e.err.Error() }
func (e *effectReadError) Unwrap() error { return e.err }

func effectTimedRead(ctx context.Context, read string, err error) error {
	if !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return effectReadFailure(ctx, read, err)
}

func effectReadFailure(ctx context.Context, read string, err error) error {
	if err == nil {
		return err
	}
	var named *effectReadError
	if errors.As(err, &named) {
		return err
	}
	var deadline time.Time
	if errors.Is(err, context.DeadlineExceeded) {
		deadline, _ = ctx.Deadline()
		var command *GitObservationError
		if errors.As(err, &command) && !command.deadline.IsZero() {
			deadline = command.deadline
		}
	}
	return &effectReadError{read: read, at: deadline, err: err}
}

func (e *ExternalEffectEvidence) setObservationFailure(phase string, endpoint *effectEndpointFailure, err error) {
	e.ErrorClass = effectErrorClass(endpoint, err)
	if endpoint != nil {
		err = endpoint.err
	}
	var named *effectReadError
	var command *GitObservationError
	switch {
	case errors.As(err, &named):
		e.ObservationRead, e.ObservationDeadline = named.read, named.at
	case errors.As(err, &command) && e.ErrorClass == ExternalEffectErrorDeadline:
		e.ObservationRead, e.ObservationDeadline = command.ArgvClass, command.deadline
	default:
		return
	}
	e.ObservationPhase = phase
}

// ObservationFailureDiagnostic is safe to append to operator-facing outcomes.
func (e ExternalEffectEvidence) ObservationFailureDiagnostic() string {
	if e.ObservationRead == "" {
		return ""
	}
	message := " phase=" + e.ObservationPhase + " read=" + e.ObservationRead
	if !e.ObservationDeadline.IsZero() {
		// timefmt-format-allow: operator-facing diagnostic text, not a SQLite column
		message += " deadline=" + e.ObservationDeadline.UTC().Format(time.RFC3339Nano)
	}
	return message
}
