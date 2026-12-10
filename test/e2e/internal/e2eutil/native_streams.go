package e2eutil

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// This file is the single home for the native engine-stream contracts used by
// e2e fixtures. The codex adapter invokes staged sessions as
// `exec [resume <thread>] ... --json -` and parses stdout as JSONL
// (internal/executor/codex/streamjson.go): thread.started, then an optional
// item.completed carrying an agent_message, then turn.completed. The pi adapter
// instead expects a session file written to its --session path
// (internal/executor/pi/session.go). Fixture scripts compose the fragments
// below so a contract change lands here once.

// NativeCodexStream returns a POSIX sh fragment implementing the codex
// native-stream contract for a fixture script.
//
// messageVar and threadVar name shell variables the caller has set before
// including the fragment: the agent message text and the native thread id. The
// fragment inspects "$@" for --json and, when present, emits thread.started
// (threadVar, or the id from `exec resume <id>`), item.completed with an
// agent_message built from messageVar, and turn.completed. Without --json it
// prints messageVar as a plain line, which is what the legacy one-shot path
// expects.
func NativeCodexStream(messageVar, threadVar string) string {
	return fmt.Sprintf(`json=false
if [ "${1:-}" = exec ] && [ "${2:-}" = resume ]; then %[2]s=$3; fi
for arg in "$@"; do
  case "$arg" in --json) json=true ;; esac
done
if $json; then
  printf '{"type":"thread.started","thread_id":"%%s"}\n' "$%[2]s"
  printf '{"type":"item.completed","item":{"type":"agent_message","text":"%%s"}}\n' "$%[1]s"
  printf '{"type":"turn.completed"}\n'
else
  printf '%%s\n' "$%[1]s"
fi`, messageVar, threadVar)
}

// PiNativeSession returns a POSIX sh fragment that writes the session file the
// pi adapter reads back from its --session path. sessionVar names the shell
// variable holding the session id; the fragment scans "$@" for --session and
// writes nothing when it is absent.
func PiNativeSession(sessionVar string) string {
	return fmt.Sprintf(`native_session_path=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--session" ]; then native_session_path="$a"; fi
  prev="$a"
done
if [ -n "$native_session_path" ]; then
  printf '{"Type":"session","Version":3,"ID":"%%s","Timestamp":"%%s","Cwd":"%%s"}\n' "$%s" "$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ)" "$(pwd -P)" > "$native_session_path"
fi`, sessionVar)
}

type nativeCodexEvent struct {
	Type     string           `json:"type"`
	ThreadID string           `json:"thread_id,omitempty"`
	Model    string           `json:"model,omitempty"`
	Item     *nativeCodexItem `json:"item,omitempty"`
}

type nativeCodexItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// NativeCodexSessionStream returns the JSONL records for one successful codex
// native session: thread.started (with an optional model), item.completed with
// an agent_message, and turn.completed, one record per line. Go fixtures that
// emit the stream directly use this instead of re-typing the record shapes.
func NativeCodexSessionStream(threadID, model, message string) []byte {
	events := []nativeCodexEvent{
		{Type: "thread.started", ThreadID: threadID, Model: model},
		{Type: "item.completed", Item: &nativeCodexItem{Type: "agent_message", Text: message}},
		{Type: "turn.completed"},
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, event := range events {
		// Encode into a bytes.Buffer cannot fail for these value types.
		_ = enc.Encode(event)
	}
	return b.Bytes()
}

// NativeClaudeResultStream returns a final-only Claude stream-json response.
// The adapter mirrors the decoded result text when there are no partial deltas.
func NativeClaudeResultStream(message string) string {
	record, _ := json.Marshal(struct {
		Type   string `json:"type"`
		Result string `json:"result"`
	}{Type: "result", Result: message})
	return string(record) + "\n"
}
