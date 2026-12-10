package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"strings"

	"wefthq.dev/weft/core/execproc"
	core "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/redaction"
)

// configureJSON installs launch-local output handling. Each recipe delegates
// the actual launch directly to the shared CLI executor.
func configureJSON(ctx context.Context, cli *cliexec.CLIExecutor) {
	stream := &invocationStream{ctx: ctx}
	cli.StdoutTransform = stream.transform
	cli.PrepareOutput = stream.prepareOutput
	cli.PrivatePrompt = true
	controls := cli.CollectedControls
	cli.CollectedControls = func(result execproc.Result) ([]executor.Event, error) {
		if result.Class == execproc.Success && result.Err != nil {
			return nil, streamFailure(core.EvidenceUnavailable, false)
		}
		if result.Class == execproc.ExitError || result.Class == execproc.Success {
			if observation := stream.observation(); observation.FailureCode != "" {
				code := observation.FailureCode
				// Without a provider classification from the stream, pi's own
				// refusal to start without a credential is still typed.
				if code == core.EvidenceUnavailable && result.Class == execproc.ExitError && refusedForCredential(result.Stderr) {
					code = core.EvidenceProviderAuth
				}
				return nil, streamFailure(code, stream.rateLimited)
			}
		}
		if controls != nil {
			return controls(result)
		}
		return nil, nil
	}
	// A normal nonzero exit without a provider classification remains a
	// non-retryable engine failure, as on the previous pi recipe.
	cli.ClassifyExit = func(string, string) string { return "" }
}

type invocationStream struct {
	ctx                                                 context.Context
	capture, tee                                        io.Writer
	matcher                                             *redaction.Matcher
	pending                                             []byte
	text                                                string
	count                                               uint32
	failure                                             string
	recordSeen, settled, invalid, overflow, rateLimited bool
	retrying                                            bool
	retryStartCount                                     uint32
	waitingRetry, lastAssistantSucceeded                bool
}

func (s *invocationStream) transform(capture, tee io.Writer) io.Writer {
	s.capture, s.tee = capture, tee
	return s
}

func (s *invocationStream) Write(p []byte) (int, error) {
	for remaining := p; len(remaining) > 0; {
		line, rest, found := bytes.Cut(remaining, []byte{'\n'})
		if !s.overflow && len(line) <= jsonstrict.DefaultMaxBytes-len(s.pending) {
			s.pending = append(s.pending, line...)
		} else {
			s.invalid, s.overflow = true, true
			s.pending = s.pending[:0]
		}
		if !found {
			break
		}
		if !s.overflow {
			s.readRecord(s.pending)
		}
		s.pending, s.overflow = s.pending[:0], false
		remaining = rest
	}
	return len(p), nil
}

func (s *invocationStream) Close() error {
	if len(s.pending) != 0 {
		s.invalid = true
	}
	if _, err := io.WriteString(s.capture, s.text); err != nil {
		s.invalid = true
	}
	core.PublishExecutionObservation(s.ctx, s.observation())
	return nil
}

type piRecord struct {
	Type                        string
	Version                     int
	ID                          string
	Message                     json.RawMessage
	Aborted, Success, WillRetry *bool
}

type piMessage struct {
	StopReason, ErrorMessage string
	Content                  []struct{ Type, Text string }
}

func (s *invocationStream) readRecord(line []byte) {
	var event piRecord
	if s.settled || jsonstrict.Validate(line) != nil || json.Unmarshal(line, &event) != nil || event.Type == "" {
		s.invalid = true
		return
	}
	if !s.recordSeen {
		s.recordSeen = true
		if event.Type != "session" || event.Version != 3 || event.ID == "" {
			s.invalid = true
		}
		return
	}
	switch event.Type {
	case "session", "error":
		s.invalid = true
	case "message_end":
		var envelope struct{ Role string }
		if json.Unmarshal(event.Message, &envelope) != nil || envelope.Role == "" {
			s.invalid = true
		} else if envelope.Role == "assistant" {
			var message piMessage
			if json.Unmarshal(event.Message, &message) != nil {
				s.invalid = true
			} else {
				s.readAssistant(message)
			}
		}
	case "agent_end":
		if event.WillRetry != nil && *event.WillRetry {
			s.waitingRetry = true
		}
	case "auto_retry_start":
		if !s.retrying {
			s.retryStartCount = s.count
		}
		s.retrying = true
	case "auto_retry_end":
		s.finishRetry(event.Success)
	case "agent_settled":
		s.settled = true
		if event.Aborted == nil || *event.Aborted || s.retrying || s.waitingRetry {
			s.invalid = true
		}
	}
}

func (s *invocationStream) readAssistant(message piMessage) {
	var text strings.Builder
	for _, block := range message.Content {
		if block.Type == "text" {
			text.WriteString(block.Text)
		}
	}
	s.text = s.matcher.ReplaceWithPolicy(text.String())
	if s.tee != nil && s.text != "" {
		if _, err := io.WriteString(s.tee, s.text+"\n"); err != nil {
			s.invalid = true
		}
	}

	s.lastAssistantSucceeded = false
	switch message.StopReason {
	case "stop", "toolUse", "length":
		// A length-limited reply proves one provider completion. Workflow gates
		// and the retained result still determine whether the work is done.
		if message.ErrorMessage != "" || s.count == math.MaxUint32 {
			s.invalid = true
		} else {
			s.count++
			s.lastAssistantSucceeded = true
		}
	case "error":
		code, rateLimited := classifyProviderError(message.ErrorMessage)
		if code == core.EvidenceUnavailable {
			s.invalid = true
		}
		if s.failure != core.EvidenceProviderAuth {
			s.failure = code
			s.rateLimited = rateLimited
		}
	default:
		s.invalid = true
	}
}

func (s *invocationStream) finishRetry(success *bool) {
	switch {
	case success == nil:
		s.invalid = true
	case !*success:
		if s.failure != core.EvidenceProviderAuth {
			s.failure = core.EvidenceProviderUnavailable
		}
	case s.retrying && s.lastAssistantSucceeded && s.count > s.retryStartCount && s.failure == core.EvidenceProviderUnavailable:
		s.failure, s.rateLimited = "", false
	default:
		s.invalid = true
	}
	s.retrying, s.waitingRetry = false, false
}

func (s *invocationStream) observation() core.ExecutionObservation {
	if s.invalid || !s.settled {
		// v1 requires a count on every wire invocation. Unknown stays nil
		// here, and the reporter will not serialize it or infer a zero.
		return core.ExecutionObservation{FailureCode: core.EvidenceUnavailable}
	}
	if s.failure != "" {
		return core.ExecutionObservation{SuccessfulCompletions: new(s.count), FailureCode: s.failure}
	}
	if s.count == 0 {
		return core.ExecutionObservation{SuccessfulCompletions: new(uint32), FailureCode: core.EvidenceZeroCompletions}
	}
	return core.ExecutionObservation{SuccessfulCompletions: new(s.count)}
}
