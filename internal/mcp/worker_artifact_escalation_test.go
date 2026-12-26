package mcp_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

func TestWorkerArtifactEscalationList(t *testing.T) {
	item := daemonproto.DispatchPendingEscalation{ID: "decision", TaskID: "task", Revision: "r1", Question: "Proceed?", CreatedAt: time.Now().UTC(), Options: []string{"Yes", "No"}, Metadata: map[string]string{"review_session_id": "review-42"}}
	p, err := receiptprovider.OpenSettlement(filepath.Join(t.TempDir(), "documents.json"), item)
	if err != nil {
		t.Fatal(err)
	}
	deps := mcp.DaemonToolDeps{EscalationProvider: mcp.NewProtocolEscalationProvider(p.Invoke, "/project")}
	raw := daemonResultText(t, callDaemonTool(t, mcp.NewWorkerToolWithDeps(nil, deps, nil), map[string]any{"action": "escalations"}))
	var report escalation.PendingReport
	if err = json.Unmarshal([]byte(raw), &report); err != nil || len(report.Escalations) != 1 {
		t.Fatalf("pending report: %v %s", err, raw)
	}
	row := report.Escalations[0]
	if row.TaskID != item.TaskID || row.Question != item.Question || !slices.Equal(row.Options, item.Options) || row.Metadata["review_session_id"] != "review-42" {
		t.Fatal("incomplete review request")
	}
}
