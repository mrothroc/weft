package runtime

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestEscalationCommandsAliasToDecisions(t *testing.T) {
	f := e2eutil.NewCLIFixture(t, e2eutil.HeadBinary(t, "decision aliases"))
	project := f.Project(t)
	task := f.Task(t, project, "needs input")
	inbox, err := escalation.NewStore(filepath.Join(f.Root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	row, err := inbox.CreateEscalation(t.Context(), &escalation.Escalation{Question: "Continue?", TaskID: task})
	if closeErr := inbox.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	for _, args := range [][]string{{"tasks", "list_escalations", "--task-id", task}, {"tasks", "list_escalations", "--task-id", task, "--output-format", "json"}, {"worker", "escalations"}, {"tasks", "resolve_escalation", "--escalation-id", row.ID, "--answer", "text only"}} {
		r := f.Run(t, args...)
		if !json.Valid([]byte(r.Out)) || !strings.Contains(r.Out, row.ID) || strings.Count(r.Err, "weft decisions") != 1 {
			t.Fatalf("%v: stdout=%s stderr=%s", args, r.Out, r.Err)
		}
	}
	page := f.Object(t, "decisions", "list", "--view", "requests", "--subject-kind", "run", "--project-id", project, "--state", "answered", "--output-format", "json")
	items, ok := page["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatal(page)
	}
	item, _ := items[0].(map[string]any)
	answer, _ := item["answer"].(map[string]any)
	if item["escalation_id"] != row.ID || answer["option"] != "record" || answer["actor"] != "operator" || answer["note"] != "text only" {
		t.Fatal(item)
	}
}
