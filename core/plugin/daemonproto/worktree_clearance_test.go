package daemonproto

import (
	"encoding/json"
	"math"
	"strconv"
	"testing"
)

func validClearanceBeginJSON() string {
	return `{"version":1,"hold_id":"hold-1","owner":"owner-1","task_id":"task-1","run_id":"run-1","workspace_path":"/repo/tree","repo_root":"/repo","ttl_ms":60000}`
}

func TestDecodePoolWorktreeClearanceBeginParams(t *testing.T) {
	params, err := DecodePoolWorktreeClearanceBeginParams(json.RawMessage(validClearanceBeginJSON()))
	if err != nil {
		t.Fatalf("valid begin params refused: %v", err)
	}
	if params.Version != 1 || params.HoldID != "hold-1" || params.TTLMS != 60000 {
		t.Fatalf("decoder lost fields: %+v", params)
	}
	// TTL bounds mirror the store's [1s,10m] window; a raw wire value must not
	// wrap time.Duration into that window.
	begin := func(ttl string) string {
		return `{"version":1,"hold_id":"hold-1","owner":"owner-1","task_id":"task-1","run_id":"run-1","workspace_path":"/repo/tree","repo_root":"/repo","ttl_ms":` + ttl + `}`
	}
	for name, raw := range map[string]string{
		"unknown field":   `{"version":1,"hold_id":"hold-1","owner":"owner-1","task_id":"task-1","run_id":"run-1","workspace_path":"/repo/tree","repo_root":"/repo","ttl_ms":60000,"surprise":true}`,
		"version zero":    `{"version":0,"hold_id":"hold-1","owner":"owner-1","task_id":"task-1","run_id":"run-1","workspace_path":"/repo/tree","repo_root":"/repo","ttl_ms":60000}`,
		"version two":     `{"version":2,"hold_id":"hold-1","owner":"owner-1","task_id":"task-1","run_id":"run-1","workspace_path":"/repo/tree","repo_root":"/repo","ttl_ms":60000}`,
		"missing version": `{"hold_id":"hold-1","owner":"owner-1","task_id":"task-1","run_id":"run-1","workspace_path":"/repo/tree","repo_root":"/repo","ttl_ms":60000}`,
		"ttl zero":        begin("0"),
		"ttl negative":    begin("-1"),
		"ttl over max":    begin("600001"),
		"ttl max int64":   begin(strconv.FormatInt(math.MaxInt64, 10)),
	} {
		if _, err := DecodePoolWorktreeClearanceBeginParams(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: malformed begin params accepted", name)
		}
	}
}

func TestDecodePoolWorktreeClearanceBeginParamsTaskless(t *testing.T) {
	for name, raw := range map[string]string{
		"empty task id":   `{"version":1,"hold_id":"hold-1","owner":"owner-1","task_id":"","run_id":"run-1","workspace_path":"/repo/tree","repo_root":"/repo","ttl_ms":60000}`,
		"missing task id": `{"version":1,"hold_id":"hold-1","owner":"owner-1","run_id":"run-1","workspace_path":"/repo/tree","repo_root":"/repo","ttl_ms":60000}`,
	} {
		params, err := DecodePoolWorktreeClearanceBeginParams(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("%s: taskless begin params refused: %v", name, err)
		}
		if params.TaskID != "" {
			t.Fatalf("%s: task id = %q, want empty", name, params.TaskID)
		}
	}
}

func TestDecodePoolWorktreeClearanceEndParams(t *testing.T) {
	params, err := DecodePoolWorktreeClearanceEndParams(json.RawMessage(`{"version":1,"hold_id":"hold-1","owner":"owner-1"}`))
	if err != nil {
		t.Fatalf("valid end params refused: %v", err)
	}
	if params.Version != 1 || params.HoldID != "hold-1" || params.Owner != "owner-1" {
		t.Fatalf("decoder lost fields: %+v", params)
	}
	for name, raw := range map[string]string{
		"unknown field":   `{"version":1,"hold_id":"hold-1","owner":"owner-1","surprise":true}`,
		"version two":     `{"version":2,"hold_id":"hold-1","owner":"owner-1"}`,
		"missing version": `{"hold_id":"hold-1","owner":"owner-1"}`,
	} {
		if _, err := DecodePoolWorktreeClearanceEndParams(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: malformed end params accepted", name)
		}
	}
}

func TestDecodePoolWorktreeClearanceResult(t *testing.T) {
	result, err := DecodePoolWorktreeClearanceResult(json.RawMessage(`{"clear":true,"reason":"","expires_at":"2040-01-02T03:04:05.000000000Z"}`))
	if err != nil {
		t.Fatalf("valid result refused: %v", err)
	}
	if !result.Clear || result.ExpiresAt != "2040-01-02T03:04:05.000000000Z" {
		t.Fatalf("decoder lost fields: %+v", result)
	}
	for name, raw := range map[string]string{
		"unknown field": `{"clear":true,"reason":"","expires_at":"2040-01-02T03:04:05.000000000Z","surprise":true}`,
	} {
		if _, err := DecodePoolWorktreeClearanceResult(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: malformed result accepted", name)
		}
	}
}
