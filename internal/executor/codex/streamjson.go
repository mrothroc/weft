package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/executor/cliexec"
)

const maxSessionLine = 1024 * 1024
const maxCommandHeader = 16 * 1024

// sessionCollector belongs to one invocation. Only the stdout writer mutates it;
// observation is called after execproc joined and closed that writer.
type sessionCollector struct {
	model, expected, id, reportedModel, text string
	pending                                  []byte
	omittedCommands                          uint64
	err                                      error
	completed, closed                        bool
	capture, tee                             io.Writer
	compacted, readingOutput, escaped        bool
	hexDigits, runeSize                      int
	runeBytes                                [utf8.UTFMax]byte
}

func newSessionCollector(model, expected string) *sessionCollector {
	return &sessionCollector{model: model, expected: expected}
}
func (c *sessionCollector) transform(capture, tee io.Writer) io.Writer {
	c.capture = capture
	c.tee = tee
	return c
}
func (c *sessionCollector) Write(p []byte) (int, error) {
	total := len(p)
	if c.closed {
		return 0, errors.New("native stdout already closed")
	}
	for len(p) > 0 && c.err == nil {
		index := bytes.IndexByte(p, '\n')
		size := len(p)
		if index >= 0 {
			size = index
		}
		c.consume(p[:size])
		if index < 0 || c.err != nil {
			break
		}
		c.finishLine()
		p = p[index+1:]
	}
	return total, nil
}

func (c *sessionCollector) consume(fragment []byte) {
	available := maxSessionLine - len(c.pending)
	if !c.compacted && len(fragment) > available {
		c.appendLine(fragment[:available])
		start := commandOutputStart(c.pending)
		if start == 0 {
			c.err = nativeFailure("NATIVE_OUTPUT_TOO_LARGE", "native stdout line exceeds limit", true)
			return
		}
		buffered := c.pending[start:]
		c.pending = c.pending[:start]
		c.compacted, c.readingOutput = true, true
		c.appendLine(c.outputSuffix(buffered))
		if c.err != nil {
			return
		}
		fragment = fragment[available:]
	}
	if c.readingOutput {
		fragment = c.outputSuffix(fragment)
	}
	c.appendLine(fragment)
}

func (c *sessionCollector) appendLine(fragment []byte) {
	if len(fragment) > maxSessionLine-len(c.pending) {
		c.err = nativeFailure("NATIVE_OUTPUT_TOO_LARGE", "native stdout line exceeds limit", true)
		return
	}
	size := len(c.pending) + len(fragment)
	if size > cap(c.pending) {
		buffer := make([]byte, len(c.pending), min(maxSessionLine, max(size, 2*cap(c.pending))))
		copy(buffer, c.pending)
		c.pending = buffer
	}
	c.pending = append(c.pending, fragment...)
}

// commandOutputStart recognizes the ordered header emitted by Codex. The
// offset is just past the opening quote. Zero leaves the overflow fail-closed.
func commandOutputStart(line []byte) int {
	header := line[:min(len(line), maxCommandHeader)]
	decoder := json.NewDecoder(bytes.NewReader(header))
	match := func(expected json.Token) bool {
		token, err := decoder.Token()
		return err == nil && token == expected
	}
	readString := func() bool {
		token, err := decoder.Token()
		_, ok := token.(string)
		return err == nil && ok
	}
	if !match(json.Delim('{')) || !match("type") || !match("item.completed") ||
		!match("item") || !match(json.Delim('{')) || !match("id") || !readString() ||
		!match("type") || !match("command_execution") || !match("command") || !readString() ||
		!match("aggregated_output") {
		return 0
	}
	value := bytes.TrimLeft(header[decoder.InputOffset():], " \t\r")
	if len(value) == 0 || value[0] != ':' {
		return 0
	}
	value = bytes.TrimLeft(value[1:], " \t\r")
	if len(value) == 0 || value[0] != '"' {
		return 0
	}
	return len(header) - len(value) + 1
}

// outputSuffix validates and discards one JSON string's content. Its closing
// quote and everything after it still belong to the regular record decoder.
func (c *sessionCollector) outputSuffix(fragment []byte) []byte {
	for i, b := range fragment {
		valid := true
		switch {
		case c.hexDigits > 0:
			valid = ('0' <= b && b <= '9') || ('a' <= b && b <= 'f') || ('A' <= b && b <= 'F')
			c.hexDigits--
		case c.escaped:
			c.escaped = false
			switch b {
			case 'u':
				c.hexDigits = 4
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			default:
				valid = false
			}
		case c.runeSize > 0 || b >= utf8.RuneSelf:
			c.runeBytes[c.runeSize] = b
			c.runeSize++
			if utf8.FullRune(c.runeBytes[:c.runeSize]) {
				_, size := utf8.DecodeRune(c.runeBytes[:c.runeSize])
				valid = size > 1
				c.runeSize = 0
			}
		case b == '\\':
			c.escaped = true
		case b == '"':
			c.readingOutput = false
			return fragment[i:]
		case b < 0x20:
			valid = false
		}
		if !valid {
			c.err = nativeFailure("NATIVE_OUTPUT_INVALID", "malformed native command output string", true)
			return nil
		}
	}
	return nil
}

func (c *sessionCollector) finishLine() {
	if c.compacted {
		if c.readingOutput || jsonstrict.Validate(c.pending, jsonstrict.WithMaxBytes(maxSessionLine)) != nil {
			c.err = nativeFailure("NATIVE_OUTPUT_INVALID", "malformed native stdout record", true)
			return
		}
	}
	c.line(c.pending)
	if c.compacted && c.err == nil {
		c.omittedCommands++
	}
	c.compacted = false
	c.pending = c.pending[:0]
}

func (c *sessionCollector) line(line []byte) {
	if c.err != nil {
		return
	}
	if _, status := cliexec.DecodeEnvironmentProblem(string(line)); status != cliexec.NoEnvironmentProblem {
		c.text = cliexec.SanitizeEnvironmentProblemText(string(line))
		if c.tee != nil {
			if _, err := io.WriteString(c.tee, c.text); err != nil {
				c.err = &coreexecutor.ExecutionFailureError{Reason: "NATIVE_OUTPUT_INVALID", Message: err.Error(), InspectionRequired: true, Err: err}
			}
		}
		return
	}
	var event struct {
		Type     string                      `json:"type"`
		ThreadID string                      `json:"thread_id"`
		Model    string                      `json:"model"`
		Item     struct{ Type, Text string } `json:"item"`
		Error    json.RawMessage             `json:"error"`
	}
	if err := json.Unmarshal(line, &event); err != nil {
		c.err = nativeFailure("NATIVE_OUTPUT_INVALID", "malformed native stdout record", true)
		return
	}
	if event.Type == "" {
		c.err = nativeFailure("NATIVE_OUTPUT_INVALID", "native stdout record type missing", true)
		return
	}
	if event.Model != "" {
		if event.Model != c.model {
			c.err = nativeFailure("NATIVE_MODEL_MISMATCH", fmt.Sprintf("native model contradicts resolved invocation: expected=%q reported=%q", c.model, event.Model), true)
			return
		}
		c.reportedModel = event.Model
	}
	switch event.Type {
	case "thread.started":
		if event.ThreadID == "" || (c.id != "" && c.id != event.ThreadID) || (c.expected != "" && event.ThreadID != c.expected) {
			c.err = nativeFailure("NATIVE_SESSION_ID_INVALID", "conflicting or missing native session id", true)
			return
		}
		c.id = event.ThreadID
	case "item.completed":
		if event.Item.Type == "agent_message" {
			c.text = event.Item.Text
			if c.tee != nil {
				if _, err := io.WriteString(c.tee, event.Item.Text); err != nil {
					c.err = &coreexecutor.ExecutionFailureError{Reason: "NATIVE_OUTPUT_INVALID", Message: err.Error(), InspectionRequired: true, Err: err}
				}
			}
		}
	case "turn.completed":
		c.completed = true
	case "turn.failed", "error":
		c.err = nativeFailure("NATIVE_TURN_FAILED", fmt.Sprintf("native execution failed: %s", event.Error), false)
	}
}
func (c *sessionCollector) Close() error {
	if c.closed {
		return c.err
	}
	c.closed = true
	if c.err == nil && len(c.pending) > 0 {
		c.err = nativeFailure("NATIVE_OUTPUT_INVALID", "unterminated native stdout record", true)
	}
	if c.err == nil && c.capture != nil {
		if _, err := io.WriteString(c.capture, c.text); err != nil {
			c.err = &coreexecutor.ExecutionFailureError{Reason: "NATIVE_OUTPUT_INVALID", Message: err.Error(), InspectionRequired: true, Err: err}
		}
	}
	return c.err
}
func (c *sessionCollector) observation() (string, error) {
	if c.err != nil {
		return "", c.err
	}
	if c.id == "" {
		return "", nativeFailure("NATIVE_SESSION_ID_INVALID", "native session identity missing", true)
	}
	if !c.completed {
		return "", nativeFailure("NATIVE_COMPLETION_MISSING", "native session completion missing", true)
	}
	return c.id, nil
}

func nativeFailure(reason, message string, inspection bool) error {
	return &coreexecutor.ExecutionFailureError{Reason: reason, Message: message, InspectionRequired: inspection}
}
