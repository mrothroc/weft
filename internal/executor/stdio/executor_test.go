package stdio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

const stdioExecutorTestTimeout = 30 * time.Second

// TestStdioExecutorSendsQuest verifies that the executor writes a well-formed
// ExecuteRequest with the full quest JSON to the subprocess stdin.
func TestStdioExecutorSendsQuest(t *testing.T) {
	binary := buildTestExecutor(t, `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

type Envelope struct {
	Action string          `+"`"+`json:"action"`+"`"+`
	TaskID string          `+"`"+`json:"task_id"`+"`"+`
	Quest  json.RawMessage `+"`"+`json:"quest"`+"`"+`
}

type Quest struct {
	Task struct {
		ID    string `+"`"+`json:"id"`+"`"+`
		Title string `+"`"+`json:"title"`+"`"+`
	} `+"`"+`json:"task"`+"`"+`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		os.Exit(1)
	}

	var env Envelope
	if err := json.Unmarshal(scanner.Bytes(), &env); err != nil {
		fmt.Fprintf(os.Stderr, "unmarshal envelope: %v\n", err)
		os.Exit(1)
	}

	if env.Action != "execute" {
		fmt.Fprintf(os.Stderr, "expected action=execute, got %q\n", env.Action)
		os.Exit(1)
	}

	var quest Quest
	if err := json.Unmarshal(env.Quest, &quest); err != nil {
		fmt.Fprintf(os.Stderr, "unmarshal quest: %v\n", err)
		os.Exit(1)
	}

	// Echo back the task_id from the quest as a progress event to prove we received it.
	fmt.Printf("{\"action\":\"progress\",\"task_id\":\"%s\",\"percentage\":50,\"message\":\"received quest: %s\"}\n", quest.Task.ID, quest.Task.Title)
	fmt.Printf("{\"action\":\"complete\",\"task_id\":\"%s\",\"evidence\":[]}\n", quest.Task.ID)
}
`)

	se := NewStdioExecutor(binary)
	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			ID:    "quest-send-test",
			Title: "Verify Quest Sending",
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	events, err := se.Execute(ctx, "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var gotProgress bool
	var progressMsg string
	for ev := range events {
		if pe, ok := ev.(executor.ProgressEvent); ok {
			gotProgress = true
			progressMsg = pe.Message
			if pe.TaskID != "quest-send-test" {
				t.Errorf("progress task_id = %q, want %q", pe.TaskID, "quest-send-test")
			}
		}
	}
	if !gotProgress {
		t.Fatal("expected a ProgressEvent echoing back the quest task_id")
	}
	if progressMsg != "received quest: Verify Quest Sending" {
		t.Errorf("progress message = %q, want quest title echoed back", progressMsg)
	}
}

// TestStdioExecutorReadsEvents verifies that the executor correctly reads
// all event types (progress, complete, failed, escalate) from stdout.
func TestStdioExecutorReadsEvents(t *testing.T) {
	binary := buildTestExecutor(t, `package main

import "fmt"

func main() {
	fmt.Println("{\"action\":\"progress\",\"task_id\":\"t1\",\"percentage\":25,\"message\":\"starting\"}")
	fmt.Println("{\"action\":\"progress\",\"task_id\":\"t1\",\"percentage\":75,\"message\":\"almost done\"}")
	fmt.Println("{\"action\":\"complete\",\"task_id\":\"t1\",\"evidence\":[{\"type\":\"log\",\"content\":\"all tests passed\",\"source\":\"test-runner\"}]}")
}
`)

	se := NewStdioExecutor(binary)
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "t1", Title: "Read Events Test"},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	events, err := se.Execute(ctx, "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var collected []executor.Event
	for ev := range events {
		collected = append(collected, ev)
	}

	if len(collected) != 3 {
		t.Fatalf("expected 3 events, got %d: %v", len(collected), collected)
	}

	// First two are progress events.
	p1, ok := collected[0].(executor.ProgressEvent)
	if !ok {
		t.Fatalf("event 0: expected ProgressEvent, got %T", collected[0])
	}
	if p1.Percentage != 25 {
		t.Errorf("event 0 percentage = %d, want 25", p1.Percentage)
	}

	p2, ok := collected[1].(executor.ProgressEvent)
	if !ok {
		t.Fatalf("event 1: expected ProgressEvent, got %T", collected[1])
	}
	if p2.Percentage != 75 {
		t.Errorf("event 1 percentage = %d, want 75", p2.Percentage)
	}

	// Third is complete.
	ce, ok := collected[2].(executor.CompleteEvent)
	if !ok {
		t.Fatalf("event 2: expected CompleteEvent, got %T", collected[2])
	}
	if len(ce.Evidence) != 1 {
		t.Fatalf("complete evidence count = %d, want 1", len(ce.Evidence))
	}
	if ce.Evidence[0].Content != "all tests passed" {
		t.Errorf("evidence content = %q, want %q", ce.Evidence[0].Content, "all tests passed")
	}
}

// TestStdioExecutorProcessLifecycle tests spawn, context cancellation (kill),
// and non-zero exit code handling.
func TestStdioExecutorProcessLifecycle(t *testing.T) {
	t.Run("context_cancellation_kills_process", func(t *testing.T) {
		dir := t.TempDir()
		script := filepath.Join(dir, "slow-executor")
		content := "#!/bin/sh\nsleep 30\n"
		if err := os.WriteFile(script, []byte(content), 0755); err != nil {
			t.Fatal(err)
		}

		se := NewStdioExecutor(script)
		quest := &executor.Quest{
			Task: executor.TaskIdentity{ID: "cancel-test", Title: "Cancel"},
		}

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		events, err := se.Execute(ctx, "", quest)
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}

		// Drain events — must not hang.
		done := make(chan struct{})
		go func() {
			for range events {
			}
			close(done)
		}()

		select {
		case <-done:
			// Good — channel closed promptly.
		case <-time.After(5 * time.Second):
			t.Fatal("event channel not closed after context cancellation")
		}
	})

	t.Run("nonzero_exit_produces_failed_event", func(t *testing.T) {
		dir := t.TempDir()
		script := filepath.Join(dir, "fail-executor")
		content := "#!/bin/sh\necho '{\"action\":\"progress\",\"task_id\":\"t1\",\"percentage\":50,\"message\":\"working\"}'\nexit 1\n"
		if err := os.WriteFile(script, []byte(content), 0755); err != nil {
			t.Fatal(err)
		}

		se := NewStdioExecutor(script)
		quest := &executor.Quest{
			Task: executor.TaskIdentity{ID: "t1", Title: "Fail test"},
		}

		ctx, cancel := context.WithTimeout(context.Background(), stdioExecutorTestTimeout)
		defer cancel()

		events, err := se.Execute(ctx, "", quest)
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}

		hasFailed := false
		for ev := range events {
			if _, ok := ev.(executor.FailedEvent); ok {
				hasFailed = true
			}
		}
		if !hasFailed {
			t.Error("expected FailedEvent from non-zero exit")
		}
	})

	t.Run("zero_exit_no_spurious_failed", func(t *testing.T) {
		binary := buildTestExecutor(t, `package main

import "fmt"

func main() {
	fmt.Println("{\"action\":\"complete\",\"task_id\":\"t2\",\"evidence\":[]}")
}
`)
		se := NewStdioExecutor(binary)
		quest := &executor.Quest{
			Task: executor.TaskIdentity{ID: "t2", Title: "Clean exit"},
		}

		ctx, cancel := context.WithTimeout(context.Background(), stdioExecutorTestTimeout)
		defer cancel()

		events, err := se.Execute(ctx, "", quest)
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}

		for ev := range events {
			if _, ok := ev.(executor.FailedEvent); ok {
				t.Error("unexpected FailedEvent on clean exit")
			}
		}
	})
}

// TestStdioExecutorProtocolValidation verifies that the executor rejects
// unknown event types and events missing required fields.
func TestStdioExecutorProtocolValidation(t *testing.T) {
	t.Run("unknown_action_rejected", func(t *testing.T) {
		event, err := parseAndValidate(
			[]byte(`{"action":"unknown_type","task_id":"t1"}`),
			"t1",
		)
		if err == nil {
			t.Fatal("expected error for unknown action, got nil")
		}
		if event != nil {
			t.Errorf("expected nil event, got %T", event)
		}
	})

	t.Run("progress_missing_task_id", func(t *testing.T) {
		event, err := parseAndValidate(
			[]byte(`{"action":"progress","percentage":50,"message":"hi"}`),
			"t1",
		)
		if err == nil {
			t.Fatal("expected error for missing task_id, got nil")
		}
		if event != nil {
			t.Errorf("expected nil event, got %T", event)
		}
	})

	t.Run("progress_percentage_out_of_range", func(t *testing.T) {
		event, err := parseAndValidate(
			[]byte(`{"action":"progress","task_id":"t1","percentage":150,"message":"hi"}`),
			"t1",
		)
		if err == nil {
			t.Fatal("expected error for out-of-range percentage, got nil")
		}
		if event != nil {
			t.Errorf("expected nil event, got %T", event)
		}
	})

	t.Run("complete_missing_task_id", func(t *testing.T) {
		event, err := parseAndValidate(
			[]byte(`{"action":"complete","evidence":[]}`),
			"t1",
		)
		if err == nil {
			t.Fatal("expected error for missing task_id, got nil")
		}
		if event != nil {
			t.Errorf("expected nil event, got %T", event)
		}
	})

	t.Run("failed_missing_reason", func(t *testing.T) {
		event, err := parseAndValidate(
			[]byte(`{"action":"failed","task_id":"t1"}`),
			"t1",
		)
		if err == nil {
			t.Fatal("expected error for missing reason, got nil")
		}
		if event != nil {
			t.Errorf("expected nil event, got %T", event)
		}
	})

	t.Run("escalate_missing_question", func(t *testing.T) {
		event, err := parseAndValidate(
			[]byte(`{"action":"escalate","task_id":"t1","options":["a","b"]}`),
			"t1",
		)
		if err == nil {
			t.Fatal("expected error for missing question, got nil")
		}
		if event != nil {
			t.Errorf("expected nil event, got %T", event)
		}
	})

	t.Run("malformed_json_rejected", func(t *testing.T) {
		event, err := parseAndValidate(
			[]byte(`not json at all`),
			"t1",
		)
		if err == nil {
			t.Fatal("expected error for malformed JSON, got nil")
		}
		if event != nil {
			t.Errorf("expected nil event, got %T", event)
		}
	})

	t.Run("valid_progress_accepted", func(t *testing.T) {
		event, err := parseAndValidate(
			[]byte(`{"action":"progress","task_id":"t1","percentage":50,"message":"halfway"}`),
			"t1",
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		pe, ok := event.(executor.ProgressEvent)
		if !ok {
			t.Fatalf("expected ProgressEvent, got %T", event)
		}
		if pe.Percentage != 50 {
			t.Errorf("percentage = %d, want 50", pe.Percentage)
		}
	})

	t.Run("executor_skips_invalid_lines", func(t *testing.T) {
		// Build an executor that emits valid, invalid, and valid lines.
		dir := t.TempDir()
		script := filepath.Join(dir, "mixed-executor")
		content := `#!/bin/sh
echo '{"action":"progress","task_id":"t1","percentage":10,"message":"start"}'
echo '{"action":"bogus_action","task_id":"t1"}'
echo '{"action":"progress","percentage":50,"message":"missing task_id"}'
echo 'not json'
echo '{"action":"complete","task_id":"t1","evidence":[]}'
`
		if err := os.WriteFile(script, []byte(content), 0755); err != nil {
			t.Fatal(err)
		}

		se := NewStdioExecutor(script)
		quest := &executor.Quest{
			Task: executor.TaskIdentity{ID: "t1", Title: "Mixed"},
		}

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

		// Only 2 valid events should come through: progress(10%) and complete.
		if len(collected) != 2 {
			t.Fatalf("expected 2 valid events, got %d: %v", len(collected), describeEvents(collected))
		}

		if pe, ok := collected[0].(executor.ProgressEvent); !ok || pe.Percentage != 10 {
			t.Errorf("event 0: expected ProgressEvent(10%%), got %T", collected[0])
		}
		if _, ok := collected[1].(executor.CompleteEvent); !ok {
			t.Errorf("event 1: expected CompleteEvent, got %T", collected[1])
		}
	})
}

// describeEvents returns a string description of event types for test output.
func describeEvents(events []executor.Event) string {
	var types []string
	for _, ev := range events {
		types = append(types, fmt.Sprintf("%T", ev))
	}
	return fmt.Sprintf("%v", types)
}

// buildTestExecutor compiles a Go program from source and returns the binary path.
func buildTestExecutor(t *testing.T, source string) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	bin := filepath.Join(dir, "test-executor")

	if err := os.WriteFile(src, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("building test executor: %v", err)
	}

	return bin
}

// TestStdioAdapterFactory verifies that the factory correctly creates executors.
func TestStdioAdapterFactory(t *testing.T) {
	factory := NewFactory()

	t.Run("creates_executor_with_model_as_binary", func(t *testing.T) {
		exec, err := factory(executor.ExecutorConfig{
			Name:          "test-stdio",
			Adapter:       "stdio",
			Model:         "/usr/bin/echo",
			MaxConcurrent: 1,
		})
		if err != nil {
			t.Fatalf("factory error: %v", err)
		}
		if exec == nil {
			t.Fatal("expected non-nil executor")
		}
		se, ok := exec.(*StdioExecutor)
		if !ok {
			t.Fatalf("expected *StdioExecutor, got %T", exec)
		}
		if se.binaryPath != "/usr/bin/echo" {
			t.Errorf("binaryPath = %q, want %q", se.binaryPath, "/usr/bin/echo")
		}
	})

	t.Run("rejects_empty_model", func(t *testing.T) {
		_, err := factory(executor.ExecutorConfig{
			Name:          "bad",
			Adapter:       "stdio",
			Model:         "",
			MaxConcurrent: 1,
		})
		if err == nil {
			t.Fatal("expected error for empty Model, got nil")
		}
	})
}

// TestStdioExecutorFullQuestJSON verifies the full quest JSON including context
// fields is passed through to the subprocess.
func TestStdioExecutorFullQuestJSON(t *testing.T) {
	// Build an executor that parses the quest and echoes back project name.
	binary := buildTestExecutor(t, `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

type Envelope struct {
	Quest json.RawMessage `+"`"+`json:"quest"`+"`"+`
}

type Quest struct {
	Task struct {
		ID string `+"`"+`json:"id"`+"`"+`
	} `+"`"+`json:"task"`+"`"+`
	Context struct {
		Extra map[string]string `+"`"+`json:"extra"`+"`"+`
	} `+"`"+`json:"context"`+"`"+`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		os.Exit(1)
	}

	var env Envelope
	json.Unmarshal(scanner.Bytes(), &env)

	var quest Quest
	json.Unmarshal(env.Quest, &quest)

	fmt.Printf("{\"action\":\"progress\",\"task_id\":\"%s\",\"percentage\":100,\"message\":\"%s\"}\n", quest.Task.ID, quest.Context.Extra["project_name"])
	fmt.Printf("{\"action\":\"complete\",\"task_id\":\"%s\",\"evidence\":[]}\n", quest.Task.ID)
}
`)

	se := NewStdioExecutor(binary)
	quest := &executor.Quest{
		Task: executor.TaskIdentity{
			ID:    "full-quest-test",
			Title: "Full Quest",
		},
		Context: executor.ExecutionContext{
			Extra: map[string]any{"project_name": "my-project"},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	events, err := se.Execute(ctx, "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	for ev := range events {
		if pe, ok := ev.(executor.ProgressEvent); ok {
			if pe.Message != "my-project" {
				t.Errorf("expected project name in message, got %q", pe.Message)
			}
		}
	}
}

// TestStdioExecutorHandlesAllEventTypes verifies that progress, complete,
// failed, and escalate events are all correctly parsed from stdout.
func TestStdioExecutorHandlesAllEventTypes(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "all-events")
	lines := []string{
		`{"action":"progress","task_id":"t1","percentage":10,"message":"starting"}`,
		`{"action":"escalate","task_id":"t1","question":"which approach?","options":["a","b"]}`,
		`{"action":"failed","task_id":"t1","reason":"could not compile","attempt_count":1}`,
	}
	content := "#!/bin/sh\n"
	for _, l := range lines {
		content += fmt.Sprintf("echo '%s'\n", l)
	}
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	se := NewStdioExecutor(script)
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "t1", Title: "All events"},
	}

	ctx, cancel := context.WithTimeout(context.Background(), stdioExecutorTestTimeout)
	defer cancel()

	events, err := se.Execute(ctx, "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var types []string
	for ev := range events {
		types = append(types, ev.Type())
	}

	expected := []string{"progress", "escalate", "failed"}
	if len(types) != len(expected) {
		t.Fatalf("expected %d events, got %d: %v", len(expected), len(types), types)
	}
	for i, want := range expected {
		if types[i] != want {
			t.Errorf("event %d: type = %q, want %q", i, types[i], want)
		}
	}
}

// Test parseAndValidate with valid JSON for each event type.
func TestParseAndValidate(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
		wantNil bool
	}{
		{
			name:    "empty line",
			input:   "",
			wantNil: true,
		},
		{
			name:    "valid progress",
			input:   `{"action":"progress","task_id":"t1","percentage":50,"message":"hi"}`,
			wantErr: false,
		},
		{
			name:    "valid complete",
			input:   `{"action":"complete","task_id":"t1","evidence":[]}`,
			wantErr: false,
		},
		{
			name:    "valid failed",
			input:   `{"action":"failed","task_id":"t1","reason":"oops","attempt_count":1}`,
			wantErr: false,
		},
		{
			name:    "valid escalate",
			input:   `{"action":"escalate","task_id":"t1","question":"what?","options":["a"]}`,
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			event, err := parseAndValidate([]byte(tc.input), "t1")
			if tc.wantErr && err == nil {
				t.Fatal("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantNil && event != nil {
				t.Errorf("expected nil event, got %T", event)
			}
			if !tc.wantNil && !tc.wantErr && event == nil {
				t.Error("expected non-nil event")
			}
		})
	}
}

// Verify JSON round-trip of ExecuteRequest to confirm protocol structure.
func TestExecuteRequestFormat(t *testing.T) {
	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "t1", Title: "Test"},
	}
	questJSON, err := json.Marshal(quest)
	if err != nil {
		t.Fatal(err)
	}
	req := executor.ExecuteRequest{
		Action: executor.ActionExecute,
		TaskID: "t1",
		Quest:  questJSON,
	}
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["action"] != "execute" {
		t.Errorf("action = %v, want execute", parsed["action"])
	}
	if parsed["task_id"] != "t1" {
		t.Errorf("task_id = %v, want t1", parsed["task_id"])
	}
	if parsed["quest"] == nil {
		t.Error("quest field is nil")
	}
}

func TestStdioExecutorFrameLimitRecovers(t *testing.T) {
	const taskID = "stdout-frame"
	dir := t.TempDir()
	script := filepath.Join(dir, "engine")
	// Close stderr before replay so even a broken stdout reader can reach Wait.
	executortest.WriteFakeEngine(t, script, "#!/bin/sh\nexec 2>&-\nexec /bin/cat \"$1\"\n")
	large := strings.Repeat("x", 2<<20) + "end of large event"
	frame := func(message string) string {
		return fmt.Sprintf(`{"action":"progress","task_id":%q,"percentage":50,"message":%q}`, taskID, message)
	}
	oversize := frame(strings.Repeat("y", transport.DefaultMaxFrameBytes))
	fixture := filepath.Join(dir, "events")
	if err := os.WriteFile(fixture, []byte(strings.Join([]string{
		frame(large), oversize, frame("after oversize"),
		`{"action":"complete","task_id":"stdout-frame","evidence":[]}`, "",
	}, "\n")), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events, err := NewStdioExecutor(script, fixture).Execute(ctx, "", &executor.Quest{
		Task: executor.TaskIdentity{ID: taskID},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var got []executor.Event
	for event := range events {
		got = append(got, event)
	}
	if len(got) != 4 {
		t.Fatalf("received %d events, want large progress, FRAME_TOO_LARGE, later progress, and completion", len(got))
	}
	if p, ok := got[0].(executor.ProgressEvent); !ok || p.Message != large {
		t.Errorf("first event (%T) did not deliver the %d-byte message intact", got[0], len(large))
	}
	failure, ok := got[1].(executor.FailedEvent)
	var size *transport.FrameSizeError
	if !ok || !errors.As(failure.Err, &size) || size.ErrorCode() != transport.ProtocolCodeFrameTooLarge {
		t.Errorf("second event = %T, error = %v, want typed FRAME_TOO_LARGE", got[1], failure.Err)
	} else if failure.Action != executor.ActionFailed || failure.TaskID != taskID ||
		size.Limit != transport.DefaultMaxFrameBytes || size.Observed != int64(len(oversize)) {
		t.Errorf("wrong failure metadata: %+v, limit = %d, observed = %d", failure, size.Limit, size.Observed)
	}
	if p, ok := got[2].(executor.ProgressEvent); !ok || p.Message != "after oversize" {
		t.Errorf("third event (%T) did not deliver the progress after the oversized line", got[2])
	}
	if complete, ok := got[3].(executor.CompleteEvent); !ok || complete.TaskID != taskID {
		t.Errorf("last event (%T) did not deliver completion for %s", got[3], taskID)
	}
}

// errReader returns the configured bytes (if any) on the first read and
// then an error on the second. Used to drive drainStderr through the
// non-EOF error branch without spinning a real subprocess.
type errReader struct {
	data []byte
	err  error
	read bool
}

func (r *errReader) Read(p []byte) (int, error) {
	if !r.read && len(r.data) > 0 {
		n := copy(p, r.data)
		r.read = true
		return n, nil
	}
	return 0, r.err
}

// captureSlog redirects slog.Default to a buffer for the duration of fn
// and returns whatever was logged. The previous default is restored even
// on panic. The buffer is only read after fn returns synchronously, so no
// mutex is required.
func captureSlog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	handler := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	prev := slog.Default()
	slog.SetDefault(slog.New(handler))
	defer slog.SetDefault(prev)
	fn()
	return buf.String()
}

// TestDrainStderrLogsReadError verifies that drainStderr surfaces a
// non-EOF read failure via slog at Warn rather than silently discarding
// the error. An earlier fix addressed the case where an io.ReadAll error
// was previously assigned to `_`.
func TestDrainStderrLogsReadError(t *testing.T) {
	r := &errReader{
		data: []byte("partial stderr bytes\n"),
		err:  errors.New("synthetic pipe read failure"),
	}

	var got []byte
	logs := captureSlog(t, func() {
		got = drainStderr(r, "/bin/fake", "task-42")
	})

	if string(got) != "partial stderr bytes\n" {
		t.Errorf("drainStderr returned %q, want partial bytes preserved", string(got))
	}
	if !strings.Contains(logs, "stderr read error") {
		t.Errorf("expected slog warning about stderr read error, got: %s", logs)
	}
	if !strings.Contains(logs, "synthetic pipe read failure") {
		t.Errorf("expected underlying error in log, got: %s", logs)
	}
	if !strings.Contains(logs, "task_id=task-42") {
		t.Errorf("expected task_id attribute in log, got: %s", logs)
	}
	if !strings.Contains(logs, "binary=stdio") {
		t.Errorf("expected binary attribute in log, got: %s", logs)
	}
}

// TestDrainStderrCleanEOFNoLog verifies that drainStderr does not log
// anything when the reader returns io.EOF normally — io.EOF is the
// happy path for io.ReadAll and must not be treated as truncation.
func TestDrainStderrCleanEOFNoLog(t *testing.T) {
	r := strings.NewReader("clean stderr\n")
	var got []byte
	logs := captureSlog(t, func() {
		got = drainStderr(r, "/bin/fake", "task-clean")
	})
	if string(got) != "clean stderr\n" {
		t.Errorf("drainStderr returned %q, want clean stderr", string(got))
	}
	if strings.Contains(logs, "stderr read error") {
		t.Errorf("did not expect warning on clean EOF, got: %s", logs)
	}
}

// TestDrainStderrCapsAtLimit verifies the retained safe diagnostic cap. Zero
// bytes are disjoint from the ASCII test inventories, so masking cannot shrink
// the flood and accidentally hide a missing retention limit.
func TestDrainStderrCapsAtLimit(t *testing.T) {
	// Reader that produces more than stderrCap bytes via repeated reads.
	r := io.MultiReader(
		bytes.NewReader(make([]byte, stderrCap)),
		bytes.NewReader(make([]byte, 1024)), // beyond cap
	)
	got := drainStderr(r, "/bin/fake", "task-cap")
	if len(got) != stderrCap {
		t.Fatalf("drainStderr returned %d bytes, want exactly stderrCap=%d", len(got), stderrCap)
	}
}
