package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/escalation"
)

// TestDaemonEscalationInfo_TitleJSON is the wire guard for the
// provider/SDLC-vocabulary neutralization that renamed the escalation display
// field TaskTitle -> Title and its tag task_title -> title. The MCP escalations
// response must carry the neutral tag; the SDLC task-field tag must not appear.
func TestDaemonEscalationInfo_TitleJSON(t *testing.T) {
	data, err := json.Marshal(escalation.PendingRecord{TaskID: "t-1", Title: "Implement widget"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	raw := string(data)
	if !strings.Contains(raw, `"title":"Implement widget"`) {
		t.Errorf("expected neutral title tag in %s", raw)
	}
	if strings.Contains(raw, "task_title") {
		t.Errorf("SDLC task-field tag task_title must not appear in %s", raw)
	}

	var decoded escalation.PendingRecord
	if err := json.Unmarshal([]byte(`{"task_id":"t-2","title":"Fix bug"}`), &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.Title != "Fix bug" {
		t.Errorf("Title = %q, want Fix bug", decoded.Title)
	}
}
