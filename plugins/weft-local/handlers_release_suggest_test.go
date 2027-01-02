package weftlocal

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/sqlitetest"
)

type suggestFixture struct {
	t       *testing.T
	p       *Plugin
	project string
}

func newSuggestFixture(t *testing.T) suggestFixture {
	p := testPlugin(t)
	return suggestFixture{t, p, liveProjectID(t, p)}
}

func (f suggestFixture) task(name string, value int, release, status string) string {
	f.t.Helper()
	req := model.CreateTask{ProjectID: f.project, Title: name, ReleaseID: release, Status: status}
	if value > 0 {
		req.Score = &model.TaskWSJF{WSJFFactors: model.WSJFFactors{UserValue: value, TimeCriticality: 1, RiskReduction: 1, JobSize: 1}, ScoredAt: time.Now(), ScoredBy: "planner"}
	}
	task, err := f.p.store.CreateTask(f.t.Context(), req)
	if err != nil {
		f.t.Fatal(err)
	}
	return task.ID
}

func (f suggestFixture) release(status string) string {
	r, err := f.p.store.CreateRelease(f.t.Context(), model.CreateRelease{ProjectID: f.project, Name: status, Status: status})
	if err != nil {
		f.t.Fatal(err)
	}
	return r.ID
}

func (f suggestFixture) edge(id, dep string) {
	f.t.Helper()
	if _, err := f.p.store.CreateTaskDependency(f.t.Context(), model.CreateTaskDependency{TaskID: id, DependsOnTaskID: dep}); err != nil {
		f.t.Fatal(err)
	}
}

type observedSuggestion struct {
	Suggested, Blocked, Unscored []map[string]any
	Cap                          int
}

func (f suggestFixture) get(limit int) observedSuggestion {
	f.t.Helper()
	args := map[string]any{"action": "suggest", "project_id": f.project}
	if limit > 0 {
		args["max_tasks"] = limit
	}
	raw := liveCall(f.t, f.p, "releases", args)
	var got observedSuggestion
	if err := json.Unmarshal(raw, &got); err != nil || got.Suggested == nil || got.Blocked == nil || got.Unscored == nil {
		f.t.Fatalf("invalid result %s: %v", raw, err)
	}
	return got
}

func (o observedSuggestion) check(t *testing.T, ids ...string) {
	t.Helper()
	var actual []string
	for _, r := range o.Suggested {
		actual = append(actual, fmt.Sprint(r["task_id"]))
	}
	if !slices.Equal(ids, actual) {
		t.Fatalf("want %v, got %+v", ids, o)
	}
}

func (o observedSuggestion) reasons(t *testing.T, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	for _, r := range o.Blocked {
		got[fmt.Sprint(r["task_id"])] = fmt.Sprint(r["reason"])
	}
	if len(o.Blocked) != len(want) || !reflect.DeepEqual(got, want) {
		t.Fatalf("blocked %v want %v", o.Blocked, want)
	}
}

func TestReleaseSuggestRanksByWSJF(t *testing.T) {
	f := newSuggestFixture(t)
	r := f.release("planned")
	high := f.task("high", 10, r, "needs_design")
	a := f.task("a", 1, "", "")
	b := f.task("b", 1, "", "")
	o := f.get(0)
	o.check(t, high, min(a, b), max(a, b))
	if !reflect.DeepEqual(o.Suggested[0], map[string]any{"name": "high", "task_id": high, "release_id": r, "wsjf": "12.00"}) || o.Suggested[1]["release_id"] != "" {
		t.Fatal(o)
	}
}

func TestReleaseSuggestPlacesPrerequisitesFirst(t *testing.T) {
	f := newSuggestFixture(t)
	a := f.task("a", 10, "", "")
	b := f.task("b", 4, "", "")
	c := f.task("c", 3, "", "")
	d := f.task("d", 1, "", "")
	e := f.task("e", 9, "", "")
	f.edge(a, c)
	f.edge(a, b)
	f.edge(b, d)
	f.edge(c, d)
	f.edge(e, d)
	o := f.get(5)
	o.check(t, d, b, c, a, e)
	for _, row := range o.Suggested[:3] {
		if row["pulled_in_for"] != a {
			t.Fatal(o)
		}
	}
}

func TestReleaseSuggestReportsBlockedByNonCandidate(t *testing.T) {
	f := newSuggestFixture(t)
	x := f.task("x", 3, f.release("in_progress"), "")
	a, b := f.task("a", 1, "", ""), f.task("b", 2, "", "")
	f.edge(a, x)
	f.edge(b, a)
	o := f.get(0)
	o.check(t)
	o.reasons(t, map[string]string{a: "non_candidate_prerequisite", b: "blocked_prerequisite"})
}

func TestReleaseSuggestCompletedExternalPrerequisite(t *testing.T) {
	f := newSuggestFixture(t)
	other, err := f.p.store.CreateProject(t.Context(), model.CreateProject{Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	external := suggestFixture{t, f.p, other.ID}
	x := external.task("external", 10, "", "")
	a := f.task("a", 1, "", "")
	f.edge(a, x)
	o := f.get(0)
	o.check(t)
	o.reasons(t, map[string]string{a: "non_candidate_prerequisite"})
	if !reflect.DeepEqual(o.Blocked[0]["blocked_by"], []any{x}) {
		t.Fatal(o)
	}
	sqlitetest.ForceTaskStatus(t, f.p.store.(*sqlite.SQLiteStore), x, "completed", "")
	f.get(0).check(t, a)
}

func TestReleaseSuggestRefusesIncompleteGraph(t *testing.T) {
	f := newSuggestFixture(t)
	f.task("a", 1, "", "")
	store := &planEdgeFailureStore{Store: f.p.store}
	f.p.store = store
	f.refusal(map[string]any{"action": "suggest", "project_id": f.project}, "INTERNAL")
	if store.dependencyReads != 1 {
		t.Fatal("expected a failed edge read")
	}
}

func TestReleaseSuggestStopsAtSizeCap(t *testing.T) {
	f := newSuggestFixture(t)
	for i := 0; i < plan.ReleaseSizeAdvisoryThreshold+2; i++ {
		f.task(fmt.Sprint(i), 1, "", "")
	}
	for _, limit := range []int{0, 1, plan.ReleaseSizeAdvisoryThreshold + 1} {
		o := f.get(limit)
		if limit == 0 {
			limit = plan.ReleaseSizeAdvisoryThreshold - 1
		}
		if o.Cap != limit || len(o.Suggested) != limit {
			t.Fatal(o)
		}
	}
}

func TestReleaseSuggestDefersClusterThatExceedsCap(t *testing.T) {
	f := newSuggestFixture(t)
	first := f.task("first", 10, "", "")
	a := f.task("a", 9, "", "")
	b := f.task("b", 8, "", "")
	c := f.task("c", 7, "", "")
	d := f.task("d", 1, "", "")
	f.edge(a, b)
	f.edge(b, c)
	o := f.get(3)
	o.check(t, first, d)
	o.reasons(t, map[string]string{a: "cap_exceeded", b: "cap_exceeded", c: "cap_exceeded"})
	f.get(4).check(t, first, c, b, a)
}

func TestReleaseSuggestReportsPrerequisiteCycle(t *testing.T) {
	f := newSuggestFixture(t)
	a := f.task("a", 9, "", "")
	b := f.task("b", 8, "", "")
	c := f.task("c", 7, "", "")
	d := f.task("d", 1, "", "")
	f.edge(a, b)
	f.edge(c, a)
	// Simulate a corrupt historical graph. Ordinary creation refuses the closing edge.
	db := f.p.store.(*sqlite.SQLiteStore).DB()
	if _, err := db.Exec("INSERT INTO task_dependencies(id,task_id,depends_on_task_id,created_at) SELECT 'cycle',depends_on_task_id,task_id,created_at FROM task_dependencies WHERE task_id=?", a); err != nil {
		t.Fatal(err)
	}
	o := f.get(0)
	o.check(t, d)
	o.reasons(t, map[string]string{a: "prerequisite_cycle", b: "prerequisite_cycle", c: "blocked_prerequisite"})
}

func TestReleaseSuggestValidatesInput(t *testing.T) {
	f := newSuggestFixture(t)
	for _, v := range []any{0, -1, nil, 1.5, "3", false} {
		f.refusal(map[string]any{"action": "suggest", "project_id": f.project, "max_tasks": v}, "INVALID_PARAMS")
	}
	f.refusal(map[string]any{"action": "suggest", "project_id": " "}, "INVALID_PARAMS")
	f.refusal(map[string]any{"action": "suggest", "project_id": "missing"}, "NOT_FOUND")
	f.get(0).check(t)
}

func (f suggestFixture) refusal(args map[string]any, code string) {
	f.t.Helper()
	_, err := f.p.HandleRequest(f.t.Context(), "releases", mustMarshal(f.t, args))
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != code {
		f.t.Fatalf("%v: want %s got %v", args, code, err)
	}
}

func TestReleaseSuggestExcludesInProgressAndDeployedReleases(t *testing.T) {
	f := newSuggestFixture(t)
	for _, s := range []string{"in_progress", "deployed", "cancelled", "archived"} {
		f.task(s, 10, f.release(s), "")
	}
	a := f.task("backlog", 1, "", "")
	f.get(0).check(t, a)
}

func TestReleaseSuggestListsUnscoredSeparately(t *testing.T) {
	f := newSuggestFixture(t)
	x, a := f.task("x", 0, "", ""), f.task("a", 1, "", "")
	f.edge(a, x)
	o := f.get(0)
	o.check(t)
	o.reasons(t, map[string]string{a: "unscored_prerequisite"})
	if len(o.Unscored) != 1 || o.Unscored[0]["task_id"] != x || o.Unscored[0]["wsjf"] != nil {
		t.Fatal(o)
	}
}

func TestReleaseSuggestIsReadOnly(t *testing.T) {
	f := newSuggestFixture(t)
	a := f.task("a", 1, "", "")
	var path string
	if err := f.p.store.(*sqlite.SQLiteStore).DB().QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	snapshot := func() [][]byte {
		var files [][]byte
		for _, suffix := range []string{"", "-wal"} {
			b, err := os.ReadFile(path + suffix)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, b)
		}
		return files
	}
	before := snapshot()
	f.get(0).check(t, a)
	f.get(1).check(t, a)
	f.refusal(map[string]any{"action": "suggest", "project_id": "missing"}, "NOT_FOUND")
	if !reflect.DeepEqual(before, snapshot()) {
		t.Fatal("store changed")
	}
	f.task("control", 2, "", "")
	if reflect.DeepEqual(before, snapshot()) {
		t.Fatal("missed write")
	}
}

func TestReleaseSuggestCLIMCPParity(t *testing.T) {
	f := newSuggestFixture(t)
	a, b := f.task("a", 9, "", ""), f.task("b", 1, "", "")
	f.edge(a, b)
	unscored := f.task("unscored", 0, "", "")
	f.edge(f.task("blocked", 10, "", ""), unscored)
	raw, err := os.ReadFile("schemas/releases.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err = json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	tool := app.ActiveBundleTool{
		Name: "releases", OwnerPlugin: "weft-local", Component: "tools",
		Schema: mcp.FlattenPluginSchema(schema), ActionSchemas: mcp.ActionSchemasByName(schema),
		Transport: renameTransport{p: f.p, t: t},
	}
	var out bytes.Buffer
	root := &cobra.Command{Use: "weft", SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(&out)
	if err = pluginproxy.Register(root, []app.ActiveBundleTool{tool}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"0", "-1"} {
		root.SetArgs([]string{"releases", "suggest", "--project-id", f.project, "--max-tasks", bad})
		if err := root.ExecuteContext(t.Context()); err == nil || !bytes.Contains(out.Bytes(), []byte("INVALID_PARAMS")) {
			t.Fatalf("max-tasks=%s: %v %s", bad, err, out.String())
		}
		out.Reset()
	}
	root.SetArgs([]string{"releases", "suggest", "--project-id", f.project, "--max-tasks", "2"})
	if err = root.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	proxy := mcp.NewPluginProxyTool(tool.Name, "", tool.Schema, tool.Transport, tool.Component, 0)
	var req gomcp.CallToolRequest
	req.Params.Name = tool.Name
	req.Params.Arguments = map[string]any{"action": "suggest", "project_id": f.project, "max_tasks": 2}
	res, err := proxy.Handle(t.Context(), req)
	if err != nil || res.IsError {
		t.Fatalf("MCP: %v %v", res, err)
	}
	var cli, remote map[string]any
	if err = json.Unmarshal(out.Bytes(), &cli); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal([]byte(res.Content[0].(gomcp.TextContent).Text), &remote); err != nil {
		t.Fatal(err)
	}
	delete(cli, "_meta")
	if cli["cap"] != float64(2) || !reflect.DeepEqual(cli, remote) {
		t.Fatalf("CLI %v MCP %v", cli, remote)
	}
}
