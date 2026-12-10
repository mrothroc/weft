package claude

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/executor/executortest"
)

// recordingWriter records each Write as a separate chunk so tests can assert
// that text reaches the live tee incrementally (before the final line).
type recordingWriter struct {
	chunks []string
}

func (w *recordingWriter) Write(p []byte) (int, error) {
	w.chunks = append(w.chunks, string(p))
	return len(p), nil
}

func (w *recordingWriter) String() string {
	return strings.Join(w.chunks, "")
}

// closeWriter Closes the transform if it implements io.Closer, mirroring what
// execproc does after the subprocess exits (flushes the buffered final to
// capture).
func closeWriter(t *testing.T, w io.Writer) {
	t.Helper()
	if c, ok := w.(io.Closer); ok {
		if err := c.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
}

// TestStreamJSONTextWriter_LiveDeltasToTee_CanonicalFinalToCapture verifies the
// core contract: assistant text_delta fragments stream to the TEE incrementally
// as lines arrive, while the CAPTURE sink receives only the canonical final text
// (matching plain --print) flushed on Close.
func TestStreamJSONTextWriter_LiveDeltasToTee_CanonicalFinalToCapture(t *testing.T) {
	var capture bytes.Buffer
	var tee recordingWriter
	w := NewStreamJSONTextWriter(&capture, &tee)

	lines := []string{
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Step 1 "}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"of 2"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","name":"Edit"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"file_path\""}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":" done"}}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Step 1 of 2"},{"type":"tool_use","name":"Edit"},{"type":"text","text":" done"}]}}`,
		`{"type":"result","subtype":"success","result":"Step 1 of 2 done","duration_ms":12}`,
	}

	// system line -> nothing on either sink.
	mustWriteLine(t, w, lines[0])
	if tee.String() != "" {
		t.Fatalf("system line should be filtered from tee, got %q", tee.String())
	}
	if capture.Len() != 0 {
		t.Fatalf("system line should not reach capture, got %q", capture.String())
	}

	// first delta -> exactly one live tee write, nothing to capture yet.
	mustWriteLine(t, w, lines[1])
	if got := tee.String(); got != "Step 1 " {
		t.Fatalf("first delta not streamed live to tee: got %q", got)
	}
	if len(tee.chunks) != 1 {
		t.Fatalf("first delta should be one live write, chunks=%#v", tee.chunks)
	}
	if capture.Len() != 0 {
		t.Fatalf("capture must stay empty until Close, got %q", capture.String())
	}

	for _, line := range lines[2:] {
		mustWriteLine(t, w, line)
	}

	// Before Close, capture is still empty (final is buffered).
	if capture.Len() != 0 {
		t.Fatalf("capture should be empty before Close, got %q", capture.String())
	}

	closeWriter(t, w)

	// Tee saw the live deltas; tool_use / input_json / result noise filtered out.
	if got, want := tee.String(), "Step 1 of 2 done"; got != want {
		t.Fatalf("tee stream = %q, want %q", got, want)
	}
	if strings.Contains(tee.String(), "tool_use") || strings.Contains(tee.String(), "duration_ms") {
		t.Fatalf("non-assistant JSON leaked into tee: %q", tee.String())
	}

	// Capture is exactly the canonical final result text (what plain --print
	// produced) — NOT a concatenation of every turn.
	if got, want := capture.String(), "Step 1 of 2 done"; got != want {
		t.Fatalf("captured final = %q, want canonical final %q", got, want)
	}
}

// TestStreamJSONTextWriter_MultiAssistantThenResult is the regression for the
// review finding: multiple assistant turns (e.g. "7" then the full answer) plus
// a final result line must capture ONLY the last canonical result, not the
// poisoned concatenation of all turns.
func TestStreamJSONTextWriter_MultiAssistantThenResult(t *testing.T) {
	final := "The answer is 7. (with explanation)"
	var capture bytes.Buffer
	var tee recordingWriter
	w := NewStreamJSONTextWriter(&capture, &tee)

	lines := []string{
		`{"type":"system","subtype":"init"}`,
		// First turn: a short delta + short assistant message.
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"7"}}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"7"}]}}`,
		// Tool turn.
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"Read"}}}`,
		// Second turn: longer delta + assistant message that is NOT a prefix-extension of "7".
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"The answer is 7. (with explanation)"}}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"The answer is 7. (with explanation)"}]}}`,
		// Canonical final result line.
		`{"type":"result","subtype":"success","result":"The answer is 7. (with explanation)"}`,
	}
	for _, line := range lines {
		mustWriteLine(t, w, line)
	}
	closeWriter(t, w)

	if got := capture.String(); got != final {
		t.Fatalf("captured = %q, want canonical final %q (must not be poisoned by earlier turns)", got, final)
	}
	// ParseOutput of the captured text yields the same kind of event as plain text.
	if !containsEventKind(ParseOutput(capture.String()), executor.CompleteEvent{}) {
		t.Fatalf("captured final did not parse as completion: %#v", ParseOutput(capture.String()))
	}
}

// TestStreamJSONTextWriter_ReassembledTextParsesLikePlainOutput verifies the
// captured canonical text matches the plain text byte-for-byte and parses to the
// same event class for completion/failure/escalation/progress shapes.
func TestStreamJSONTextWriter_ReassembledTextParsesLikePlainOutput(t *testing.T) {
	tests := []struct {
		name string
		text string
		want any
	}{
		{"complete", "All tests pass. Implementation complete.", executor.CompleteEvent{}},
		{"failed", "Error: compilation failed", executor.FailedEvent{}},
		{"escalate", "I need clarification on the API contract.", executor.EscalateEvent{}},
		{"progress", "Step 2 of 4: implementing handlers\n50% complete", executor.ProgressEvent{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var capture bytes.Buffer
			var tee bytes.Buffer
			w := NewStreamJSONTextWriter(&capture, &tee)

			for _, chunk := range splitForTest(tt.text) {
				mustWriteLine(t, w, `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`+jsonStringForTest(chunk)+`}}}`)
			}
			mustWriteLine(t, w, `{"type":"result","subtype":"success","result":`+jsonStringForTest(tt.text)+`}`)
			closeWriter(t, w)

			if got := capture.String(); got != tt.text {
				t.Fatalf("captured text = %q, want %q", got, tt.text)
			}
			if got := tee.String(); got != tt.text {
				t.Fatalf("tee text = %q, want incremental %q", got, tt.text)
			}
			assertSameParseEvent(t, ParseOutput(capture.String()), ParseOutput(tt.text), tt.want)
		})
	}
}

// TestStreamJSONTextWriter_FinalOnlyNoDeltas covers a final assistant message
// with no text_delta events: the canonical text must reach BOTH capture (gate)
// and the tee (so the live view isn't empty), and multiple text blocks join.
func TestStreamJSONTextWriter_FinalOnlyNoDeltas(t *testing.T) {
	var capture bytes.Buffer
	var tee bytes.Buffer
	w := NewStreamJSONTextWriter(&capture, &tee)

	lines := []string{
		`{"type":"system","subtype":"init"}`,
		`{"type":"stream_event","event":{"type":"message_start","message":{"role":"assistant"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"Read"}}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Read"},{"type":"text","text":"First block."},{"type":"text","text":" Second block."}]}}`,
		`{"type":"result","subtype":"success","result":"First block. Second block."}`,
	}
	for _, line := range lines {
		mustWriteLine(t, w, line)
	}
	closeWriter(t, w)

	const want = "First block. Second block."
	if got := capture.String(); got != want {
		t.Fatalf("captured = %q, want %q", got, want)
	}
	if got := tee.String(); got != want {
		t.Fatalf("tee (final-only mirror) = %q, want %q", got, want)
	}
}

// TestStreamJSONTextWriter_NonJSONPassthrough verifies a plain (non-JSON) line
// — e.g. a CLI error printed outside the JSON envelope — reaches BOTH sinks so
// the gate can still see it.
func TestStreamJSONTextWriter_NonJSONPassthrough(t *testing.T) {
	var capture bytes.Buffer
	var tee bytes.Buffer
	w := NewStreamJSONTextWriter(&capture, &tee)

	mustWriteLine(t, w, `Error: claude CLI failed to start`)
	closeWriter(t, w)

	const want = "Error: claude CLI failed to start\n"
	if got := capture.String(); got != want {
		t.Fatalf("captured passthrough = %q, want %q", got, want)
	}
	if got := tee.String(); got != want {
		t.Fatalf("tee passthrough = %q, want %q", got, want)
	}
	if !containsEventKind(ParseOutput(capture.String()), executor.FailedEvent{}) {
		t.Fatalf("passthrough error should parse as failure: %#v", ParseOutput(capture.String()))
	}
}

// TestStreamJSONTextWriter_FinalLineNoTrailingNewline covers the json.Valid
// pending path: the last line arrives without a terminating newline.
func TestStreamJSONTextWriter_FinalLineNoTrailingNewline(t *testing.T) {
	var capture bytes.Buffer
	var tee bytes.Buffer
	w := NewStreamJSONTextWriter(&capture, &tee)

	// Delta with newline, then a final result line WITHOUT a trailing newline.
	mustWriteLine(t, w, `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Done."}}}`)
	if _, err := w.Write([]byte(`{"type":"result","subtype":"success","result":"Done."}`)); err != nil {
		t.Fatalf("write final no-newline: %v", err)
	}
	closeWriter(t, w)

	if got := capture.String(); got != "Done." {
		t.Fatalf("captured = %q, want %q", got, "Done.")
	}
	if got := tee.String(); got != "Done." {
		t.Fatalf("tee = %q, want %q", got, "Done.")
	}
}

// TestStreamJSONTransformThroughCLIExecution exercises the full path through
// cliexec.Run: a fake claude that prints stream-json lines, with the transform
// wired exactly as the executor wires it. result.Stdout must be the canonical
// final text and parse like plain --print.
func TestStreamJSONTransformThroughCLIExecution(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}

	final := "Step 2 of 4: testing\n50% complete\nAll tests pass. Implementation complete."
	script := writeClaudeScript(t, "cat >/dev/null\ncat <<'EOF'\n"+strings.Join(streamJSONLinesForTest(final), "\n")+"\nEOF\n")

	result := cliexec.Run(context.Background(), cliexec.Invocation{
		Binary:          script,
		Args:            streamJSONArgs(),
		Stdin:           strings.NewReader("prompt"),
		Timeout:         executortest.Timeout(),
		StdoutTransform: NewStreamJSONTextWriter,
	})
	if result.Class != execproc.Success {
		t.Fatalf("result class = %v, err=%v stderr=%q", result.Class, result.Err, result.Stderr)
	}
	if result.Stdout != final {
		t.Fatalf("captured stdout = %q, want canonical final %q", result.Stdout, final)
	}

	events := ParseOutput(result.Stdout)
	if !containsEventKind(events, executor.ProgressEvent{}) {
		t.Fatalf("expected captured stdout to parse as progress, events=%#v", events)
	}
	if !containsEventKind(events, executor.CompleteEvent{}) {
		t.Fatalf("expected captured stdout to parse as completion, events=%#v", events)
	}
}

func mustWriteLine(t *testing.T, w io.Writer, line string) {
	t.Helper()
	if _, err := w.Write([]byte(line + "\n")); err != nil {
		t.Fatalf("write %q: %v", line, err)
	}
}

func splitForTest(s string) []string {
	if len(s) < 2 {
		return []string{s}
	}
	mid := len(s) / 2
	return []string{s[:mid], s[mid:]}
}

func streamJSONLinesForTest(text string) []string {
	lines := []string{`{"type":"system","subtype":"init"}`}
	for _, chunk := range splitForTest(text) {
		lines = append(lines, `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`+jsonStringForTest(chunk)+`}}}`)
	}
	lines = append(lines, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":`+jsonStringForTest(text)+`}]}}`)
	lines = append(lines, `{"type":"result","subtype":"success","result":`+jsonStringForTest(text)+`,"duration_ms":1}`)
	return lines
}

func jsonStringForTest(s string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return `"` + replacer.Replace(s) + `"`
}

func assertSameParseEvent(t *testing.T, got, want []executor.Event, wantKind any) {
	t.Helper()
	if !containsEventKind(got, wantKind) {
		t.Fatalf("transformed output parsed as %T; events=%#v", wantKind, got)
	}
	if !containsEventKind(want, wantKind) {
		t.Fatalf("plain output did not parse as expected %T; events=%#v", wantKind, want)
	}
}

func containsEventKind(events []executor.Event, kind any) bool {
	for _, event := range events {
		switch kind.(type) {
		case executor.CompleteEvent:
			if _, ok := event.(executor.CompleteEvent); ok {
				return true
			}
		case executor.FailedEvent:
			if _, ok := event.(executor.FailedEvent); ok {
				return true
			}
		case executor.EscalateEvent:
			if _, ok := event.(executor.EscalateEvent); ok {
				return true
			}
		case executor.ProgressEvent:
			if _, ok := event.(executor.ProgressEvent); ok {
				return true
			}
		}
	}
	return false
}

// errAfterN is an io.Writer that fails on the Nth write (1-based), used to
// drive an early handleLine error so Write's bytes-processed accounting can be
// asserted.
type errAfterN struct {
	n     int
	count int
}

func (w *errAfterN) Write(p []byte) (int, error) {
	w.count++
	if w.count >= w.n {
		return 0, errBoom
	}
	return len(p), nil
}

var errBoom = errors.New("boom")

// captureLogs swaps in a buffer-backed slog default for the duration of fn and
// returns what was logged.
func captureLogs(t *testing.T, level slog.Level, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: level})))
	defer slog.SetDefault(orig)
	fn()
	return buf.String()
}

// TestStreamJSONTextWriter_DecodesLineOnce is a behavioral regression for the
// single-decode collapse: the common delta and result paths still classify
// correctly, and a content array with mixed block types reassembles only the
// text blocks (proving the polymorphic content decode survived the rewrite).
func TestStreamJSONTextWriter_DecodesLineOnce(t *testing.T) {
	cases := []struct {
		name      string
		line      string
		wantText  string
		wantKind  streamTextKind
		wantError bool
	}{
		{
			name:     "text_delta",
			line:     `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}}`,
			wantText: "hi", wantKind: streamTextDelta,
		},
		{
			name:     "non-text delta filtered",
			line:     `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{"}}}`,
			wantText: "", wantKind: streamTextNone,
		},
		{
			name:     "result",
			line:     `{"type":"result","subtype":"success","result":"final answer"}`,
			wantText: "final answer", wantKind: streamTextFinal,
		},
		{
			name:     "assistant content array mixed blocks",
			line:     `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"X"},{"type":"text","text":"a"},{"type":"text","text":"b"}]}}`,
			wantText: "ab", wantKind: streamTextFinal,
		},
		{
			name:     "assistant content bare string",
			line:     `{"type":"assistant","message":{"role":"assistant","content":"plain"}}`,
			wantText: "plain", wantKind: streamTextFinal,
		},
		{
			name:     "system is recognized noise",
			line:     `{"type":"system","subtype":"init"}`,
			wantText: "", wantKind: streamTextNone,
		},
		{
			name:     "unknown type surfaced",
			line:     `{"type":"telemetry","cost_usd":0.01}`,
			wantText: "", wantKind: streamTextUnknown,
		},
		{
			name:     "no type is unknown",
			line:     `{"foo":"bar"}`,
			wantText: "", wantKind: streamTextUnknown,
		},
		{
			// Regression: an unrecognized envelope that reuses a known field name
			// (result) with an unexpected SHAPE (object, not string) must classify
			// as unknown — NOT fail the decode and get forwarded verbatim.
			name:     "unknown type with structured result is unknown not error",
			line:     `{"type":"error","message":"rate limit","result":{"nested":1}}`,
			wantText: "", wantKind: streamTextUnknown,
		},
		{
			// Regression: an unrecognized envelope where `event` is a string (not
			// an object) must not break the top-level decode.
			name:     "unknown type with scalar event is unknown",
			line:     `{"type":"debug","event":"hello"}`,
			wantText: "", wantKind: streamTextUnknown,
		},
		{
			// A stream_event whose delta has an unexpected shape is recognized
			// noise (streamTextNone), not a decode error.
			name:     "stream_event with scalar delta is recognized noise",
			line:     `{"type":"stream_event","event":{"type":"content_block_delta","delta":"oops"}}`,
			wantText: "", wantKind: streamTextNone,
		},
		{
			name:     "non-string type is unknown",
			line:     `{"type":123}`,
			wantText: "", wantKind: streamTextUnknown,
		},
		{
			name:      "invalid json errors",
			line:      `not json at all`,
			wantError: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, kind, err := extractStreamJSONText([]byte(tc.line))
			if tc.wantError {
				if err == nil {
					t.Fatalf("expected error for %q", tc.line)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if text != tc.wantText {
				t.Errorf("text = %q, want %q", text, tc.wantText)
			}
			if kind != tc.wantKind {
				t.Errorf("kind = %v, want %v", kind, tc.wantKind)
			}
		})
	}
}

// TestStreamJSONTextWriter_UnrecognizedJSONSurfacedNotDropped verifies that a
// valid-but-unrecognized JSON line is logged (so CLI metadata/errors are
// visible) and does NOT pollute the tee or capture sinks, while recognized
// structural noise (a `system` init line) is still silently filtered.
func TestStreamJSONTextWriter_UnrecognizedJSONSurfacedNotDropped(t *testing.T) {
	var capture, tee bytes.Buffer
	w := NewStreamJSONTextWriter(&capture, &tee)

	logs := captureLogs(t, slog.LevelDebug, func() {
		mustWriteLine(t, w, `{"type":"system","subtype":"init"}`)
		mustWriteLine(t, w, `{"type":"telemetry","cost_usd":0.42}`)
		closeWriter(t, w)
	})

	if capture.Len() != 0 {
		t.Errorf("unrecognized/system lines must not reach capture, got %q", capture.String())
	}
	if tee.Len() != 0 {
		t.Errorf("unrecognized/system lines must not reach tee, got %q", tee.String())
	}
	if !strings.Contains(logs, "unrecognized JSON line") {
		t.Errorf("expected the telemetry line to be logged; logs=%q", logs)
	}
	if !strings.Contains(logs, "telemetry") {
		t.Errorf("expected the unrecognized line content in logs; logs=%q", logs)
	}
	if strings.Contains(logs, `"subtype":"init"`) || strings.Contains(logs, "system") {
		t.Errorf("recognized system noise must NOT be logged as unrecognized; logs=%q", logs)
	}
}

// TestStreamJSONTextWriter_UnknownShapeDoesNotPolluteCapture is the regression
// for the decode-strictness finding: an unrecognized JSON envelope that reuses a
// known field name (result) with an unexpected shape must be treated as unknown
// (logged) and must NOT leak raw JSON into the canonical capture/tee streams
// alongside the real answer.
func TestStreamJSONTextWriter_UnknownShapeDoesNotPolluteCapture(t *testing.T) {
	var capture, tee bytes.Buffer
	w := NewStreamJSONTextWriter(&capture, &tee)

	logs := captureLogs(t, slog.LevelDebug, func() {
		// An error envelope with a structured `result` field (object, not string).
		mustWriteLine(t, w, `{"type":"error","message":"rate limit","result":{"code":429}}`)
		// The real final answer.
		mustWriteLine(t, w, `{"type":"result","subtype":"success","result":"the answer"}`)
		closeWriter(t, w)
	})

	if got := capture.String(); got != "the answer" {
		t.Fatalf("capture must be exactly the canonical final, got %q (unknown envelope leaked?)", got)
	}
	if strings.Contains(capture.String(), "rate limit") || strings.Contains(capture.String(), "429") {
		t.Fatalf("unknown JSON envelope leaked into capture: %q", capture.String())
	}
	if !strings.Contains(logs, "unrecognized JSON line") || !strings.Contains(logs, "rate limit") {
		t.Errorf("the error envelope should have been logged as unrecognized; logs=%q", logs)
	}
}

// TestStreamJSONTextWriter_WriteReturnsBytesProcessedOnError verifies io.Writer
// bytes-processed semantics: when handleLine fails on the second line, Write
// returns the count of bytes consumed before the failing line (the first line's
// bytes), not len(p).
func TestStreamJSONTextWriter_WriteReturnsBytesProcessedOnError(t *testing.T) {
	// capture errors on its first write; the first line is a delta (tee-only, no
	// capture write) and the second line is a result (writes to capture on the
	// final flush... but final flush happens on Close). To force a mid-Write
	// error we route a passthrough line (writes to capture immediately) as the
	// second line and make capture fail on that write.
	capture := &errAfterN{n: 1}
	var tee bytes.Buffer
	w := NewStreamJSONTextWriter(capture, &tee)

	line1 := `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}}` + "\n"
	line2 := `plain error line` + "\n" // passthrough -> writes to capture -> errors
	p := []byte(line1 + line2)

	n, err := w.Write(p)
	if err == nil {
		t.Fatalf("expected error from failing capture write")
	}
	if n != len(line1) {
		t.Fatalf("Write returned n=%d, want %d (bytes of the first line consumed before the failure)", n, len(line1))
	}
	if n >= len(p) {
		t.Fatalf("Write must return fewer than len(p)=%d bytes on early error, got %d", len(p), n)
	}
}

// TestStreamJSONTextWriter_WriteBytesProcessedAcrossCalls verifies the
// processed-bytes accounting subtracts leftover bytes from a PRIOR Write so the
// returned count never exceeds len(p) of the current call.
func TestStreamJSONTextWriter_WriteBytesProcessedAcrossCalls(t *testing.T) {
	capture := &errAfterN{n: 1}
	var tee bytes.Buffer
	w := NewStreamJSONTextWriter(capture, &tee)

	// First Write: a partial line with no newline. Nothing is consumed; it stays
	// in pending. Returns len(p), nil.
	part1 := []byte(`plain error `)
	if n, err := w.Write(part1); err != nil || n != len(part1) {
		t.Fatalf("partial write: n=%d err=%v, want n=%d err=nil", n, err, len(part1))
	}

	// Second Write: completes the passthrough line, which writes to capture and
	// errors. Only the bytes of THIS call count toward n (not the carried-over
	// prefix), so n must be <= len(part2).
	part2 := []byte("line\n")
	n, err := w.Write(part2)
	if err == nil {
		t.Fatalf("expected error from failing capture write")
	}
	if n < 0 || n > len(part2) {
		t.Fatalf("n=%d out of range [0,%d]", n, len(part2))
	}
}

// TestStreamJSONTextWriter_WriteErrorDiscardsUnconsumedTail verifies that when a
// line write fails mid-buffer, the writer does NOT retain the still-buffered
// tail of the same Write. Otherwise Close would reprocess a tail the caller was
// told (via n < len(p)) it still owns — duplicating or reordering output.
func TestStreamJSONTextWriter_WriteErrorDiscardsUnconsumedTail(t *testing.T) {
	// capture errors on its FIRST write. The first line is a passthrough that
	// hits capture and fails; the trailing "next" line must not survive in the
	// buffer to be flushed on Close.
	capture := &errAfterN{n: 1}
	var tee bytes.Buffer
	w := NewStreamJSONTextWriter(capture, &tee)

	first := "bad\n"          // passthrough -> writes to capture -> errors
	rest := "next-final-line" // trailing tail of the SAME write, must be discarded
	p := []byte(first + rest)

	n, err := w.Write(p)
	if err == nil {
		t.Fatalf("expected error from failing capture write")
	}
	if n != 0 {
		t.Fatalf("n=%d, want 0 (the very first line failed, nothing handled before it)", n)
	}

	sw, ok := w.(*streamJSONTextWriter)
	if !ok {
		t.Fatalf("unexpected writer type %T", w)
	}
	if len(sw.pending) != 0 {
		t.Fatalf("unconsumed tail must be discarded on error, pending=%q", string(sw.pending))
	}

	// A subsequent Close must not flush the discarded tail anywhere. capture is
	// already in its error state, but tee would receive a passthrough flush if the
	// tail survived — assert it does not.
	teeBefore := tee.String()
	_ = w.(io.Closer).Close()
	if tee.String() != teeBefore {
		t.Fatalf("Close reprocessed a discarded tail; tee grew to %q", tee.String())
	}
}
