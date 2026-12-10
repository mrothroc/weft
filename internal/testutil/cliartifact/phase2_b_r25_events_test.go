package cliartifact

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var bR25ContractCases []deltaProcessCase

const bR25Root = "TestPhase2BActualOwnerHelpers"
const bR25Package = "wefthq.dev/weft/internal/cli/processtest"

func bR25Claim(entered *atomic.Bool) error {
	if !entered.CompareAndSwap(false, true) {
		return fmt.Errorf("r25_refused: second poison entry")
	}
	return nil
}

// This exact declaration is also compiled in the fixture-only dispatcher.
const bR25OnceDeclaration = `func bR25Claim(entered *atomic.Bool) error {
 if !entered.CompareAndSwap(false,true) { return fmt.Errorf("r25_refused: second poison entry") };return nil
}`

type bR25Event struct {
	Time                          time.Time
	Action, Package, Test, Output string
	ImportPath                    string
	Elapsed                       float64
}
type bR25Stream struct {
	Output                     string
	CompileSeconds, RunSeconds float64
	RootResult                 string
	RootStart, RootEnd         time.Time
}

func bR25Events(raw []byte) (bR25Stream, error) {
	result := bR25Stream{}
	refuse := func(reason string) (bR25Stream, error) { return result, fmt.Errorf("r25_refused: %s", reason) }
	if len(raw) == 0 {
		return refuse("incomplete event stream")
	}
	if raw[len(raw)-1] != '\n' {
		return refuse("truncated JSON line")
	}
	phase := "unstarted"
	builds := &bR25BuildEvents{}
	tests := map[string]string{}
	terminals := map[string]string{}
	for _, line := range bytes.Split(raw[:len(raw)-1], []byte("\n")) {
		var e bR25Event
		if len(line) == 0 || json.Unmarshal(line, &e) != nil || e.Action == "" {
			return refuse("invalid JSON event")
		}
		if phase == "done" {
			return refuse("event after package completion")
		}
		if e.Test != "" && (e.Package != bR25Package || (e.Test != bR25Root && !strings.HasPrefix(e.Test, bR25Root+"/"))) {
			return refuse("foreign root " + strings.Split(e.Test, "/")[0])
		}
		if strings.HasPrefix(e.Action, "build-") {
			if e.ImportPath == "" || e.Package != "" || e.Test != "" || (e.Action != "build-output" && e.Action != "build-fail") {
				return refuse("invalid JSON event")
			}
			if err := builds.step(e, phase, tests[bR25Root]); err != nil {
				return result, err
			}
			result.Output += e.Output
			continue
		}
		if e.Package == "" {
			return refuse("invalid JSON event")
		}
		if e.Package != bR25Package {
			return refuse("unexpected package event")
		}
		if e.Test == "" {
			switch e.Action {
			case "start":
				if phase != "unstarted" {
					return refuse("duplicate package start")
				}
				phase = "running"
			case "output":
				if phase != "running" {
					return refuse("package output before start")
				}
			case "pass", "fail", "skip":
				if phase != "running" || result.RootResult == "" || e.Action == "skip" {
					return refuse("incomplete event stream")
				}
				if e.Action == "pass" && result.RootResult != "pass" {
					return refuse("impossible package terminal")
				}
				phase = "done"
			case "run", "pause", "cont":
				return refuse("testless lifecycle event")
			default:
				return refuse("unknown package event")
			}
		} else {
			if phase != "running" {
				return refuse("test before package start")
			}
			state := tests[e.Test]
			switch e.Action {
			case "run":
				if state != "" || result.RootResult != "" {
					return refuse("duplicate or late test entry")
				}
				if e.Test == bR25Root {
					result.RootStart = e.Time
				} else if tests[bR25Root] == "" {
					return refuse("subtest before root")
				}
				if e.Test != bR25Root {
					parent := e.Test[:strings.LastIndex(e.Test, "/")]
					if tests[parent] != "running" {
						return refuse("subtest without active parent")
					}
				}
				tests[e.Test] = "running"
			case "pause":
				if state == "paused" {
					return refuse("pause while paused")
				}
				if state != "running" {
					return refuse("unmatched parallel event")
				}
				tests[e.Test] = "paused"
			case "cont":
				if state != "paused" {
					return refuse("cont without pause")
				}
				tests[e.Test] = "running"
			case "pass", "fail", "skip":
				if state == "paused" {
					return refuse("terminal while paused")
				}
				if state != "running" {
					return refuse("unmatched test completion")
				}
				for name, value := range tests {
					if strings.HasPrefix(name, e.Test+"/") {
						if value != "done" {
							return refuse("unfinished subtest")
						}
						if e.Action != "fail" && terminals[name] == "fail" {
							return refuse("impossible test terminal")
						}
					}
				}
				terminals[e.Test] = e.Action
				if e.Test == bR25Root {
					if e.Action == "skip" {
						return refuse("root skipped")
					}
					for name, value := range tests {
						if name != bR25Root && value != "done" {
							return refuse("unfinished subtest")
						}
					}
					result.RootResult = e.Action
					result.RootEnd = e.Time
				}
				tests[e.Test] = "done"
			case "output":
				if state != "running" && state != "paused" {
					return refuse("output outside test lifecycle")
				}
			default:
				return refuse("unknown test event")
			}
		}
		result.Output += e.Output
	}
	if phase != "done" || result.RootResult == "" {
		return refuse("incomplete event stream")
	}
	return result, nil
}

func testBR25Events(t *testing.T) {
	t.Run("build_events", testBR25BuildEvents)
	t.Run("once", func(t *testing.T) {
		var state atomic.Bool
		if err := bR25Claim(&state); err != nil {
			t.Fatal(err)
		}
		if err := bR25Claim(&state); err == nil || err.Error() != "r25_refused: second poison entry" {
			t.Fatalf("second entry admitted: %v", err)
		} else {
			t.Log("WATCHED", err)
		}
	})
	event := func(action, test string) string {
		raw, _ := json.Marshal(bR25Event{Time: time.Now(), Action: action, Package: bR25Package, Test: test})
		return string(raw) + "\n"
	}
	good := event("start", "") + event("run", bR25Root) + event("output", bR25Root) + event("run", bR25Root+"/child") + event("pass", bR25Root+"/child") + event("pass", bR25Root) + event("pass", "")
	tests := []struct{ name, raw, want string }{
		{"serial_root", event("start", "") + event("run", "TestOther") + event("pass", "TestOther") + good, "r25_refused: foreign root TestOther"},
		{"parallel_root", event("start", "") + event("run", "TestParallel") + event("pause", "TestParallel") + event("cont", "TestParallel") + good, "r25_refused: foreign root TestParallel"},
		{"truncated", event("start", "") + event("run", bR25Root), "r25_refused: incomplete event stream"},
		{"parse_error", good + "not json\n", "r25_refused: invalid JSON event"},
		{"partial_line", strings.TrimSuffix(good, "\n"), "r25_refused: truncated JSON line"},
		{"foreign_output", event("output", "TestHidden") + good, "r25_refused: foreign root TestHidden"},
		{"empty", "", "r25_refused: incomplete event stream"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := bR25Events([]byte(tc.raw))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("event stream admitted or wrong refusal: want=%q got=%v", tc.want, err)
			}
			t.Log("WATCHED", err)
		})
	}
	for _, action := range []string{"pass", "fail"} {
		t.Run(action, func(t *testing.T) {
			raw := event("start", "") + event("run", bR25Root) + event(action, bR25Root) + event(action, "")
			s, err := bR25Events([]byte(raw))
			if err != nil || s.RootResult != action {
				t.Fatalf("complete %s stream refused: %+v %v", action, s, err)
			}
		})
	}
}
