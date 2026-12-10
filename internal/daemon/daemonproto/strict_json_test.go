package daemonproto

import (
	"wefthq.dev/weft/core/plugin/daemonproto"

	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestTaskAdhocCaseVariantOverride(t *testing.T) {
	var p struct {
		Allowed bool `json:"allowed"`
	}
	if err := daemonproto.DecodeClosed([]byte(`{"allowed":false,"ALLOWED":true}`), &p); err == nil || !strings.Contains(err.Error(), "strict-json-v1") {
		t.Fatalf("upgrade refusal required: %v", err)
	}
}
func TestDecodeParamsCaseVariantOverride(t *testing.T) {
	var p struct {
		Allowed bool `json:"allowed"`
	}
	for _, raw := range []string{`{"allowed":false,"ALLOWED":true}`, `{"Allowed":true}`, `{"allowed":true,"legacy":true}`} {
		err := DecodeParams([]byte(raw), &p, "worker")
		var strict *transport.ProtocolError
		if !errors.As(err, &strict) || strict.Code != daemonproto.CodeInvalidParams || strict.Details["error_kind"] != "strict_json_upgrade_required" || strict.Details["rule"] == nil || !strings.Contains(err.Error(), "strict-json-v1") {
			t.Fatalf("typed upgrade refusal required: %v", err)
		}
	}
}
func TestEnqueueProjectionUpgradeRefusal(t *testing.T) {
	_, err := DecodeEnqueueParams([]byte(`{"run_contract_version":1,"request":{"Task_ID":"task"},"available_executors":[]}`))
	if err == nil || !strings.Contains(err.Error(), "strict-json-v1") {
		t.Fatalf("projection lost upgrade refusal: %v", err)
	}
}

func TestProjectionStrictRules(t *testing.T) {
	for _, tc := range []struct {
		name   string
		decode func() error
	}{
		{"adhoc", func() error {
			var v struct {
				Allowed bool `json:"allowed"`
			}
			return daemonproto.DecodeClosed([]byte(`{"Allowed":true}`), &v)
		}},
		{"enqueue_contract", func() error {
			_, err := DecodeEnqueueParams([]byte(`{"run_contract_version":1,"request":{"admission_key":"key","task_id":"task","run_admission":{"run_id":"run","dispatched_at":"2026-01-01T00:00:00Z","placement":"pool"},"contract":{"Execution_Timeout":"1s"}},"available_executors":[]}`))
			return err
		}},
		{"enqueue", func() error {
			_, err := DecodeEnqueueParams([]byte(`{"run_contract_version":1,"request":{"Task_ID":"task"},"available_executors":[]}`))
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.decode()
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) || pe.Details["error_kind"] != "strict_json_upgrade_required" || pe.Details["rule"] != "field_case" {
				t.Fatalf("classification: %v", err)
			}
		})
	}
}
