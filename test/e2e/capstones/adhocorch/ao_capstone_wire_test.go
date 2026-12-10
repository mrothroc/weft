//go:build darwin || linux

package adhocorch

import (
	"maps"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// aoField matches one key=value token on a dispatch line. Dispatch values are
// either a JSON string (quoted, may contain spaces) or a bare token.
var aoFieldName = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)=("(?:[^"\\]|\\.)*"|[^\s]*)`)

// aoLine is one key=value record from the CLI's live or final output.
type aoLine struct {
	raw    string
	fields map[string]string
}

func (l aoLine) get(key string) string { return l.fields[key] }

// aoParse turns CLI stdout into addressable records. Continuation records
// (findings, evaluation notes) stay their own lines so a caller can filter by the
// keys it needs.
func aoParse(out string) []aoLine {
	var lines []aoLine
	for _, raw := range strings.Split(out, "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		fields := map[string]string{}
		for _, match := range aoFieldName.FindAllStringSubmatch(raw, -1) {
			value := strings.TrimPrefix(match[2], `"`)
			value = strings.TrimSuffix(value, `"`)
			fields[match[1]] = value
		}
		lines = append(lines, aoLine{raw: raw, fields: fields})
	}
	return lines
}

// aoFind returns every line carrying key, optionally restricted to one value.
func aoFind(lines []aoLine, key, value string) []aoLine {
	var out []aoLine
	for _, line := range lines {
		got, ok := line.fields[key]
		if !ok {
			continue
		}
		if value == "" || got == value {
			out = append(out, line)
		}
	}
	return out
}

// aoField returns the first non-empty value recorded for key anywhere on the
// wire, or the empty string. It answers "did the run report this at all", which
// is what a mode/flag assertion needs; a caller that requires exactly one record
// uses aoFind or aoTerminal instead.
func aoField(t *testing.T, out, key string) string {
	t.Helper()
	for _, line := range aoParse(out) {
		if value := line.get(key); value != "" {
			return value
		}
	}
	return ""
}

// aoTerminal returns the single terminal outcome= line. Gate records also carry
// outcome=, so the terminal record is the one that names the ad hoc placement.
func aoTerminal(t *testing.T, out string) aoLine {
	t.Helper()
	var terminals []aoLine
	for _, line := range aoFind(aoParse(out), "outcome", "") {
		if line.get("placement") == "adhoc" {
			terminals = append(terminals, line)
		}
	}
	if len(terminals) != 1 {
		t.Fatalf("expected exactly one terminal outcome line, got %d in:\n%s", len(terminals), aoExcerpt(out))
	}
	return terminals[0]
}

// aoAssertTerminal requires the typed terminal outcome and its exit code.
func aoAssertTerminal(t *testing.T, result aoResult, outcome string) {
	t.Helper()
	line := aoTerminal(t, result.out)
	if got := line.get("outcome"); got != outcome {
		t.Errorf("terminal outcome=%q want %q\nwire:\n%s\nstderr:\n%s", got, outcome, aoExcerpt(result.out), aoExcerpt(result.stderr))
	}
	wantCode := aoOutcomeCode(outcome)
	if got := line.get("exit_code"); got != strconv.Itoa(wantCode) {
		t.Errorf("terminal exit_code=%q want %d for outcome %q", got, wantCode, outcome)
	}
	if result.code != wantCode {
		t.Errorf("CLI exit=%d want %d for outcome %q", result.code, wantCode, outcome)
	}
}

// aoOutcomeCode is the published exit-code contract of `tasks dispatch`.
func aoOutcomeCode(outcome string) int {
	switch outcome {
	case "completed", "range_completed":
		return 0
	case "gate_refused":
		return 1
	case "refused", "infrastructure_error":
		return 2
	case "escalated":
		return 3
	case "unassigned":
		return 4
	case "failed", "execution_timeout":
		return 5
	case "lease_lost":
		return 6
	case "recovery_required":
		return 7
	case "delivery_unconfirmed":
		return 8
	case "interrupted":
		return 130
	}
	return -1
}

// aoGateRoster requires the single gate roster line and returns its names.
func aoGateRoster(t *testing.T, out string) []string {
	t.Helper()
	lines := aoFind(aoParse(out), "mode", "")
	if len(lines) != 1 {
		t.Fatalf("expected exactly one mode/gates roster line, got %d in:\n%s", len(lines), aoExcerpt(out))
	}
	roster := lines[0].get("gates")
	if roster == "" {
		t.Fatalf("gate roster line carries no gates: %s", lines[0].raw)
	}
	trimmed := strings.Trim(roster, "[]")
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, ",")
	names := make([]string, 0, len(parts))
	for _, part := range parts {
		names = append(names, strings.Trim(part, `" `))
	}
	return names
}

// aoAssertGateEvaluated requires exactly one confirmed passing record for one
// named gate on one transition.
func aoAssertGateEvaluated(t *testing.T, out, gate, edge string) {
	t.Helper()
	lines := aoFind(aoParse(out), "gate", gate)
	if len(lines) == 0 {
		t.Fatalf("no record for gate %q in:\n%s", gate, aoExcerpt(out))
	}
	passed := 0
	for _, line := range lines {
		if line.get("outcome") != "passed" {
			continue
		}
		passed++
		if line.get("edge") != edge {
			t.Errorf("gate %q passed on edge %q, want %q", gate, line.get("edge"), edge)
		}
		if line.get("audit") != "confirmed" {
			t.Errorf("gate %q record was not confirmed: %s", gate, line.raw)
		}
		if line.get("evaluation_attempt") != "1" {
			t.Errorf("gate %q evaluation attempt=%q want 1", gate, line.get("evaluation_attempt"))
		}
	}
	if passed != 1 {
		t.Errorf("gate %q has %d confirmed passing records, want 1\n%s", gate, passed, aoExcerpt(out))
	}
}

// aoStateAcks returns the confirmed workflow state entries in order.
func aoStateAcks(t *testing.T, out string) []aoLine {
	t.Helper()
	var acks []aoLine
	for _, line := range aoFind(aoParse(out), "state", "") {
		if line.get("ack") == "confirmed" {
			acks = append(acks, line)
		}
	}
	return acks
}

// aoStateIndex returns the position of the first confirmed entry into state, or
// -1.
func aoStateIndex(t *testing.T, out, state string) int {
	t.Helper()
	for i, line := range aoStateAcks(t, out) {
		if line.get("state") == state {
			return i
		}
	}
	return -1
}

// aoResultLine returns the single validated result record.
func aoResultLine(t *testing.T, out string) aoLine {
	t.Helper()
	lines := aoFind(aoParse(out), "result", "")
	if len(lines) != 1 {
		t.Fatalf("expected one result line, got %d in:\n%s", len(lines), aoExcerpt(out))
	}
	return lines[0]
}

func TestDispatchGateReasonWire(t *testing.T) {
	for _, tc := range []struct{ outcome, quoted string }{
		{"rejected", `"design needs a threat model"`},
		{"passed", `""`},
		{"rejected", `""`},
		{"rejected", `"needs \"threat model\" review"`},
	} {
		legacy := `gate="design_review" edge="gate->accept" evaluation_attempt=1 outcome=` + tc.outcome +
			` policy=none audit=confirmed class="" error_class="" reason="" diagnostic=""`
		want := aoParse(legacy)[0].fields
		want["gate_reason"] = tc.quoted[1 : len(tc.quoted)-1]
		raw := legacy + " gate_reason=" + tc.quoted
		lines := aoParse(raw)
		if len(lines) != 1 || !maps.Equal(lines[0].fields, want) {
			t.Fatalf("parsed %q as %+v, want %v", raw, lines, want)
		}
	}
}
