package daemonproto

import (
	"encoding/json"
	"testing"
)

func TestTaskRangeReserveCommandIsAdditive(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := json.RawMessage(`{"expected_updated_at":"2026-10-20T00:00:00Z","range_precondition":{"entry":"alpha","position":{"version":1,"task_id":"task","store_id":"store","status":"todo","updated_at":"2026-10-20T00:00:00Z","process_name":"opaque","definition_fingerprint":"digest"}}}`)
	command, err := DecodeTaskAdhocCommand(raw)
	if err != nil {
		t.Fatalf("versioned range reserve command rejected: %v", err)
	}
	encoded, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["range_precondition"]; !ok {
		t.Fatal("lost reserve precondition")
	}
	legacy, err := json.Marshal(TaskAdhocCommand{})
	if err != nil {
		t.Fatal(err)
	}
	if string(legacy) != "{}" {
		t.Fatalf("legacy shape=%s", legacy)
	}
}

func TestTaskRangePositionDecodersFailClosed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, raw := range []string{`null`, `{}`, `{"version":2,"task_id":"task"}`, `{"version":1,"task_id":"task","extra":true}`} {
		if _, err := DecodeTaskRangePositionParams([]byte(raw)); err == nil {
			t.Errorf("params accepted %s", raw)
		}
	}
	for _, raw := range []string{`null`, `{}`, `{"version":1,"task_id":"task"}`} {
		if _, err := DecodeTaskRangePositionResult([]byte(raw)); err == nil {
			t.Errorf("result accepted %s", raw)
		}
	}
}
