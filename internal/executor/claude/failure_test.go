package claude

import (
	"bytes"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor"
)

// measuredDeadModelStream is the REAL stream-json output shape for a dead or
// deprecated model, captured from claude 2.1.267 with:
//
//	--print --verbose --output-format stream-json --include-partial-messages \
//	--model claude-sonnet-4-20250514
//
// The load-bearing detail — and the reason classification must MERGE rather than
// take the last line — is that the `error` marker rides the ASSISTANT line while
// `is_error` / `api_error_status` ride the RESULT line. A last-line-wins scan
// finds no error marker on the result line and downgrades a model rejection to a
// generic API error.
const measuredDeadModelStream = `{"type":"system","subtype":"init","session_id":"s1"}
{"type":"assistant","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"There's an issue with the selected model (claude-sonnet-4-20250514). It may not exist or you may not have access to it. Run --model to pick a different model."}]},"error":"model_not_found","is_api_error_message":true}
{"type":"result","subtype":"success","is_error":true,"api_error_status":404,"terminal_reason":"api_error","result":"There's an issue with the selected model (claude-sonnet-4-20250514). It may not exist or you may not have access to it. Run --model to pick a different model."}
`

func TestClassifyStreamFailure_MergesMarkersAcrossLines(t *testing.T) {
	f, ok := ClassifyStreamFailure(measuredDeadModelStream)
	if !ok {
		t.Fatal("expected a classified failure from the measured dead-model stream")
	}
	if f.Class != FailureClassModelRejected {
		t.Errorf("Class = %q, want %q (the model_not_found marker sits on the ASSISTANT line while is_error sits on the RESULT line; a last-line-wins scan loses it)", f.Class, FailureClassModelRejected)
	}
	if f.Error != "model_not_found" {
		t.Errorf("Error = %q, want %q", f.Error, "model_not_found")
	}
	if f.APIErrorStatus != 404 {
		t.Errorf("APIErrorStatus = %d, want 404", f.APIErrorStatus)
	}
	if f.Model != "claude-sonnet-4-20250514" {
		t.Errorf("Model = %q, want %q", f.Model, "claude-sonnet-4-20250514")
	}
	if !strings.Contains(f.Message, "issue with the selected model") {
		t.Errorf("Message = %q, want the CLI's rejection sentence", f.Message)
	}
}

// TestClassifyStreamFailure_MarkerOnAssistantLineAlone proves the marker is
// decisive on its own, even when no later line repeats it and even when it
// arrives before any is_error line.
func TestClassifyStreamFailure_MarkerOnAssistantLineAlone(t *testing.T) {
	stream := `{"type":"assistant","error":"model_not_found","is_api_error_message":true}` + "\n"
	f, ok := ClassifyStreamFailure(stream)
	if !ok {
		t.Fatal("expected a classified failure")
	}
	if f.Class != FailureClassModelRejected {
		t.Errorf("Class = %q, want %q", f.Class, FailureClassModelRejected)
	}
}

func TestClassifyStreamFailure_UnknownModelIsModelRejected(t *testing.T) {
	stream := `{"type":"assistant","error":"model_not_found","is_api_error_message":true}` + "\n" +
		`{"type":"result","is_error":true,"api_error_status":404,"result":"There's an issue with the selected model (not-a-real-model). It may not exist or you may not have access to it."}` + "\n"
	f, ok := ClassifyStreamFailure(stream)
	if !ok {
		t.Fatal("expected a classified failure")
	}
	if f.Class != FailureClassModelRejected {
		t.Errorf("Class = %q, want %q", f.Class, FailureClassModelRejected)
	}
	if f.Model != "not-a-real-model" {
		t.Errorf("Model = %q, want %q", f.Model, "not-a-real-model")
	}
}

// TestClassifyStreamFailure_NonModelAPIErrorStaysOther makes sure a genuine API
// error is NOT mislabelled as a model rejection — the classification must
// discriminate, not merely detect failure.
func TestClassifyStreamFailure_NonModelAPIErrorStaysOther(t *testing.T) {
	stream := `{"type":"result","is_error":true,"api_error_status":429,"result":"Rate limit exceeded."}` + "\n"
	f, ok := ClassifyStreamFailure(stream)
	if !ok {
		t.Fatal("expected a classified failure")
	}
	if f.Class != FailureClassOtherAPIError {
		t.Errorf("Class = %q, want %q", f.Class, FailureClassOtherAPIError)
	}
	if f.APIErrorStatus != 429 {
		t.Errorf("APIErrorStatus = %d, want 429", f.APIErrorStatus)
	}
}

func TestClassifyStreamFailure_SuccessStreamReportsNoFailure(t *testing.T) {
	stream := `{"type":"assistant","message":{"content":[{"type":"text","text":"All done."}]}}` + "\n" +
		`{"type":"result","subtype":"success","result":"All done."}` + "\n"
	if _, ok := ClassifyStreamFailure(stream); ok {
		t.Error("a successful stream must report no failure; ok = true")
	}
}

func TestStreamFailure_FailureTokenIsBranchable(t *testing.T) {
	if got := (StreamFailure{Class: FailureClassModelRejected}).FailureToken(); got != "[claude:model_rejected]" {
		t.Errorf("FailureToken = %q, want %q", got, "[claude:model_rejected]")
	}
	if got := (StreamFailure{Class: FailureClassNone}).FailureToken(); got != "" {
		t.Errorf("FailureToken for no failure = %q, want empty", got)
	}
}

func TestStreamFailure_OperatorSignalNamesTheRemedy(t *testing.T) {
	f := StreamFailure{
		Class:          FailureClassModelRejected,
		Error:          "model_not_found",
		APIErrorStatus: 404,
		Model:          "claude-sonnet-4-20250514",
		Message:        "There's an issue with the selected model (claude-sonnet-4-20250514).",
	}
	got := f.OperatorSignal()
	if !strings.HasPrefix(got, "[claude:model_rejected]") {
		t.Errorf("signal must lead with the branchable token; got %q", got)
	}
	for _, want := range []string{"claude-sonnet-4-20250514", "model_not_found", "HTTP 404", "configuration error", "daemon.yaml"} {
		if !strings.Contains(got, want) {
			t.Errorf("signal %q should contain %q", got, want)
		}
	}
}

// TestStreamJSONTextWriter_AppendsTypedSignalForModelRejection is the end-to-end
// transform assertion: feeding the measured stream through the writer must leave
// the branchable token in the CAPTURED text, because execproc hands the transform
// only writers — never the finished Result — so the capture is the only channel
// through which the classification can reach a failure reason.
func TestStreamJSONTextWriter_AppendsTypedSignalForModelRejection(t *testing.T) {
	var capture bytes.Buffer
	var tee recordingWriter
	w := NewStreamJSONTextWriter(&capture, &tee)

	if _, err := w.Write([]byte(measuredDeadModelStream)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	closeWriter(t, w)

	got := capture.String()
	if !strings.Contains(got, "[claude:model_rejected]") {
		t.Fatalf("captured text is missing the typed signal; got:\n%s", got)
	}
	f, ok := ClassifyStreamFailureText(got)
	if !ok {
		t.Fatalf("captured text did not classify; got:\n%s", got)
	}
	if f.Class != FailureClassModelRejected {
		t.Errorf("class from captured text = %q, want %q", f.Class, FailureClassModelRejected)
	}
}

// TestStreamJSONTextWriter_SuccessCapturesNoSignal guards the common path: a
// successful run must not carry operator-failure metadata into the text that
// feeds gate evidence.
func TestStreamJSONTextWriter_SuccessCapturesNoSignal(t *testing.T) {
	var capture bytes.Buffer
	var tee recordingWriter
	w := NewStreamJSONTextWriter(&capture, &tee)

	lines := `{"type":"assistant","message":{"content":[{"type":"text","text":"All done."}]}}` + "\n" +
		`{"type":"result","subtype":"success","result":"All done."}` + "\n"
	if _, err := w.Write([]byte(lines)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	closeWriter(t, w)

	if got := capture.String(); got != "All done." {
		t.Errorf("successful capture = %q, want the canonical text unchanged", got)
	}
}

// TestParseOutput_ModelRejectionLeadsWithTypedSignal asserts the failure reason a
// caller actually receives branches on the typed class rather than on prose.
func TestParseOutput_ModelRejectionLeadsWithTypedSignal(t *testing.T) {
	captured := strings.TrimRight(measuredDeadModelStream, "\n") + "\n" +
		"[claude:model_rejected] the requested model"
	events := ParseOutput(captured)
	if len(events) != 1 {
		t.Fatalf("expected exactly one event, got %d: %#v", len(events), events)
	}
	fe, ok := events[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("expected FailedEvent, got %T", events[0])
	}
	if !strings.HasPrefix(fe.Reason, "[claude:model_rejected]") {
		t.Errorf("reason must lead with the typed token so code can branch; got %q", fe.Reason)
	}
}

// TestParseOutput_DoesNotNestTheRenderedSignal is a regression guard.
//
// The transform appends a FULLY RENDERED signal to the capture, so ParseOutput
// must reuse it verbatim. An earlier implementation classified the captured text
// and then rendered a NEW signal around it, nesting the remedy sentence inside
// itself — observed end-to-end against the real CLI as the phrase "This is a
// configuration error, not a transient failure" appearing twice in one reason.
func TestParseOutput_DoesNotNestTheRenderedSignal(t *testing.T) {
	captured := "canonical text\n" + StreamFailure{
		Class:          FailureClassModelRejected,
		Error:          "model_not_found",
		APIErrorStatus: 404,
		Model:          "dead-model",
		Message:        "There's an issue with the selected model (dead-model).",
	}.OperatorSignal()

	events := ParseOutput(captured)
	if len(events) != 1 {
		t.Fatalf("expected exactly one event, got %d", len(events))
	}
	fe, ok := events[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("expected FailedEvent, got %T", events[0])
	}
	if n := strings.Count(fe.Reason, "This is a configuration error"); n != 1 {
		t.Errorf("remedy sentence appears %d times in the reason, want exactly 1 (double-rendering regression): %q", n, fe.Reason)
	}
	if n := strings.Count(fe.Reason, "[claude:model_rejected]"); n != 1 {
		t.Errorf("signal token appears %d times in the reason, want exactly 1: %q", n, fe.Reason)
	}
}

// TestClassifyStreamFailureText_AnchorsModelToTheTerminalSignal is the
// regression guard for a code-review finding.
//
// An earlier implementation located the token with strings.LastIndex but
// extracted the model from the WHOLE text with a first-match search. That made
// the function internally inconsistent: it read the LAST token but reported the
// FIRST model, so captured output containing a decoy "selected model (...)"
// phrase before the real terminal signal would win.
//
// The fixture mirrors the real capture shape: the CLI's rejection sentence is
// part of the canonical text, and the appended trailer repeats it after the
// token (OperatorSignal ends with ": " + Message). The decoy is the point —
// without it the test passes under both implementations and proves nothing.
func TestClassifyStreamFailureText_AnchorsModelToTheTerminalSignal(t *testing.T) {
	const realModel = "real-terminal-model"
	rejection := "There's an issue with the selected model (" + realModel + "). It may not exist or you may not have access to it."

	captured := strings.Join([]string{
		// Decoy: earlier captured prose that reuses the same phrase.
		"The assistant earlier mused: There's an issue with the selected model (decoy-wrong-model). It may not exist.",
		// The authoritative rejection, as it appears in the canonical text.
		rejection,
		// The appended terminal signal, which repeats the sentence after the token.
		StreamFailure{
			Class:          FailureClassModelRejected,
			Error:          "model_not_found",
			APIErrorStatus: 404,
			Model:          realModel,
			Message:        rejection,
		}.OperatorSignal(),
	}, "\n")

	f, ok := ClassifyStreamFailureText(captured)
	if !ok {
		t.Fatal("expected a classified failure")
	}
	if f.Model == "decoy-wrong-model" {
		t.Errorf("Model = %q — extracted the decoy from earlier captured prose; it must come from the terminal signal", f.Model)
	}
	if f.Model != realModel {
		t.Errorf("Model = %q, want %q (the model must come from the TERMINAL signal)", f.Model, realModel)
	}
}

// TestRenderedFailureSignal_ReturnsTheTrailerVerbatim pins the helper ParseOutput
// relies on: the rendered signal is returned as-is, not re-derived.
func TestRenderedFailureSignal_ReturnsTheTrailerVerbatim(t *testing.T) {
	f := StreamFailure{Class: FailureClassModelRejected, Error: "model_not_found", Model: "m"}
	rendered := f.OperatorSignal()
	got, ok := RenderedFailureSignal("answer text\n" + rendered)
	if !ok {
		t.Fatal("expected a rendered signal")
	}
	if got != rendered {
		t.Errorf("RenderedFailureSignal = %q, want verbatim %q", got, rendered)
	}
	if _, ok := RenderedFailureSignal("just answer text"); ok {
		t.Error("clean text must report no rendered signal")
	}
}
