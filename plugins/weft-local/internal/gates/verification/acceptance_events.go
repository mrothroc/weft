package verification

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Keep lifecycle evidence separate from the clipped diagnostic buffer.
type acceptanceEvents struct {
	eventLines
	packages map[string]*packageEvents
	names    map[string]bool
	passed   int
}

type packageEvents struct {
	noTests, started, ended bool
	active                  map[string]bool
}

func (e *acceptanceEvents) Write(b []byte) (int, error) { return e.consume(b, e.record) }

func (e *acceptanceEvents) record() string {
	const invalid = "incomplete or invalid Go test evidence"
	var v struct{ Action, Package, Test string }
	if json.Unmarshal(e.line, &v) != nil || len(v.Test) > 4096 {
		return invalid
	}
	p := e.packages[v.Package]
	if p == nil || p.ended {
		return invalid
	}
	if !p.started {
		if v.Action != "start" || v.Test != "" {
			return invalid
		}
		p.started = true
		p.active = map[string]bool{}
		return ""
	}
	switch v.Action {
	case "output", "pause", "cont", "bench":
	case "run":
		if v.Test == "" || p.active[v.Test] || len(p.active) >= 4096 {
			return invalid
		}
		p.active[v.Test] = true
	case "pass", "skip":
		if v.Test == "" {
			if len(p.active) != 0 || v.Action == "skip" && !p.noTests {
				return invalid
			}
			p.ended = true
			return ""
		}
		if !p.active[v.Test] {
			return invalid
		}
		delete(p.active, v.Test)
		if _, requested := e.names[v.Test]; requested {
			if v.Action == "skip" {
				return v.Test + " skipped"
			}
			e.names[v.Test] = true
		}
		if v.Action == "pass" && !strings.Contains(v.Test, "/") {
			e.passed++
		}
	case "fail":
		if _, requested := e.names[v.Test]; requested {
			return v.Test + " failed"
		}
		return "Go test failed"
	default:
		return invalid
	}
	return ""
}

func (e *acceptanceEvents) outcome(names []string) error {
	if e.reason != "" {
		return fmt.Errorf("%s", e.reason)
	}
	for _, name := range names {
		if !e.names[name] {
			return fmt.Errorf("%s did not run", name)
		}
	}
	for _, p := range e.packages {
		if !p.ended || len(e.line) > 0 {
			return fmt.Errorf("incomplete Go test evidence")
		}
	}
	if e.passed == 0 {
		return fmt.Errorf("no Go tests passed")
	}
	return nil
}
