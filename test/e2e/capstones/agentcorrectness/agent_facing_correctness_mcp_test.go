package agentcorrectness

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

type acToolResult struct {
	bad   bool
	value any
}

func (m *acMCP) agentCall(t *testing.T, tool string, args map[string]any) acToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(m.fixture.ctx, 15*time.Second)
	defer cancel()
	raw, err := m.request(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
	if err != nil {
		m.process.finish(t)
		t.Fatalf("tools/call %s %v: %v stderr=%s", tool, args, err, m.process.stderr.String())
	}
	var r struct {
		IsError bool                          `json:"isError"`
		Meta    map[string]json.RawMessage    `json:"_meta"`
		Content []struct{ Type, Text string } `json:"content"`
	}
	acDecode(t, raw, &r)
	kind := "success"
	if r.IsError {
		kind = "error"
		m.failures++
	} else {
		m.successes++
	}
	// Validate raw result metadata before any content decoder; errors cannot bypass it.
	var identity map[string]any
	if data := r.Meta["serving_plugin"]; len(data) == 0 || string(data) == "null" {
		t.Errorf("AC2 missing serving plugin identity in result _meta: %s", kind)
	} else {
		acDecode(t, data, &identity)
		for key, want := range map[string]string{"id": "weft-local", "origin": "bundled", "version": m.fixture.version} {
			if identity[key] != want {
				t.Errorf("AC2 serving plugin identity mismatch: %s: got=%v want=%s", key, identity[key], want)
			}
		}
		if len(identity) != 3 {
			t.Errorf("AC2 serving plugin identity keys: %v", identity)
		}
	}
	payloads, freshness := 0, 0
	var value any
	for _, b := range r.Content {
		if b.Type != "text" {
			t.Fatalf("unexpected content type %q", b.Type)
		}
		var v any
		if err := json.Unmarshal([]byte(b.Text), &v); err != nil {
			// CLIControl preserves the declared empty-catalog guidance as a second text block.
			if tool == "projects" && args["action"] == "list" && !r.IsError && b.Text == "Next step: weft projects create --name <name>\n" {
				continue
			}
			t.Fatalf("unexpected non-JSON content: %q: %v", b.Text, err)
		}
		if object, ok := v.(map[string]any); ok {
			if fresh, ok := object["daemon_freshness"].(map[string]any); ok {
				freshness++
				if len(object) != 1 || fresh["freshness"] != "disabled" {
					t.Fatalf("freshness-only block: %v", object)
				}
				continue
			}
		}
		payloads++
		value = v
	}
	if payloads != 1 || freshness != 1 {
		t.Fatalf("ambiguous content: payloads=%d freshness=%d raw=%s", payloads, freshness, raw)
	}
	return acToolResult{r.IsError, value}
}
func acObject(t *testing.T, r acToolResult) map[string]any {
	t.Helper()
	v, ok := r.value.(map[string]any)
	if !ok {
		t.Fatalf("expected object, got %T %v", r.value, r.value)
	}
	return v
}
func (m *acMCP) success(t *testing.T, tool string, args map[string]any) map[string]any {
	t.Helper()
	r := m.agentCall(t, tool, args)
	if r.bad {
		t.Fatalf("unexpected refusal %s %v: %v", tool, args, r.value)
	}
	return acObject(t, r)
}
func (m *acMCP) refusal(t *testing.T, label, tool string, args map[string]any, code, message string) {
	t.Helper()
	r := m.agentCall(t, tool, args)
	o := acObject(t, r)
	if !r.bad || o["code"] != code || o["message"] != message {
		t.Errorf("%s: isError=%t payload=%v want code=%s message=%q", label, r.bad, o, code, message)
	}
}
func acField(t *testing.T, o map[string]any, key string) string {
	t.Helper()
	v, ok := o[key].(string)
	if !ok || v == "" {
		t.Fatalf("missing string %s: %v", key, o)
	}
	return v
}
func acState(t *testing.T, o map[string]any, status string) {
	t.Helper()
	if o["status"] != status {
		t.Errorf("lifecycle status=%v want=%s", o["status"], status)
	}
}
func (m *acMCP) get(t *testing.T, id string) map[string]any {
	t.Helper()
	return m.success(t, "tasks", map[string]any{"action": "get", "task_id": id})
}
func (m *acMCP) history(t *testing.T, id string) []any {
	t.Helper()
	o := m.success(t, "tasks", map[string]any{"action": "list_status_history", "task_id": id, "limit": 50, "offset": 0})
	rows, ok := o["history"].([]any)
	page, okPage := o["pagination"].(map[string]any)
	if !ok || !okPage || o["success"] != true || o["task_id"] != id || o["count"] != float64(len(rows)) || page["has_more"] != false || page["returned"] != float64(len(rows)) {
		t.Fatalf("history shape: %v", o)
	}
	return rows
}
func (m *acMCP) workLog(t *testing.T, id, agent, summary string) {
	t.Helper()
	r := m.agentCall(t, "tasks", map[string]any{"action": "list_work_logs", "task_id": id, "agent_name": agent, "limit": 50, "offset": 0})
	rows, ok := r.value.([]any)
	if r.bad || !ok {
		t.Fatalf("public work logs shape: %v", r)
	}
	for _, raw := range rows {
		row, ok := raw.(map[string]any)
		if ok && row["task_id"] == id && row["agent_name"] == agent && row["event_type"] == "progress" && row["summary"] == summary {
			return
		}
	}
	t.Errorf("AC4 in_progress progress evidence missing: %s", summary)
}
func acAuthorship(t *testing.T, o map[string]any, origin string) {
	t.Helper()
	a, ok := o["authorship"].(map[string]any)
	if !ok {
		t.Errorf("AC4 claim missing top-level authorship.outcome: %s", origin)
		return
	}
	if a["outcome"] != "NOT_APPLICABLE" {
		t.Errorf("AC4 claim authorship outcome: %s: %v", origin, a)
	}
	if reason, ok := a["reason"].(string); !ok || strings.TrimSpace(reason) == "" {
		t.Errorf("AC4 claim authorship reason missing: %s", origin)
	}
}
func (m *acMCP) discovery(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(m.fixture.ctx, 15*time.Second)
	defer cancel()
	var catalog struct {
		Tools []struct {
			Name, Description string
			InputSchema       map[string]any `json:"inputSchema"`
		}
	}
	acDecode(t, m.host(t, ctx, "tools/list", map[string]any{}), &catalog)
	count := 0
	for _, tool := range catalog.Tools {
		if tool.Name != "tasks" {
			continue
		}
		count++
		_, section, found := strings.Cut(tool.Description, "Required inputs by action (schema; use exposed action enum):\n")
		signatures := strings.Split(section, "; ")
		for action, want := range map[string]string{"claim": "claim(agent_id:string,task_id:string)", "complete": "complete(agent_id:string,summary:string,task_id:string)", "log_progress": "log_progress(agent_id:string,percentage:number,task_id:string)"} {
			has := false
			for _, signature := range signatures {
				has = has || signature == want
			}
			if !found || !has {
				t.Errorf("AC1 discovery missing required action signature: %s (want %s)", action, want)
			}
		}
		required, ok := tool.InputSchema["required"].([]any)
		if !ok || !reflect.DeepEqual(required, []any{"action"}) {
			t.Errorf("action requirements leaked into root schema: %v", required)
		}
	}
	if count != 1 {
		t.Fatalf("tasks discovery count=%d", count)
	}
}

func acAgentWorkflow(t *testing.T, f acFixture) {
	m := acStartMCP(t, f)
	t.Run("discovery", func(t *testing.T) { m.discovery(t) })
	p := acField(t, m.success(t, "projects", map[string]any{"action": "create", "name": "Agent correctness fixture"}), "id")
	m.capturePlugin(t)
	task := func(title string, design bool) string {
		t.Helper()
		o := m.success(t, "tasks", map[string]any{"action": "create", "project_id": p, "name": title, "needs_design": design})
		status := "todo"
		if design {
			status = "needs_design"
		}
		acState(t, o, status)
		return acField(t, o, "id")
	}
	agent := "capstone-agent"
	b := task("Unfinished blocker", false)
	id := task("Dependent implementation", false)
	edge := m.success(t, "tasks", map[string]any{"action": "add_dep", "task_id": id, "depends_on_task_id": b})
	if edge["task_id"] != id || edge["depends_on_task_id"] != b {
		t.Fatalf("dependency receipt: %v", edge)
	}
	deps := m.agentCall(t, "tasks", map[string]any{"action": "list_deps", "task_id": id, "direction": "blocked_by"})
	rows, ok := deps.value.([]any)
	if deps.bad || !ok || len(rows) != 1 || !reflect.DeepEqual(rows[0], edge) {
		t.Fatalf("dependency readback: %v", deps)
	}
	claim := func(t *testing.T, x, origin string) {
		t.Helper()
		o := m.success(t, "tasks", map[string]any{"action": "claim", "task_id": x, "agent_id": agent})
		acState(t, o, "claimed")
		if o["claimed_by"] != agent {
			t.Fatalf("claim owner: %v", o)
		}
		acAuthorship(t, o, origin)
	}
	t.Run("claim_todo", func(t *testing.T) { claim(t, id, "todo") })
	before := m.get(t, id)
	history := m.history(t, id)
	startArgs := map[string]any{"action": "update", "task_id": id, "status": "in_progress", "agent_id": agent, "reason": "capstone start attempt"}
	t.Run("start_blocked", func(t *testing.T) {
		message := fmt.Sprintf("task invalid: task %s cannot enter in_progress; unfinished blocking task ids: %s. Complete the blocking tasks or remove dependencies that are no longer required, then retry implementation entry: invalid", id, b)
		m.refusal(t, "AC3 start admitted with unfinished blocker or refusal missing blocking task id", "tasks", startArgs, "INVALID_PARAMS", message)
		if !reflect.DeepEqual(m.get(t, id), before) || !reflect.DeepEqual(m.history(t, id), history) {
			t.Error("AC3 refused start mutated task or history")
		}
	})
	m.success(t, "tasks", map[string]any{"action": "log_progress", "task_id": id, "agent_id": agent, "percentage": 10, "notes": "blocked planning heartbeat"})
	acState(t, m.get(t, id), "claimed")
	claim(t, b, "blocker")
	acState(t, m.success(t, "tasks", map[string]any{"action": "update", "task_id": b, "status": "in_progress", "agent_id": agent, "reason": "Start prerequisite work"}), "in_progress")
	m.success(t, "tasks", map[string]any{"action": "complete", "task_id": b, "agent_id": agent, "summary": "Prerequisite complete"})
	acState(t, m.get(t, b), "completed")
	t.Run("start_after_blocker", func(t *testing.T) {
		r := m.agentCall(t, "tasks", startArgs)
		if r.bad {
			t.Errorf("AC3 start refused after blocker completed: %v", r.value)
		} else {
			acState(t, acObject(t, r), "in_progress")
		}
		acState(t, m.get(t, id), "in_progress")
	})
	t.Run("in_progress_progress", func(t *testing.T) {
		m.success(t, "tasks", map[string]any{"action": "log_progress", "task_id": id, "agent_id": agent, "percentage": 50, "notes": "implementation progress proof"})
		acState(t, m.get(t, id), "in_progress")
		m.workLog(t, id, agent, "50% complete: implementation progress proof")
	})
	complete := map[string]any{"action": "complete", "task_id": id, "agent_id": agent}
	t.Run("missing_summary", func(t *testing.T) {
		m.refusal(t, "AC5 missing-summary completion was admitted", "tasks", complete, "INVALID_PARAMS", "missing required field: summary")
		acState(t, m.get(t, id), "in_progress")
	})
	complete["summary"] = "Agent workflow complete"
	t.Run("complete", func(t *testing.T) {
		o := m.success(t, "tasks", complete)
		acState(t, o, "completed")
		o = m.get(t, id)
		if o["claimed_by"] != "" || o["claimed_at"] != nil || o["completed_at"] == nil {
			t.Errorf("completion lifecycle: %v", o)
		}
		n := 0
		for _, raw := range m.history(t, id) {
			row := raw.(map[string]any)
			if row["new_status"] == "completed" {
				n++
				if row["changed_by"] != agent || row["change_reason"] != "Agent workflow complete" {
					t.Errorf("completion evidence: %v", row)
				}
			}
		}
		if n != 1 {
			t.Errorf("completion history count=%d", n)
		}
	})
	finishedHistory := m.history(t, id)
	finishedTask := m.get(t, id)
	t.Run("already_completed", func(t *testing.T) {
		complete["summary"] = "Retry must preserve the original completion"
		acState(t, m.success(t, "tasks", complete), "completed")
		after := m.get(t, id)
		for _, field := range []string{"status", "completed_at", "claimed_by", "claimed_at", "assigned_agent", "updated_at"} {
			beforeValue, beforeOK := finishedTask[field]
			afterValue, afterOK := after[field]
			if !beforeOK || !afterOK {
				t.Errorf("task read-back missing %s before or after idempotent retry", field)
			} else if !reflect.DeepEqual(beforeValue, afterValue) {
				t.Errorf("idempotent retry changed %s: %v -> %v", field, beforeValue, afterValue)
			}
		}
		if !reflect.DeepEqual(m.history(t, id), finishedHistory) {
			t.Error("repeated completion appended history")
		}
	})
	u := task("Unclaimed completion error", false)
	t.Run("todo_complete", func(t *testing.T) {
		m.refusal(t, "AC5 todo completion refusal missing tasks claim", "tasks", map[string]any{"action": "complete", "task_id": u, "agent_id": agent, "summary": "must refuse"}, "INVALID_PARAMS", fmt.Sprintf(`cannot complete task %s in status "todo": process "software-engineering": invalid_completion_source (target "", candidates []): invalid argument; claim it first, then complete requires one of ["claimed" "in_progress"]; read back with tasks get before retrying`, u))
		acState(t, m.get(t, u), "todo")
	})
	d := task("Design-stage heartbeat", true)
	t.Run("claim_design_origin", func(t *testing.T) { claim(t, d, "design_origin") })
	m.refusal(t, "design absent", "designs", map[string]any{"action": "get_by_task", "task_id": d}, "NOT_FOUND", "design not found")
	designBefore := m.get(t, d)
	designHistory := m.history(t, d)
	entered := false
	for _, raw := range designHistory {
		row := raw.(map[string]any)
		entered = entered || row["new_status"] == "needs_design"
	}
	if !entered {
		t.Fatal("design origin not observed on public history")
	}
	for _, pct := range []int{10, 100} {
		t.Run(fmt.Sprintf("design_progress_%d", pct), func(t *testing.T) {
			notes := fmt.Sprintf("design heartbeat %d", pct)
			o := m.success(t, "tasks", map[string]any{"action": "log_progress", "task_id": d, "agent_id": agent, "percentage": pct, "notes": notes})
			if o["status"] != "claimed" || !reflect.DeepEqual(m.get(t, d), designBefore) || !reflect.DeepEqual(m.history(t, d), designHistory) {
				t.Error("AC4 design-origin progress advanced lifecycle")
			}
			g, ok := o["pattern_guidance"].(map[string]any)
			if !ok {
				t.Fatal("progress guidance absent")
			}
			actions, ok := g["required_actions"].([]any)
			if !ok || len(actions) != 1 {
				t.Fatalf("progress actions: %v", g)
			}
			command := actions[0].(map[string]any)["command"]
			want := ""
			if pct < 100 {
				want = fmt.Sprintf("tasks action=log_progress task_id=%s agent_id=%s percentage=<progress>", d, agent)
			}
			if command != want {
				t.Errorf("AC4 progress guidance requires completion: %d: command=%v want=%q", pct, command, want)
			}
			m.workLog(t, d, agent, fmt.Sprintf("%d%% complete: %s", pct, notes))
		})
	}
	m.refusal(t, "claim agent required", "tasks", map[string]any{"action": "claim", "task_id": u}, "INVALID_PARAMS", "missing required field: agent_id")
	m.refusal(t, "progress percentage required", "tasks", map[string]any{"action": "log_progress", "task_id": d, "agent_id": agent}, "INVALID_PARAMS", "missing required field: percentage")
	if m.successes == 0 || m.failures == 0 {
		t.Fatalf("identity coverage vacuous: success=%d error=%d", m.successes, m.failures)
	}
	m.process.finish(t)
}
