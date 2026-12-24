package claude

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"strings"

	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/redaction"
)

// unknownLineLogLimit bounds how many bytes of a valid-but-unrecognized JSON
// line are echoed to the log, so an unexpectedly large metadata line cannot
// flood the operator log.
const unknownLineLogLimit = 2048

// NewStreamJSONTextWriter builds the Claude stream-json stdout transform.
//
// The Claude worker/in-process surfaces run the CLI with
// `--print --verbose --output-format stream-json --include-partial-messages`,
// which emits newline-delimited JSON. This transform decodes that NDJSON and
// routes two different views to two sinks:
//
//   - tee (the live progress ring / verbosity mirror): assistant text_delta
//     fragments are forwarded AS THEY ARRIVE, so a coordinator watching the
//     worker sees incremental progress instead of a long silence — mirroring
//     how the Codex executor streams.
//   - capture (drives ParseOutput and gate evidence via result.Stdout): only
//     the CANONICAL FINAL assistant text is written — the last `result` line's
//     text when present, otherwise the last `assistant` message's concatenated
//     text blocks. This matches what plain `--print` (text mode) produced, so
//     the captured output fed to gate evaluation is unchanged. The final text
//     is buffered and flushed to capture exactly once on Close (execproc calls
//     Close after the subprocess exits).
//
// Non-JSON lines (e.g. a plain error string the CLI prints outside the JSON
// envelope, or a crash trace) are passed through verbatim to BOTH sinks so the
// gate can still observe them and the operator still sees them live.
//
// The returned writer is what execproc sets as cmd.Stdout. tee may be nil (no
// live mirror configured); capture is guarded for safety.
func NewStreamJSONTextWriter(capture, tee io.Writer) io.Writer {
	return newStreamJSONTextWriter(capture, tee)
}

// newStreamJSONTextWriter is the typed constructor the in-process claude recipe
// uses to read back the accumulated StreamFailure after the run, so it can map
// the classification into the retained engine-exit diagnostic. The exported
// constructor keeps ordinary callers on io.Writer.
func newStreamJSONTextWriter(capture, tee io.Writer) *streamJSONTextWriter {
	if capture == nil {
		capture = io.Discard
	}
	if tee == nil {
		tee = io.Discard
	}
	return &streamJSONTextWriter{capture: capture, tee: tee}
}

type streamJSONTextWriter struct {
	capture io.Writer
	tee     io.Writer

	pending []byte

	// finalText is the most recent canonical final text observed (a `result`
	// line, or an `assistant` message's text). The LAST one observed wins; it is
	// flushed to capture once on Close, so result.Stdout equals exactly the
	// canonical final text (matching plain --print). Passthrough (non-JSON)
	// bytes are written to capture immediately — see writePassthrough.
	finalText string
	haveFinal bool

	// passthrough accumulates raw non-JSON output already written to capture, so
	// Close does not double-write final text after a passthrough-only run.
	wrotePassthrough bool

	// sawTee tracks whether any decoded text reached the live tee, so a
	// final-only message (no deltas) can still be mirrored live.
	sawTee bool

	// failure holds the typed classification of the machine-readable error
	// envelope seen so far (last one wins). execproc hands this transform only
	// writers, never the finished Result, so the classification is rendered into
	// the CAPTURED text at Close — that is what makes it reach the failure reason
	// on both the in-process and worker surfaces.
	failure StreamFailure

	closed bool
}

// Compile-time checks: the transform must satisfy io.Writer (for cmd.Stdout)
// and io.Closer (so execproc can flush the buffered final to capture).
var (
	_ io.Writer = (*streamJSONTextWriter)(nil)
	_ io.Closer = (*streamJSONTextWriter)(nil)
)

func (w *streamJSONTextWriter) Write(p []byte) (int, error) {
	// processedFromP reports how many bytes of THIS p have been consumed off the
	// front of w.pending so far, so an early handleLine error returns proper
	// io.Writer bytes-processed semantics (n < len(p)) rather than over-claiming
	// the whole slice. prevPending bytes belonged to an earlier Write and are not
	// counted against p.
	prevPending := len(w.pending)
	w.pending = append(w.pending, p...)
	var consumedTotal int
	processedFromP := func() int {
		n := consumedTotal - prevPending
		if n < 0 {
			n = 0
		}
		if n > len(p) {
			n = len(p)
		}
		return n
	}

	for {
		idx := bytes.IndexByte(w.pending, '\n')
		if idx < 0 {
			break
		}
		line := append([]byte(nil), w.pending[:idx]...)
		w.pending = w.pending[idx+1:]
		if err := w.handleLine(line, true); err != nil {
			// The failing line is not counted as processed: n reflects only the
			// bytes successfully handled before it. Discard the rest of the buffer
			// (the failing line plus any still-buffered tail of THIS Write) so the
			// writer never retains bytes beyond n: the caller owns p[n:] and may
			// retry it, and Close must not reprocess a tail we reported unconsumed.
			w.pending = w.pending[:0]
			return processedFromP(), err
		}
		consumedTotal += idx + 1
	}

	// A trailing line without a newline that already parses as complete JSON
	// (the CLI's final line may lack a terminating newline before EOF).
	trimmed := bytes.TrimSpace(w.pending)
	if len(trimmed) > 0 && json.Valid(trimmed) {
		line := append([]byte(nil), w.pending...)
		consumed := len(w.pending)
		w.pending = w.pending[:0]
		if err := w.handleLine(line, false); err != nil {
			return processedFromP(), err
		}
		consumedTotal += consumed
	}

	return len(p), nil
}

// Close flushes the buffered canonical final text to capture and forwards any
// leftover non-JSON bytes. It is idempotent.
func (w *streamJSONTextWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true

	// Any leftover pending bytes that never completed a JSON line are routed
	// through handleLine, which passes non-JSON through verbatim (e.g. a final
	// error line with no newline), records a trailing canonical final, and logs
	// an unrecognized-but-valid JSON line instead of dropping it.
	if rest := bytes.TrimRight(w.pending, "\r\n"); len(rest) > 0 {
		w.pending = w.pending[:0]
		if err := w.handleLine(rest, false); err != nil {
			return err
		}
	}

	// Flush the buffered canonical final to capture. If passthrough bytes were
	// already written to capture (a mixed JSON + plain-text stream, which is
	// unexpected), the final is appended so the gate still sees the
	// authoritative answer.
	if w.haveFinal {
		if err := writeAll(w.capture, []byte(w.finalText)); err != nil {
			return err
		}
	}

	// Render the classified failure AFTER the canonical text so the operator's
	// reason leads with the human answer and then carries the branchable typed
	// signal. execproc gives this transform no access to the finished Result, so
	// the capture is the only channel through which the classification reaches
	// callers that build a failure reason.
	if signal := w.failure.OperatorSignal(); signal != "" {
		if w.haveFinal {
			if err := writeAll(w.capture, []byte("\n")); err != nil {
				return err
			}
		}
		return writeAll(w.capture, []byte(signal))
	}
	return nil
}

func (w *streamJSONTextWriter) handleLine(line []byte, hadNewline bool) error {
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return nil
	}

	// Decode ONCE per line and share the decoded value between text
	// classification and failure-envelope observation. This is the per-line
	// streaming hot path, so a second json.Unmarshal here would double decode
	// cost for every line of every run.
	sl, decodeErr := decodeStreamLine(trimmed)
	if decodeErr != nil {
		// Not JSON at all — pass the raw line through to BOTH sinks so a plain
		// error/crash line is visible live AND captured for the gate.
		raw := line
		if hadNewline {
			raw = append(append([]byte(nil), line...), '\n')
		}
		return w.writePassthrough(raw)
	}

	text, kind := classifyStreamLine(sl)

	// Classify any machine-readable failure envelope on this line. This runs for
	// every recognized line because the markers are split across the assistant
	// and result lines, while the result line's text is also the canonical final.
	w.observeFailureEnvelope(sl)

	if kind == streamTextUnknown {
		// Valid JSON whose `type` we have no case for (CLI metadata, an error
		// envelope, a future message shape). Previously dropped silently; surface
		// it to the log so it is not invisible. It is deliberately NOT forwarded to
		// the tee/capture, which would break the canonical-final contract and flood
		// the progress mirror with structural noise.
		w.logUnknownLine(trimmed)
		return nil
	}
	if text == "" || kind == streamTextNone {
		// Recognized structural noise we intentionally filter (system init,
		// tool_use / content_block_start, a text-less assistant turn).
		return nil
	}

	switch kind {
	case streamTextDelta:
		// Live, incremental — only to the tee. The canonical final goes to
		// capture on Close, so deltas are never written to capture (no dupes).
		return w.writeTee([]byte(text))
	case streamTextFinal:
		// Record the canonical final (last one wins). If no deltas ever reached
		// the tee (final-only message), mirror it live so the view isn't empty.
		w.finalText = text
		w.haveFinal = true
		if !w.sawTee {
			return w.writeTee([]byte(text))
		}
		return nil
	}
	return nil
}

func (w *streamJSONTextWriter) writeTee(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	w.sawTee = true
	return writeAll(w.tee, p)
}

// observeFailureEnvelope merges the machine-readable error markers from one
// ALREADY-DECODED NDJSON line into the writer's accumulated classification.
//
// Taking the decoded streamLine rather than the raw bytes is deliberate: the
// caller already decoded the line to classify its text, and re-decoding here
// would double the per-line decode cost on the streaming hot path.
//
// The envelope is spread across two lines (measured on claude 2.1.267): the
// `error` marker rides the assistant line while `is_error`/`api_error_status`
// ride the result line, so this must MERGE rather than take the last line
// wholesale. Merge semantics live in mergeFailureEnvelope so the transform and
// the batch classifier cannot drift.
func (w *streamJSONTextWriter) observeFailureEnvelope(sl streamLine) {
	mergeFailureEnvelope(&w.failure, sl)
}

// writePassthrough forwards bytes that are not decodable Claude JSON to both
// sinks (live visibility + gate capture).
func (w *streamJSONTextWriter) writePassthrough(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	if err := writeAll(w.tee, p); err != nil {
		return err
	}
	w.sawTee = true
	w.wrotePassthrough = true
	return writeAll(w.capture, p)
}

// logUnknownLine surfaces a valid-but-unrecognized JSON line to the log so CLI
// metadata or error envelopes are visible to operators instead of being
// silently discarded. The line is truncated to bound log volume.
func (w *streamJSONTextWriter) logUnknownLine(line []byte) {
	truncated := false
	logged := line
	if len(logged) > unknownLineLogLimit {
		logged = logged[:unknownLineLogLimit]
		truncated = true
	}
	logged = []byte(redaction.SanitizeDiagnostic(cliexec.SanitizeEnvironmentProblemText(string(logged))))
	slog.Debug("claude stream-json: unrecognized JSON line",
		"line", string(logged),
		"truncated", truncated,
	)
}

func writeAll(dst io.Writer, p []byte) error {
	n, err := dst.Write(p)
	if err != nil {
		return err
	}
	if n != len(p) {
		return io.ErrShortWrite
	}
	return nil
}

type streamTextKind int

const (
	// streamTextNone: a line whose `type` we recognize but which carries no
	// canonical text we forward (system init, tool_use / content_block_start, a
	// text-less assistant turn). Intentionally filtered from tee + capture.
	streamTextNone streamTextKind = iota
	// streamTextDelta: an incremental assistant text_delta fragment (live tee).
	streamTextDelta
	// streamTextFinal: the canonical final assistant/result text (capture).
	streamTextFinal
	// streamTextUnknown: valid JSON whose top-level `type` we have no case for
	// (or which has no `type`). Surfaced to the log rather than dropped silently.
	streamTextUnknown
)

// streamLine is the decode target for one NDJSON line. Every shape-sensitive
// field is json.RawMessage so a single json.Unmarshal succeeds for ANY valid
// JSON object — including an unrecognized envelope that happens to reuse a known
// field name with an unexpected shape (e.g. {"type":"error","result":{...}}).
// Those are classified streamTextUnknown and surfaced to the log, NOT misread as
// non-JSON and forwarded verbatim into the canonical capture/tee streams. Only
// the nested field actually needed for the matched type is decoded further, so
// the common delta and result paths cost one top-level decode plus one tiny
// targeted decode.
type streamLine struct {
	Type    json.RawMessage `json:"type"`
	Event   json.RawMessage `json:"event"`   // type == "stream_event"
	Message json.RawMessage `json:"message"` // type == "assistant"
	Content json.RawMessage `json:"content"` // type == "assistant" (no message wrapper)
	Result  json.RawMessage `json:"result"`  // type == "result"

	// Machine-readable failure envelope. These are present on the CLI's error
	// lines and were previously decoded nowhere, so a provider rejection was
	// only distinguishable by reading the human-readable sentence. RawMessage
	// keeps the single-decode property: an envelope that reuses a known field
	// name with an unexpected shape still unmarshals here and is classified by
	// the targeted readers, not misread as a hard error.
	Error             json.RawMessage `json:"error"`                // e.g. "model_not_found"
	IsAPIErrorMessage json.RawMessage `json:"is_api_error_message"` // bool
	IsError           json.RawMessage `json:"is_error"`             // bool (result line)
	APIErrorStatus    json.RawMessage `json:"api_error_status"`     // int (e.g. 404)
}

type streamEvent struct {
	Type  string          `json:"type"`
	Delta json.RawMessage `json:"delta"`
}

type streamDelta struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type streamMessage struct {
	Content json.RawMessage `json:"content"`
}

// contentBlock is one element of an assistant content array.
type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// extractStreamJSONText decodes one NDJSON line and classifies it. A line that
// is not a valid JSON object returns a non-nil error so the caller can pass it
// through verbatim (a plain error/crash line); a valid JSON object whose `type`
// we do not handle — or whose recognized fields have an unexpected shape —
// returns streamTextUnknown so the caller can surface it to the log instead of
// dropping it or polluting the canonical streams.
//
// This composes decodeStreamLine + classifyStreamLine, which is what the hot
// path in handleLine does inline so it can share ONE decode with envelope
// observation. Kept as a single-call entry point for decode/classify tests.
func extractStreamJSONText(line []byte) (string, streamTextKind, error) {
	sl, err := decodeStreamLine(line)
	if err != nil {
		return "", streamTextNone, err
	}
	text, kind := classifyStreamLine(sl)
	return text, kind, nil
}

// decodeStreamLine decodes one NDJSON line into a streamLine. A line that is not
// a valid JSON object returns a non-nil error so the caller can pass it through
// verbatim as a plain error/crash line.
func decodeStreamLine(line []byte) (streamLine, error) {
	var sl streamLine
	if err := json.Unmarshal(line, &sl); err != nil {
		return streamLine{}, err
	}
	return sl, nil
}

// classifyStreamLine derives the display text and kind from an ALREADY-DECODED
// line. It has no error return because the only failure mode — the line not
// being a JSON object — is decided by decodeStreamLine; callers that decoded
// themselves use that error instead of re-decoding here.
func classifyStreamLine(sl streamLine) (string, streamTextKind) {
	msgType, ok := readRawString(sl.Type)
	if !ok {
		// Valid JSON object but `type` is absent or not a string — unrecognized.
		return "", streamTextUnknown
	}

	switch msgType {
	case "stream_event":
		// Only content_block_delta -> text_delta carries live text; any other
		// event shape is recognized structural noise.
		if text, kind := textFromEvent(sl.Event); kind != streamTextNone {
			return text, kind
		}
		return "", streamTextNone
	case "assistant":
		if text := textFromMessage(sl.Message); text != "" {
			return text, streamTextFinal
		}
		if text := textFromContentRaw(sl.Content); text != "" {
			return text, streamTextFinal
		}
		return "", streamTextNone
	case "result":
		if text, ok := readRawString(sl.Result); ok && text != "" {
			return text, streamTextFinal
		}
		return "", streamTextNone
	case "system", "user":
		// Recognized envelope types that never carry canonical assistant text.
		return "", streamTextNone
	default:
		// Valid JSON we do not recognize (unknown type) — surface, not drop.
		return "", streamTextUnknown
	}
}

// textFromEvent resolves a stream_event payload to its incremental text_delta
// text, tolerating any non-delta event shape as recognized noise.
func textFromEvent(raw json.RawMessage) (string, streamTextKind) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", streamTextNone
	}
	var event streamEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return "", streamTextNone
	}
	if event.Type != "content_block_delta" || len(bytes.TrimSpace(event.Delta)) == 0 {
		return "", streamTextNone
	}
	var delta streamDelta
	if err := json.Unmarshal(event.Delta, &delta); err != nil {
		return "", streamTextNone
	}
	if delta.Type != "text_delta" {
		return "", streamTextNone
	}
	return delta.Text, streamTextDelta
}

// textFromMessage resolves an assistant `message` wrapper to its content text.
func textFromMessage(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var msg streamMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return ""
	}
	return textFromContentRaw(msg.Content)
}

// readRawString reads a json.RawMessage as a string, reporting ok=false when the
// field is absent or is not a JSON string (an unexpected shape, not a hard
// error).
func readRawString(raw json.RawMessage) (string, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

// textFromContentRaw resolves assistant content, which may be a bare JSON string
// or an array of content blocks. The string case needs no further decode; the
// array case is one additional decode (unavoidable given the polymorphism).
func textFromContentRaw(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return ""
		}
		return text
	}
	if trimmed[0] == '{' {
		var block contentBlock
		if err := json.Unmarshal(trimmed, &block); err != nil {
			return ""
		}
		if block.Type != "text" {
			return ""
		}
		return block.Text
	}
	if trimmed[0] != '[' {
		return ""
	}

	var blocks []contentBlock
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return ""
	}
	var out strings.Builder
	for _, block := range blocks {
		if block.Type == "text" {
			out.WriteString(block.Text)
		}
	}
	return out.String()
}
