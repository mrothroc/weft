package verification

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

// Consume the entire stream independently of the process capture limit.
// Bound both an unfinished line and the set of distinct test names.
type consumerEvents struct {
	eventLines
	pkg     string
	filters []*regexp.Regexp
	tests   map[string]bool
	ended   bool
	passed  int
}

func newConsumerEvents(filter string) *consumerEvents {
	e := &consumerEvents{tests: make(map[string]bool)}
	for _, part := range strings.Split(filter, "/") {
		e.filters = append(e.filters, regexp.MustCompile(part)) // validated by parseRule
	}
	return e
}

type eventLines struct {
	line   []byte
	reason string
}

func (e *consumerEvents) Write(p []byte) (int, error) {
	return e.consume(p, e.record)
}

func (e *eventLines) consume(p []byte, record func() string) (int, error) {
	n := len(p)
	for len(p) > 0 && e.reason == "" {
		part, rest, complete := bytes.Cut(p, []byte{'\n'})
		if len(e.line)+len(part) > 1<<20 {
			e.reason = "consumer_invalid_output"
			break
		}
		e.line = append(e.line, part...)
		if complete {
			e.reason = record()
			e.line = e.line[:0]
		}
		p = rest
	}
	return n, nil
}

func (e *consumerEvents) record() string {
	const invalid = "consumer_invalid_output"
	var v struct{ Action, Package, Test string }
	if e.ended || json.Unmarshal(e.line, &v) != nil || v.Package == "" {
		return invalid
	}
	if v.Action == "start" && e.pkg == "" && v.Test == "" {
		e.pkg = v.Package
		return ""
	}
	if v.Package != e.pkg || len(v.Test) > 4096 {
		return invalid
	}
	done, seen := e.tests[v.Test]
	switch v.Action {
	case "output", "pause", "cont", "bench":
	case "run":
		if v.Test == "" || seen || len(e.tests) >= 4096 {
			return invalid
		}
		e.tests[v.Test] = false
	case "pass":
		if v.Test == "" {
			e.ended = true
			return ""
		}
		if !seen || done {
			return invalid
		}
		e.tests[v.Test] = true
		parts := strings.Split(v.Test, "/")
		if len(parts) == len(e.filters) {
			for i, re := range e.filters {
				if !re.MatchString(parts[i]) {
					return ""
				}
			}
			e.passed++
		}
	case "skip":
		return "consumer_skipped"
	case "fail":
		return "consumer_failed"
	default:
		return invalid
	}
	return ""
}

func (e *consumerEvents) outcome() string {
	if e.reason != "" {
		return e.reason
	}
	if !e.ended || len(e.line) != 0 {
		return "consumer_invalid_output"
	}
	for _, done := range e.tests {
		if !done {
			return "consumer_invalid_output"
		}
	}
	if e.passed == 0 {
		return "consumer_no_tests"
	}
	return ""
}
