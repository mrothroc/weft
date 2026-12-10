package executor

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFailureReportSuppressionIsInternal(t *testing.T) {
	e := FailedEvent{SuppressFailureReport: true}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Suppress") || strings.Contains(string(raw), "suppress") {
		t.Fatal(string(raw))
	}
	var decoded FailedEvent
	if err := json.Unmarshal([]byte(`{"SuppressFailureReport":true,"suppress_failure_report":true}`), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.SuppressFailureReport {
		t.Fatal("external event requested suppression")
	}
}
