//go:build darwin || linux

package singleshot

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// wireField matches one key=value token on a live dispatch line. Dispatch
// values are either a JSON string (quoted, may contain spaces) or a bare token.
var wireField = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)=("(?:[^"\\]|\\.)*"|[^\s]*)`)

// wireLine is one key=value record from the CLI's live or final output.
type wireLine struct {
	raw    string
	fields map[string]string
}

// parseWire turns CLI stdout into addressable records. Blank lines and the
// multi-line finding/state records are preserved as their own lines so a test
// can filter by the keys it needs.
func parseWire(out string) []wireLine {
	var lines []wireLine
	for _, raw := range strings.Split(out, "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		fields := map[string]string{}
		for _, match := range wireField.FindAllStringSubmatch(raw, -1) {
			value := strings.TrimPrefix(match[2], `"`)
			value = strings.TrimSuffix(value, `"`)
			fields[match[1]] = value
		}
		lines = append(lines, wireLine{raw: raw, fields: fields})
	}
	return lines
}

func (l wireLine) get(key string) string { return l.fields[key] }

// find returns every line whose key equals value (empty value means "present").
func findLines(lines []wireLine, key, value string) []wireLine {
	var out []wireLine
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

// terminalLine returns the single terminal outcome= line, refusing zero or
// many so a test cannot pass by observing a stale or duplicated terminal report.
// Gate records also carry an outcome= token, so the terminal record is the one
// that also names the ad hoc placement.
func terminalLine(t *testing.T, out string) wireLine {
	t.Helper()
	var terminals []wireLine
	for _, line := range findLines(parseWire(out), "outcome", "") {
		if line.get("placement") == "adhoc" {
			terminals = append(terminals, line)
		}
	}
	if len(terminals) != 1 {
		t.Fatalf("expected exactly one terminal outcome line, got %d in:\n%s", len(terminals), out)
	}
	return terminals[0]
}

func assertTerminal(t *testing.T, out, outcome string, code int) {
	t.Helper()
	line := terminalLine(t, out)
	if got := line.get("outcome"); got != outcome {
		t.Errorf("terminal outcome=%q want %q", got, outcome)
	}
	if got := line.get("exit_code"); got != strconv.Itoa(code) {
		t.Errorf("terminal exit_code=%q want %d", got, code)
	}
}

func TestDispatchGateReasonWire(t *testing.T) {
	for _, tc := range []struct{ outcome, quoted string }{
		{"rejected", `"design needs a threat model"`},
		{"passed", `""`},
		{"rejected", `""`},
		{"rejected", `"needs \"threat model\" review"`},
	} {
		raw := `gate="design_review" edge="gate->accept" evaluation_attempt=1 outcome=` + tc.outcome +
			` policy=none audit=confirmed class="" error_class="" reason="" diagnostic="" gate_reason=` + tc.quoted
		lines := parseWire(raw)
		if len(lines) != 1 {
			t.Fatalf("line count for %q: %d", raw, len(lines))
		}
		fields := lines[0].fields
		want := map[string]string{
			"gate": "design_review", "edge": "gate->accept", "evaluation_attempt": "1",
			"outcome": tc.outcome, "policy": "none", "audit": "confirmed",
			"class": "", "error_class": "", "reason": "", "diagnostic": "",
			"gate_reason": tc.quoted[1 : len(tc.quoted)-1],
		}
		if len(fields) != len(want) {
			t.Fatalf("parsed %q as %v", raw, fields)
		}
		for key, value := range want {
			if got, ok := fields[key]; !ok || got != value {
				t.Fatalf("parsed %q: %s = %q (present %t), want %q", raw, key, got, ok, value)
			}
		}
	}
}
