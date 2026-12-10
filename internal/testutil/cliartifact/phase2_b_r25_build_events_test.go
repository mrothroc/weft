package cliartifact

import (
	"encoding/json"
	"fmt"
	"testing"
)

// BuildEvent has only output and failure, no success terminal (the pinned
// cmd/go/internal/help/helpdoc.go, JSON build output). A failure terminates
// the R25 execution; this ledger also refuses later events for that import.
type bR25BuildEvents struct{ terminal map[string]bool }

func (b *bR25BuildEvents) step(e bR25Event, phase, root string) error {
	if phase == "done" {
		return fmt.Errorf("r25_refused: event after package completion")
	}
	if e.ImportPath == "" || e.Package != "" || e.Test != "" || (e.Action != "build-output" && e.Action != "build-fail") {
		return fmt.Errorf("r25_refused: invalid JSON event")
	}
	if b.terminal == nil {
		b.terminal = map[string]bool{}
	}
	if b.terminal[e.ImportPath] {
		if e.Action == "build-fail" {
			return fmt.Errorf("r25_refused: duplicate build terminal")
		}
		return fmt.Errorf("r25_refused: build output after terminal")
	}
	if e.Action == "build-fail" {
		b.terminal[e.ImportPath] = true
		return fmt.Errorf("r25_refused: build failure")
	}
	if root != "" && root != "done" {
		return fmt.Errorf("r25_refused: build event while root active")
	}
	return nil
}

func testBR25BuildEvents(t *testing.T) {
	event := func(action, test string) string {
		raw, _ := json.Marshal(bR25Event{Action: action, Package: bR25Package, Test: test})
		return string(raw) + "\n"
	}
	build := func(action, path string) string {
		raw, _ := json.Marshal(bR25Event{Action: action, ImportPath: path, Output: "build diagnostic"})
		return string(raw) + "\n"
	}
	prefix := event("start", "") + event("run", bR25Root)
	suffix := event("pass", bR25Root) + event("pass", "")
	failure := build("build-fail", bR25Package)
	tests := []struct{ name, raw, want string }{
		{"failure_before_root", failure + prefix + suffix, "r25_refused: build failure"},
		{"failure_during_root", prefix + failure + suffix, "r25_refused: build failure"},
		{"duplicate_terminals", failure + failure + prefix + suffix, "r25_refused: build failure"},
		{"output_after_failure", failure + build("build-output", bR25Package) + prefix + suffix, "r25_refused: build failure"},
		{"output_during_root", prefix + build("build-output", bR25Package) + suffix, "r25_refused: build event while root active"},
		{"output_after_completion", prefix + suffix + build("build-output", bR25Package), "r25_refused: event after package completion"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := bR25Events([]byte(tc.raw))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
			t.Log("WATCHED", err)
		})
	}
	t.Run("transitions", func(t *testing.T) {
		ledger := &bR25BuildEvents{}
		failure := bR25Event{Action: "build-fail", ImportPath: "fixture"}
		if err := ledger.step(failure, "unstarted", ""); err == nil || err.Error() != "r25_refused: build failure" {
			t.Fatalf("build failure not refused: %v", err)
		}
		for _, tc := range []struct{ action, want string }{{"build-fail", "r25_refused: duplicate build terminal"}, {"build-output", "r25_refused: build output after terminal"}} {
			err := ledger.step(bR25Event{Action: tc.action, ImportPath: "fixture"}, "unstarted", "")
			if err == nil || err.Error() != tc.want {
				t.Fatalf("want %q got %v", tc.want, err)
			}
			t.Log("WATCHED", err)
		}
		if err := ledger.step(bR25Event{Action: "build-output", ImportPath: "other"}, "unstarted", ""); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("valid_pre_root_output", func(t *testing.T) {
		if _, err := bR25Events([]byte(build("build-output", bR25Package) + prefix + suffix)); err != nil {
			t.Fatal(err)
		}
	})
}
