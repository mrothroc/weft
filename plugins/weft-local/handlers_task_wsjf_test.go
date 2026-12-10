package weftlocal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/mcp"
)

func TestTaskWSJFWireReadSortAndRefuse(t *testing.T) {
	p := testPlugin(t)
	project := liveID(t, liveCall(t, p, "projects", map[string]any{"action": "create", "name": "Planning"}))
	create := func(title string, factors bool) map[string]any {
		args := map[string]any{"action": "create", "project_id": project, "name": title}
		if factors {
			args["agent_id"], args["wsjf_user_value"], args["wsjf_time_criticality"], args["wsjf_risk_reduction"], args["wsjf_job_size"] = "planner", 2, 3, 4, 8
		}
		return args
	}
	low := liveID(t, liveCall(t, p, "tasks", create("First", true)))
	highArgs := create("Highest", true)
	highArgs["wsjf_user_value"], highArgs["wsjf_job_size"] = 9, 4
	high := liveID(t, liveCall(t, p, "tasks", highArgs))
	unscored := liveID(t, liveCall(t, p, "tasks", create("Latest", false)))
	read := func(id string) []byte {
		return liveCall(t, p, "tasks", map[string]any{"action": "get", "task_id": id})
	}
	before := read(low)
	if !bytes.Contains(before, []byte(`"wsjf":"1.13"`)) || !bytes.Contains(before, []byte(`"wsjf_scored_by":"planner"`)) {
		t.Fatalf("score or scorer missing: %s", before)
	}
	if raw := read(unscored); bytes.Contains(raw, []byte(`"wsjf`)) {
		t.Fatalf("unscored get contains a score: %s", raw)
	}
	for _, name := range []string{"wsjf_user_value", "wsjf_time_criticality", "wsjf_risk_reduction", "wsjf_job_size"} {
		for _, invalid := range []any{-1, 0, 11, 2.5, json.Number("1.00000000000000001"), "2", false, nil} {
			for _, action := range []string{"create", "update", "nested"} {
				args := create("Rejected", true)
				if action == "create" {
					args[name] = invalid
				} else {
					args = map[string]any{"action": "update", "task_id": low, "agent_id": "planner"}
					if action == "nested" {
						args["update_fields"] = map[string]any{name: invalid}
					} else {
						args[name] = invalid
					}
				}
				_, err := p.HandleRequest(context.Background(), "tasks", mustMarshal(t, args))
				var protocol *ProtocolError
				if !errors.As(err, &protocol) || protocol.Code != "INVALID_PARAMS" || !strings.Contains(protocol.Message, name) {
					t.Errorf("%s %s=%#v: %v", action, name, invalid, err)
				}
			}
		}
	}
	if after := read(low); !bytes.Equal(after, before) {
		t.Fatalf("refusal changed task: %s → %s", before, after)
	}
	for offset, id := range []string{high, low, unscored} {
		raw := liveCall(t, p, "tasks", map[string]any{"action": "list", "project_id": project, "order_by": "wsjf", "limit": 1, "offset": offset})
		var page struct {
			Items []struct {
				ID    string `json:"id"`
				Score string `json:"wsjf"`
				State string `json:"wsjf_status"`
			} `json:"items"`
			Pagination mcp.PaginationInfo `json:"pagination"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		wantScore := []string{"4.00", "1.13", ""}[offset]
		wantState := []string{"scored", "scored", "unscored"}[offset]
		if len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].State != wantState || page.Items[0].Score != wantScore || page.Pagination.HasMore != (offset < 2) {
			t.Fatalf("page %d: %s", offset, raw)
		}
	}
}

func TestTaskWSJFProxyCLI(t *testing.T) {
	p := testPlugin(t)
	project := liveID(t, liveCall(t, p, "projects", map[string]any{"action": "create", "name": "Planning"}))
	schema := taskRenameSchema(t)
	cli := func(args ...string) (string, string, error) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
		root.SetOut(&stdout)
		root.SetErr(&stderr)
		if err := pluginproxy.Register(root, []app.ActiveBundleTool{{Name: "tasks", OwnerPlugin: "weft-local", Component: "tools", Schema: mcp.FlattenPluginSchema(schema), ActionSchemas: mcp.ActionSchemasByName(schema), Transport: renameTransport{p: p, t: t}}}); err != nil {
			t.Fatal(err)
		}
		root.SetArgs(append([]string{"tasks"}, args...))
		err := root.ExecuteContext(context.Background())
		return stdout.String(), stderr.String(), err
	}
	stdout, stderr, err := cli("create", "--project-id", project, "--name", "Ranked", "--agent-id", "planner", "--wsjf-user-value", "4", "--wsjf-time-criticality", "4", "--wsjf-risk-reduction", "4", "--wsjf-job-size", "3")
	if err != nil || !strings.Contains(stdout, `"wsjf":"4.00"`) {
		t.Fatalf("create: stdout=%s stderr=%s err=%v", stdout, stderr, err)
	}
	task := liveID(t, []byte(stdout))
	for _, flags := range [][]string{
		{"--wsjf-user-value", "1.5"},
		{"--wsjf-user-value", "11"},
		{"--update-fields", `{"wsjf_user_value":1.00000000000000001}`},
	} {
		stdout, stderr, err := cli(append([]string{"update", "--task-id", task, "--agent-id", "planner"}, flags...)...)
		if err == nil || stdout != "" || !strings.Contains(stderr, "INVALID_PARAMS") {
			t.Errorf("%v: stdout=%s stderr=%s err=%v", flags, stdout, stderr, err)
		}
	}
	stdout, stderr, err = cli("list", "--project-id", project, "--order-by", "wsjf")
	if err != nil || !strings.Contains(stdout, "4.00") {
		t.Fatalf("list: stdout=%s stderr=%s err=%v", stdout, stderr, err)
	}
	stdout, stderr, err = cli("update", "--task-id", task, "--wsjf-job-size", "8", "--agent-id", "reviewer")
	if err != nil || !strings.Contains(stdout, `"wsjf":"1.50"`) {
		t.Fatalf("update: stdout=%s stderr=%s err=%v", stdout, stderr, err)
	}
	stdout, stderr, err = cli("get", "--task-id", task)
	if err != nil || !strings.Contains(stdout, `"wsjf_scored_by":"reviewer"`) {
		t.Fatalf("get: stdout=%s stderr=%s err=%v", stdout, stderr, err)
	}
}
