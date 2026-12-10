package stdio

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor"
)

// TestParseAndValidateTaskIDContract pins the decided task-identity contract:
//
//   - a non-empty dispatched task ID matches the executor event's task_id
//     exactly, and a mismatch is refused with an error naming both IDs;
//   - an empty (taskless) dispatched ID has no task to mismatch, so any
//     non-empty event task_id is accepted;
//   - an empty event task_id is refused for every action, as it always was.
func TestParseAndValidateTaskIDContract(t *testing.T) {
	const (
		dispatched = "task-dispatched"
		foreign    = "task-from-earlier-run"
	)

	progress := func(id string) string {
		return `{"action":"progress","task_id":"` + id + `","percentage":50,"message":"hi"}`
	}
	complete := func(id string) string {
		return `{"action":"complete","task_id":"` + id + `","evidence":[]}`
	}
	failed := func(id string) string {
		return `{"action":"failed","task_id":"` + id + `","reason":"oops","attempt_count":1}`
	}
	escalate := func(id string) string {
		return `{"action":"escalate","task_id":"` + id + `","question":"what?","options":["a"]}`
	}

	tests := []struct {
		name       string
		input      string
		dispatched string
		// wantAccepted marks the control rows that must parse cleanly.
		wantAccepted bool
		// wantError lists substrings the refusal must contain.
		wantError []string
	}{
		// A non-empty dispatched ID refuses a foreign event, naming both IDs.
		{name: "progress_mismatch_refused", input: progress(foreign), dispatched: dispatched, wantError: []string{dispatched, foreign}},
		{name: "complete_mismatch_refused", input: complete(foreign), dispatched: dispatched, wantError: []string{dispatched, foreign}},
		{name: "failed_mismatch_refused", input: failed(foreign), dispatched: dispatched, wantError: []string{dispatched, foreign}},
		{name: "escalate_mismatch_refused", input: escalate(foreign), dispatched: dispatched, wantError: []string{dispatched, foreign}},

		// An empty event task_id is refused for every action (control).
		{name: "progress_empty_task_id_refused", input: progress(""), dispatched: dispatched, wantError: []string{"missing required field task_id"}},
		{name: "complete_empty_task_id_refused", input: complete(""), dispatched: dispatched, wantError: []string{"missing required field task_id"}},
		{name: "failed_empty_task_id_refused", input: failed(""), dispatched: dispatched, wantError: []string{"missing required field task_id"}},
		{name: "escalate_empty_task_id_refused", input: escalate(""), dispatched: dispatched, wantError: []string{"missing required field task_id"}},

		// A matching task_id is accepted (control).
		{name: "progress_matching_accepted", input: progress(dispatched), dispatched: dispatched, wantAccepted: true},
		{name: "complete_matching_accepted", input: complete(dispatched), dispatched: dispatched, wantAccepted: true},
		{name: "failed_matching_accepted", input: failed(dispatched), dispatched: dispatched, wantAccepted: true},
		{name: "escalate_matching_accepted", input: escalate(dispatched), dispatched: dispatched, wantAccepted: true},

		// A taskless run (empty dispatched ID) has no task to mismatch, so a
		// foreign non-empty event task_id is accepted.
		{name: "progress_taskless_accepts_foreign", input: progress(foreign), dispatched: "", wantAccepted: true},
		{name: "complete_taskless_accepts_foreign", input: complete(foreign), dispatched: "", wantAccepted: true},
		{name: "failed_taskless_accepts_foreign", input: failed(foreign), dispatched: "", wantAccepted: true},
		{name: "escalate_taskless_accepts_foreign", input: escalate(foreign), dispatched: "", wantAccepted: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			event, err := parseAndValidate([]byte(tc.input), tc.dispatched)
			if tc.wantAccepted {
				if err != nil {
					t.Fatalf("parseAndValidate(%q) = error %v; want accepted", tc.dispatched, err)
				}
				if event == nil {
					t.Fatal("expected a non-nil event, got nil")
				}
				return
			}
			if err == nil {
				t.Fatalf("parseAndValidate(%q) = nil error; want refusal", tc.dispatched)
			}
			if event != nil {
				t.Fatalf("parseAndValidate returned event %T alongside error %v", event, err)
			}
			for _, want := range tc.wantError {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %q", err.Error(), want)
				}
			}
		})
	}
}

// TestStdioExecutorForeignTaskIDIsTerminal proves the read loop treats a
// task_id mismatch as terminal. The fake engine first reports matching
// progress, then a complete event for a foreign task, then a matching
// complete. The foreign event must become one FailedEvent naming both IDs,
// and no further event (including the trailing matching complete) may be
// delivered.
func TestStdioExecutorForeignTaskIDIsTerminal(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "foreign-task")
	content := `#!/bin/sh
echo '{"action":"progress","task_id":"task-dispatched","percentage":10,"message":"mine"}'
echo '{"action":"complete","task_id":"task-other","evidence":[]}'
echo '{"action":"complete","task_id":"task-dispatched","evidence":[]}'
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	se := NewStdioExecutor(script)
	quest := &executor.Quest{Task: executor.TaskIdentity{ID: "task-dispatched", Title: "Foreign"}}

	ctx, cancel := context.WithTimeout(context.Background(), stdioExecutorTestTimeout)
	defer cancel()

	events, err := se.Execute(ctx, "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var collected []executor.Event
	for ev := range events {
		collected = append(collected, ev)
	}

	if len(collected) != 2 {
		t.Fatalf("expected progress + one FailedEvent, got %d: %s", len(collected), describeEvents(collected))
	}
	if _, ok := collected[0].(executor.ProgressEvent); !ok {
		t.Fatalf("event 0 = %T, want ProgressEvent", collected[0])
	}
	failure, ok := collected[1].(executor.FailedEvent)
	if !ok {
		t.Fatalf("event 1 = %T, want FailedEvent", collected[1])
	}
	if failure.TaskID != "task-dispatched" {
		t.Errorf("FailedEvent.TaskID = %q, want the dispatched id", failure.TaskID)
	}
	for _, want := range []string{"task-dispatched", "task-other"} {
		if !strings.Contains(failure.Reason, want) {
			t.Errorf("FailedEvent.Reason %q does not name %q", failure.Reason, want)
		}
	}
	for _, ev := range collected {
		if _, ok := ev.(executor.CompleteEvent); ok {
			t.Fatalf("a complete event was accepted despite the foreign task_id: %s", describeEvents(collected))
		}
	}
}

// TestStdioExecutorForeignTaskIDDrainsRemainder reproduces the hang that a
// terminal mismatch used to cause: stopping the read after the foreign event
// leaves a still-writing engine blocked on a full stdout pipe, so the process
// never exits and the run waits for its context deadline. The fake engine here
// emits a foreign complete, then 300 lines of ~1 KiB progress JSON for the
// dispatched task (well over any pipe buffer), then exits non-zero. The reader
// must drain the remainder without emitting any further event, so the run ends
// promptly with exactly one FailedEvent — no waitFailure and no scanner-abort
// event — and the channel closes well inside the promptness bound.
func TestStdioExecutorForeignTaskIDDrainsRemainder(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "foreign-then-flood")
	content := `#!/bin/sh
echo '{"action":"complete","task_id":"task-other","evidence":[]}'
pad=$(printf '%1000s' '' | tr ' ' x)
i=0
while [ "$i" -lt 300 ]; do
  printf '{"action":"progress","task_id":"task-dispatched","percentage":50,"message":"%s"}\n' "$pad"
  i=$((i + 1))
done
exit 1
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	se := NewStdioExecutor(script)
	quest := &executor.Quest{Task: executor.TaskIdentity{ID: "task-dispatched", Title: "Drain remainder"}}

	ctx, cancel := context.WithTimeout(context.Background(), stdioExecutorTestTimeout)
	defer cancel()

	events, err := se.Execute(ctx, "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var collected []executor.Event
	done := make(chan struct{})
	go func() {
		for ev := range events {
			collected = append(collected, ev)
		}
		close(done)
	}()

	// Bound the wait with the package's existing promptness pattern.
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("event channel not closed promptly after a foreign-task mismatch (engine blocked on a full stdout pipe?)")
	}

	if len(collected) != 1 {
		t.Fatalf("expected exactly one FailedEvent, got %d: %s", len(collected), describeEvents(collected))
	}
	failure, ok := collected[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("event 0 = %T, want FailedEvent", collected[0])
	}
	for _, want := range []string{"task-dispatched", "task-other"} {
		if !strings.Contains(failure.Reason, want) {
			t.Errorf("FailedEvent.Reason %q does not name %q", failure.Reason, want)
		}
	}
}

// TestStdioExecutorProtocolViolationsStayLenient is the control for the
// terminal mismatch path: malformed JSON, an out-of-range percentage, an
// unknown action, and an empty task_id remain silently skipped, and the
// matching terminal event still arrives.
func TestStdioExecutorProtocolViolationsStayLenient(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "lenient")
	content := `#!/bin/sh
echo 'not json'
echo '{"action":"progress","task_id":"task-dispatched","percentage":150,"message":"out of range"}'
echo '{"action":"bogus_action","task_id":"task-dispatched"}'
echo '{"action":"progress","percentage":50,"message":"missing task_id"}'
echo '{"action":"progress","task_id":"task-dispatched","percentage":50,"message":"ok"}'
echo '{"action":"complete","task_id":"task-dispatched","evidence":[]}'
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	se := NewStdioExecutor(script)
	quest := &executor.Quest{Task: executor.TaskIdentity{ID: "task-dispatched", Title: "Lenient"}}

	ctx, cancel := context.WithTimeout(context.Background(), stdioExecutorTestTimeout)
	defer cancel()

	events, err := se.Execute(ctx, "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var collected []executor.Event
	for ev := range events {
		collected = append(collected, ev)
	}

	if len(collected) != 2 {
		t.Fatalf("expected progress + complete, got %d: %s", len(collected), describeEvents(collected))
	}
	if pe, ok := collected[0].(executor.ProgressEvent); !ok || pe.Percentage != 50 {
		t.Fatalf("event 0 = %T (%v), want ProgressEvent(50)", collected[0], collected[0])
	}
	if _, ok := collected[1].(executor.CompleteEvent); !ok {
		t.Fatalf("event 1 = %T, want CompleteEvent", collected[1])
	}
	for _, ev := range collected {
		if _, ok := ev.(executor.FailedEvent); ok {
			t.Fatalf("a non-mismatch protocol violation became terminal: %s", describeEvents(collected))
		}
	}
}
