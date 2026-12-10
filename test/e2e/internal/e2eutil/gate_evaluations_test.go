package e2eutil

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func gateReadPage(offset int, more bool) []byte {
	return []byte(fmt.Sprintf(`{"action":"list_gate_evaluations","success":true,"task_id":"task","status":"ok","count":1,"total_count":2,"pagination":{"limit":1,"offset":%d,"returned":1,"has_more":%t},"gate_evaluations":[{"progress_id":"p%d","logged_at":"2026-10-01T00:00:00.000000000Z","gate_name":"check","engine":"codex","model":"model-a","outcome":"unavailable","unavailability_class":"unresolved","attempt":%d}]}`, offset, more, offset, offset+1))
}

func TestReadGateEvaluations(t *testing.T) {
	calls := 0
	records, err := ReadGateEvaluations("task", func(offset int) ([]byte, error) { calls++; return gateReadPage(offset, offset == 0), nil })
	if err != nil || calls != 2 || len(records) != 2 {
		t.Fatalf("history=%+v calls=%d error=%v", records, calls, err)
	}
	if records[0].ProgressID != "p0" || records[1].ProgressID != "p1" || records[1].Attempt != 2 || records[0].Engine != "codex" || records[0].Model != "model-a" || records[0].UnavailabilityClass != "unresolved" {
		t.Fatalf("records lost content/order: %+v", records)
	}
	records, err = ReadGateEvaluations("task", func(int) ([]byte, error) {
		return []byte(`{"action":"list_gate_evaluations","success":true,"task_id":"task","status":"empty","count":0,"total_count":0,"pagination":{"limit":200,"offset":0,"returned":0,"has_more":false},"gate_evaluations":[]}`), nil
	})
	if err != nil || records == nil || len(records) != 0 {
		t.Fatalf("empty: %+v %v", records, err)
	}
}

func TestReadGateEvaluationsRejectsInvalidPages(t *testing.T) {
	for _, kind := range []string{"unavailable", "error", "malformed", "missing_receipt", "wrong_task", "no_progress", "stuck_offset", "transport"} {
		t.Run(kind, func(t *testing.T) {
			calls := 0
			_, err := ReadGateEvaluations("task", func(offset int) ([]byte, error) {
				calls++
				if calls > 3 {
					t.Fatal("pagination failed to terminate")
				}
				if kind == "transport" {
					return nil, errors.New("transport failed")
				}
				var page map[string]any
				if err := json.Unmarshal(gateReadPage(offset, offset == 0), &page); err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "unavailable":
					page["status"] = "recording_unavailable"
					page["reason"] = "audit_progress_not_configured"
				case "error":
					page["success"] = false
				case "malformed":
					return []byte("not JSON"), nil
				case "missing_receipt":
					page["gate_evaluations"].([]any)[0].(map[string]any)["logged_at"] = ""
				case "wrong_task":
					page["task_id"] = "another"
				case "no_progress":
					page["count"] = 0
					page["gate_evaluations"] = []any{}
					page["pagination"].(map[string]any)["returned"] = 0
				case "stuck_offset":
					page["pagination"].(map[string]any)["offset"] = 0
				}
				return json.Marshal(page)
			})
			if err == nil {
				t.Fatal("invalid audit page accepted")
			}
		})
	}
}
