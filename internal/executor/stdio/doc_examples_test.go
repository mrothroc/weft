package stdio

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor"
)

// TestExecutorAdapterDocExamplesDecode extracts every JSON event object from the
// served executor-adapters topic and proves each output example against the real
// protocol: the file's examples must pass the package's own decoder, and they
// must not carry a field the event struct does not declare.
//
// parseAndValidate does not reject unknown fields (plain json.Unmarshal drops
// them silently), so passing parseAndValidate alone would accept an example that
// documents "notes" when the real field is "message". Each output event is
// therefore also decoded strictly with DisallowUnknownFields into the matching
// event struct.
func TestExecutorAdapterDocExamplesDecode(t *testing.T) {
	const docPath = "../../mcp/docs/executor-adapters.md"

	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read served executor-adapters doc %q: %v", docPath, err)
	}
	source := string(raw)

	var (
		events  []docExample
		inputs  []docExample
		skipped int
	)
	for _, span := range jsonObjectSpans(source) {
		var probe map[string]any
		if err := json.Unmarshal([]byte(span.object), &probe); err != nil {
			continue // not a JSON object ({{invoke ...}} markup, prose braces)
		}
		action, ok := probe["action"].(string)
		if !ok {
			continue // no string action: not a protocol event
		}
		c := docExample{line: span.line, object: span.object, action: action, taskID: exampleTaskID(probe)}
		switch action {
		case "execute":
			inputs = append(inputs, c)
		case "progress", "complete", "failed", "escalate":
			events = append(events, c)
		default:
			skipped++
		}
	}

	// Counts are asserted so extraction cannot pass vacuously: if the examples
	// lose their braces, or the doc is restructured, this fails loudly instead
	// of silently checking zero examples.
	const wantOutputs = 8
	if len(events) != wantOutputs {
		t.Fatalf("extracted %d output examples from %s, want %d (a count change means the doc or the extractor drifted; inspect before editing either)", len(events), docPath, wantOutputs)
	}
	if len(inputs) != 1 {
		t.Fatalf("extracted %d execute-request examples from %s, want exactly 1", len(inputs), docPath)
	}
	if skipped != 0 {
		t.Fatalf("extracted %d events with an unrecognized action from %s, want 0", skipped, docPath)
	}

	perAction := map[string]int{}
	for _, e := range events {
		perAction[e.action]++
	}

	wantPerAction := map[string]int{"progress": 3, "complete": 2, "failed": 2, "escalate": 1}
	for action, want := range wantPerAction {
		if got := perAction[action]; got != want {
			t.Errorf("extracted %d %q examples, want %d (page line numbers: %s)", got, action, want, exampleLines(events))
		}
	}

	for _, e := range events {
		target := newEventForAction(e.action)
		if target == nil {
			t.Fatalf("line %d: no event struct mapped for action %q", e.line, e.action)
		}

		// Strict decode: rejects any field the event struct does not declare.
		dec := json.NewDecoder(bytes.NewReader([]byte(e.object)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(target); err != nil {
			t.Errorf("line %d (%s): example carries a field the protocol does not declare: %v\n  %s", e.line, e.action, err, e.object)
			continue
		}

		// Real decode: the package's own parser must accept the example. This
		// test guards the documented schema, not run-time task identity, so it
		// supplies the example's own task_id (the literal "12345" for plain
		// JSON, or the "%s" printf template the script substitutes from the
		// request). Identity matching is covered by the task-id contract test.
		ev, err := parseAndValidate([]byte(e.object), e.taskID)
		if err != nil {
			t.Errorf("line %d (%s): parseAndValidate rejected the documented example: %v\n  %s", e.line, e.action, err, e.object)
			continue
		}
		if ev == nil {
			t.Errorf("line %d (%s): parseAndValidate returned no event and no error", e.line, e.action)
		}
	}
}

// newEventForAction returns a fresh pointer to the event struct the protocol
// decodes for the given action, or nil when the action is not an output event.
func newEventForAction(action string) any {
	switch executor.Action(action) {
	case executor.ActionProgress:
		return &executor.ProgressEvent{}
	case executor.ActionComplete:
		return &executor.CompleteEvent{}
	case executor.ActionFailed:
		return &executor.FailedEvent{}
	case executor.ActionEscalate:
		return &executor.EscalateEvent{}
	}
	return nil
}

func exampleLines(events []docExample) string {
	var out []string
	for _, e := range events {
		out = append(out, fmt.Sprintf("%d", e.line))
	}
	return strings.Join(out, ",")
}

// docExample is one extracted protocol event object with the doc line it opens on.
type docExample struct {
	line   int
	object string
	action string
	taskID string
}

// exampleTaskID returns the task_id an extracted example declares, or "" when
// the object carries none (the caller's required-field check then refuses it).
func exampleTaskID(probe map[string]any) string {
	id, _ := probe["task_id"].(string)
	return id
}

// span is a brace-balanced candidate object with the line it opens on.
type span struct {
	line   int
	object string
}

// jsonObjectSpans returns every brace-balanced {...} object in source, matched
// across newlines and quote-aware so a brace inside a JSON string does not end a
// span early. Non-JSON matches ({{invoke ...}} markup) are returned too and
// filtered by the caller's parse step.
func jsonObjectSpans(source string) []span {
	var spans []span
	depth := 0
	start := -1
	line := 1
	startLine := 1
	inString := false
	escaped := false

	for i := range len(source) {
		c := source[i]
		if c == '\n' {
			line++
		}
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			if depth == 0 {
				start = i
				startLine = line
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 {
					spans = append(spans, span{line: startLine, object: source[start : i+1]})
					start = -1
				}
			}
		}
	}
	return spans
}
