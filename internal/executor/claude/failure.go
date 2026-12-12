package claude

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	coreexecutor "wefthq.dev/weft/core/executor"
)

// FailureClass is a typed classification of a Claude CLI stream-json failure.
// It exists so callers can BRANCH on a failure kind instead of pattern-matching
// a human-readable message: a model rejection is a configuration error the
// operator fixes by changing a model id, which is a different remedy from a
// timeout, a crash, or a transient provider error.
type FailureClass string

const (
	// FailureClassNone means no failure envelope was found.
	FailureClassNone FailureClass = ""
	// FailureClassModelRejected means the provider refused the requested model:
	// the id may not exist, or the account may not have access to it. This is
	// the class produced by a dead or deprecated default model id.
	FailureClassModelRejected FailureClass = "model_rejected"
	// FailureClassOtherAPIError means the provider reported an API error that is
	// not a model rejection (e.g. a rate limit or an auth failure).
	FailureClassOtherAPIError FailureClass = "api_error"
)

// streamFailureTokenPrefix namespaces the token so it cannot collide with model
// output. Combined with FailureClass it renders e.g. "[claude:model_rejected]".
const streamFailureTokenPrefix = "claude:"

// modelRejectedErrorMarker is the CLI's machine-readable error value for a model
// the provider will not serve.
const modelRejectedErrorMarker = "model_not_found"

// providerAuthErrorMarker is the CLI's machine-readable error value for a
// rejected provider credential.
const providerAuthErrorMarker = "authentication_failed"

// StreamFailure is the typed result of classifying a Claude CLI stream-json
// output stream.
//
// It is assembled from the machine-readable markers the CLI spreads across TWO
// lines — measured on claude 2.1.267:
//
//	{"type":"assistant", ..., "error":"model_not_found", "is_api_error_message":true}
//	{"type":"result", ..., "is_error":true, "api_error_status":404, "result":"There's an issue …"}
//
// so classification must MERGE the envelope across lines rather than take the
// last line wholesale: a last-line-wins scan would read the `result` line, find
// no `error` marker, and downgrade a model rejection to a generic API error.
type StreamFailure struct {
	Class          FailureClass
	Error          string // e.g. "model_not_found"
	APIErrorStatus int    // e.g. 404; 0 when absent
	Message        string // the human-readable sentence the CLI printed
	Model          string // the model the CLI was asked for, when discoverable
}

// FailureToken returns the stable, greppable token embedded in the transformed
// failure text so downstream consumers can classify an already-captured stream
// without re-decoding it. Empty when there is no classified failure.
func (f StreamFailure) FailureToken() string {
	if f.Class == FailureClassNone {
		return ""
	}
	return "[" + streamFailureTokenPrefix + string(f.Class) + "]"
}

// OperatorSignal renders the failure as a single operator-legible line that
// begins with the branchable token from FailureToken.
//
// Shape: "[claude:<class>] <what happened> (<machine markers>). <what to do>".
// The token lets code branch without string-matching prose; the remainder is for
// the human reading the worker log. For a model rejection it names the remedy,
// because that failure's fix is a configuration change rather than a retry.
func (f StreamFailure) OperatorSignal() string {
	token := f.FailureToken()
	if token == "" {
		return ""
	}

	var sb strings.Builder
	sb.WriteString(token)

	switch f.Class {
	case FailureClassModelRejected:
		if f.Model != "" {
			fmt.Fprintf(&sb, " model %q was rejected by the provider", f.Model)
		} else {
			sb.WriteString(" the requested model was rejected by the provider")
		}
		sb.WriteString(describeMarkers(f.Error, f.APIErrorStatus))
		sb.WriteString(". This is a configuration error, not a transient failure: pass --model, or fix the executor's model in daemon.yaml")
	case FailureClassOtherAPIError:
		sb.WriteString(" the provider reported an API error")
		sb.WriteString(describeMarkers(f.Error, f.APIErrorStatus))
	}

	if f.Message != "" {
		sb.WriteString(": " + f.Message)
	}
	return sb.String()
}

// streamFailureRetention maps a classified claude stream failure to the
// engine-exit reason and neutral evidence code cliexec.BuildEngineExit records.
// It is claude's counterpart to pi's streamFailure mapping: a provider
// credential rejection is ENGINE_UNAUTHENTICATED/provider_auth, a rate limit is
// ENGINE_RATE_LIMITED/provider_unavailable, and a model rejection — a
// configuration error with no neutral evidence enum — is ENGINE_CRASH with no
// code. The human-readable markers stay in the rendered operator signal.
func streamFailureRetention(f StreamFailure) (reason, code string) {
	switch f.Class {
	case FailureClassModelRejected:
		return coreexecutor.EscalationReasonEngineCrash, ""
	case FailureClassOtherAPIError:
		switch {
		case f.Error == providerAuthErrorMarker || f.APIErrorStatus == 401 || f.APIErrorStatus == 403:
			return coreexecutor.EngineUnauthenticated, coreexecutor.EvidenceProviderAuth
		case f.APIErrorStatus == 429:
			return coreexecutor.EngineRateLimited, coreexecutor.EvidenceProviderUnavailable
		}
	}
	return coreexecutor.EscalationReasonEngineCrash, ""
}

func describeMarkers(errName string, status int) string {
	var markers []string
	if errName != "" {
		markers = append(markers, errName)
	}
	if status != 0 {
		markers = append(markers, "HTTP "+strconv.Itoa(status))
	}
	if len(markers) == 0 {
		return ""
	}
	return " (" + strings.Join(markers, ", ") + ")"
}

// ClassifyStreamFailure decodes a Claude CLI stream-json output stream and
// returns the typed failure it reports, if any.
//
// It scans newline-delimited JSON and MERGES every error envelope it finds, so
// markers split across an assistant line and a result line are combined.
// Non-JSON lines and lines without an error are ignored, so a stream that mixes
// progress output with a terminal error is classified on its error.
//
// The returned ok is false when the stream reports no failure at all; that is
// distinct from ok=true with Class==FailureClassOtherAPIError, which means a
// failure WAS reported but is not a model rejection.
func ClassifyStreamFailure(stdout string) (StreamFailure, bool) {
	var f StreamFailure
	var found bool

	for _, line := range strings.Split(stdout, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed[0] != '{' {
			continue
		}
		var sl streamLine
		if err := json.Unmarshal([]byte(trimmed), &sl); err != nil {
			continue
		}
		if mergeFailureEnvelope(&f, sl) {
			found = true
		}
	}

	if !found {
		return StreamFailure{}, false
	}
	return f, true
}

// ClassifyStreamFailureText classifies a stream that has already been transformed
// into its canonical text. It reads the typed token embedded by the transform
// (see FailureToken), which is what downstream consumers see after the raw JSON
// has been discarded.
//
// The transform appends the signal LAST (after the canonical text), so this
// matches the LAST occurrence; a model id or sentence in the output cannot
// shadow it from the front.
//
// Model extraction is anchored to the SAME position as the token. The extraction
// helper is deliberately first-match (see extractModelFromMessage), so passing
// the whole text here would let a decoy "selected model (...)" earlier in
// captured output win over the terminal signal — the function would find the
// LAST token but report the FIRST model. Both halves must agree on which
// occurrence is authoritative.
func ClassifyStreamFailureText(text string) (StreamFailure, bool) {
	idx := strings.LastIndex(text, "["+streamFailureTokenPrefix)
	if idx < 0 {
		return StreamFailure{}, false
	}
	// signal is the terminal trailer: the token plus the rendered signal body.
	signal := text[idx:]

	// rest starts just after the token prefix; end is the ']' that closes it.
	rest := signal[1+len(streamFailureTokenPrefix):]
	end := strings.IndexByte(rest, ']')
	if end < 0 {
		return StreamFailure{}, false
	}
	class := FailureClass(rest[:end])
	if class != FailureClassModelRejected && class != FailureClassOtherAPIError {
		return StreamFailure{}, false
	}
	// The message (if any) is ": <sentence>" immediately after the ']'.
	// NOTE: when the text is a captured stream, the trailer is a full rendered
	// signal, so this Message is prose FOR DISPLAY ONLY — callers that have the
	// captured stream must use RenderedFailureSignal instead of re-rendering.
	message := strings.TrimSpace(strings.TrimPrefix(rest[end+1:], ":"))
	if nl := strings.IndexByte(message, '\n'); nl >= 0 {
		message = strings.TrimSpace(message[:nl])
	}
	return StreamFailure{
		Class:   class,
		Message: message,
		// Search ONLY the terminal trailer (which begins at the token). This makes
		// the model extraction structurally consistent with the LastIndex token
		// search above: both halves are anchored to the same position, so no
		// earlier decoy "selected model (...)" in captured output can win.
		//
		// The trailer is rendered by OperatorSignal from the accumulated failure,
		// so the only rejection sentence inside it is the terminal one — that is
		// why restricting the search domain is a guarantee rather than a heuristic.
		// A trailer that names no model yields "", the documented unknown value.
		Model: extractModelFromMessage(signal),
	}, true
}

// RenderedFailureSignal returns the ALREADY-RENDERED operator signal from a
// captured stream, if the stream carries one.
//
// This exists to prevent double-rendering: the transform appends a fully
// rendered OperatorSignal to the capture, so a caller that classifies the
// captured text and then calls OperatorSignal() again would nest the signal
// inside itself (observed: the remedy sentence appearing twice, once as prose
// inside the "message" and once as the rendered trailer). Callers that have a
// captured stream must use THIS function and pass the result through unchanged.
func RenderedFailureSignal(text string) (string, bool) {
	idx := strings.LastIndex(text, "["+streamFailureTokenPrefix)
	if idx < 0 {
		return "", false
	}
	if _, ok := ClassifyStreamFailureText(text); !ok {
		return "", false
	}
	signal := text[idx:]
	if nl := strings.IndexByte(signal, '\n'); nl >= 0 {
		signal = signal[:nl]
	}
	return strings.TrimSpace(signal), true
}

// mergeFailureEnvelope folds one decoded NDJSON line's error markers into f,
// reporting whether the line contributed a failure signal. It is the single
// place the merge rule lives, shared by the streaming transform and the batch
// classifier so the two cannot drift.
func mergeFailureEnvelope(f *StreamFailure, sl streamLine) bool {
	errName, _ := readRawString(sl.Error)
	isAPIError := readRawBool(sl.IsAPIErrorMessage)
	isError := readRawBool(sl.IsError)
	if errName == "" && !isAPIError && !isError {
		return false
	}

	// Merge — do NOT overwrite with empty values from a later, thinner line.
	if errName != "" {
		f.Error = errName
	}
	marker := rawStringOrEmpty(sl.Result)
	if msg := rawStringOrEmpty(sl.Message); msg != "" {
		marker = msg
	}
	if marker != "" {
		f.Message = marker
		if m := extractModelFromMessage(marker); m != "" {
			f.Model = m
		}
	}
	if status := readRawInt(sl.APIErrorStatus); status != 0 {
		f.APIErrorStatus = status
	}

	// Classify: a model-rejection marker is decisive wherever it appears, even
	// if the line that carried it did not also set is_error.
	switch {
	case f.Error == modelRejectedErrorMarker:
		f.Class = FailureClassModelRejected
	case isAPIError || isError:
		if f.Class == FailureClassNone {
			f.Class = FailureClassOtherAPIError
		}
	}
	return true
}

// extractModelFromMessage pulls the model id out of the CLI's rejection
// sentence, whose stable shape is
//
//	There's an issue with the selected model (<id>). It may not exist ...
//
// FIRST-match is deliberate and load-bearing: every caller passes a string that
// holds at most one authoritative rejection sentence — mergeFailureEnvelope gets
// a single line's message, and ClassifyStreamFailureText passes the terminal
// trailer rather than the whole stream. Changing this to a last-match search
// would silently change the single-line callers, so the anchoring choice belongs
// at the call site that has a whole stream in hand, not here.
//
// Returns "" when the sentence does not have that shape; the caller must treat
// an empty model as "unknown", never as "no model configured".
func extractModelFromMessage(message string) string {
	const open = "selected model ("
	i := strings.Index(message, open)
	if i < 0 {
		return ""
	}
	rest := message[i+len(open):]
	end := strings.IndexByte(rest, ')')
	if end < 0 {
		return ""
	}
	return rest[:end]
}

func rawStringOrEmpty(raw json.RawMessage) string {
	s, _ := readRawString(raw)
	return s
}

func readRawBool(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b
	}
	// Some envelopes carry the boolean as a string.
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.EqualFold(s, "true")
	}
	return false
}

func readRawInt(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if parsed, err := strconv.Atoi(s); err == nil {
			return parsed
		}
	}
	return 0
}
