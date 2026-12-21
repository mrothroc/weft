package weftlocal

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/plugins"
	hd "wefthq.dev/weft/sdlc-contract/humandecision"
)

func TestPendingDecisionSummary(t *testing.T) {
	f := newDecisionFixture(t, hd.Scenario{})
	args := decisionArgs{"action": "list", "view": "requests", "state": "pending", "project_id": f.project}
	summary := func(want string) {
		t.Helper()
		args["summary"] = true
		defer delete(args, "summary")
		var result coreplugin.CLIControlEnvelope
		f.call("decisions", args, &result)
		if result.CLI == nil || result.CLI.ExitCode != 0 || result.CLI.Stdout != want || result.CLI.Stderr != "" {
			t.Fatalf("summary %+v, want %q", result.CLI, want)
		}
	}
	const guidance = "For the operator. You must not answer these questions. Ask now or finish work first.\n"
	summary("0 pending decisions, 0 blocking\n" + guidance)
	f.scenario.Question = "Ship\non Friday?"
	a := f.write(f.request())
	f.scenario.Question = "Keep the beta?"
	b := f.write(f.request())
	want := "2 pending decisions, 0 blocking\n" + guidance + fmt.Sprintf("- %q [project %q] %q\n- %q [project %q] %q\n", a.ID, f.project, a.Question, b.ID, f.project, b.Question)
	summary(want)
	args["limit"] = 1
	summary(want)
	delete(args, "limit")

	var page struct {
		Items      []decisionView
		Version    int             `json:"contract_version"`
		Filters    json.RawMessage `json:"applied_filters"`
		Pagination struct{ Count int }
		CLI        json.RawMessage `json:"_weft_cli"`
	}
	f.call("decisions", args, &page)
	if page.CLI != nil || page.Version != 1 || len(page.Items) != 2 || page.Items[0].Question != a.Question ||
		page.Items[1].ID != b.ID || page.Pagination.Count != 2 || !strings.Contains(string(page.Filters), f.project) {
		t.Fatalf("lost structured result: %+v", page)
	}
	for _, invalid := range []decisionArgs{
		{"action": "list", "summary": true, "project_id": f.project},
		{"action": "list", "summary": true, "view": "requests", "state": "all", "project_id": f.project},
		{"action": "list", "summary": true, "view": "requests", "all_projects": true},
	} {
		if code := f.code(invalid); code != "INVALID_PARAMS" {
			t.Errorf("%v: got %q", invalid, code)
		}
	}
}

func TestSummaryWorkspace(t *testing.T) {
	scope := newReadScopeFixture(t)
	f := decisionFixture{p: scope.plugin, t: t, scenario: hd.Scenario{Question: "Proceed?", Options: []hd.Option{{Key: "yes", Label: "Yes"}}}}
	var ids []string
	for _, p := range scope.projects {
		f.project = p
		ids = append(ids, f.write(f.request()).ID)
	}
	a := decisionArgs{"action": "list", "summary": true, "state": "pending", "view": "requests", "limit": 1}
	for _, ws := range []string{"", "empty"} {
		t.Setenv("WEFT_WORKSPACE", ws)
		if f.code(a) == "OK" {
			t.Fatal("accepted missing scope")
		}
	}
	t.Setenv("WEFT_WORKSPACE", "union")
	var v coreplugin.CLIControlEnvelope
	f.call("decisions", a, &v)
	if v.CLI == nil || !strings.HasPrefix(v.CLI.Stdout, "2 pending decisions, 0 blocking\n") {
		t.Fatal(v.CLI)
	}
	for i, id := range ids {
		if strings.Contains(v.CLI.Stdout, id) != (i < 2) {
			t.Fatal(v.CLI.Stdout)
		}
	}
	if runtime.GOOS != "windows" {
		checkStopSessions(t, v.CLI.Stdout)
	}
	a["offset"] = 1
	if f.code(a) != "INVALID_PARAMS" {
		t.Fatal("partial summary")
	}
}

func TestStopBlockingFirst(t *testing.T) {
	f, _, _ := parkedDecision(t)
	for range 2 {
		f.write(f.request())
	}
	var v coreplugin.CLIControlEnvelope
	f.call("decisions", decisionArgs{"action": "list", "summary": true, "view": "requests", "project_id": f.project, "limit": 1}, &v)
	lines := strings.Split(v.CLI.Stdout, "\n")
	if lines[0] != "3 pending decisions, 1 blocking" || len(lines) != 6 || !strings.Contains(lines[2], `[blocking · project "`+f.project+`" · run "run-one"] "Continue?"`) || strings.Contains(strings.ToLower(v.CLI.Stdout), "escalation") {
		t.Fatal(v.CLI.Stdout)
	}
}

func checkStopSessions(t *testing.T, summary string) {
	t.Helper()
	home := t.TempDir()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	script, err := plugins.BuiltinFS.ReadFile("weft-sdlc/hooks/weft-stop.sh")
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(home, "weft")
	if err := os.WriteFile(cli, []byte(`#!/bin/sh
case "$1" in
workspace) echo '{"workspace":"union"}';;
decisions) printf %s "$SUMMARY";;
*) exit 1;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{"a", "b"} {
		for _, want := range []string{summary, ""} {
			cmd := exec.Command("/bin/sh", "-c", string(script), "stop", py, cli)
			cmd.Env = []string{"HOME=" + home, "SUMMARY=" + summary}
			input, _ := json.Marshal(map[string]any{"session_id": session, "stop_hook_active": false, "cwd": home, "hook_event_name": "Stop"})
			cmd.Stdin = strings.NewReader(string(input))
			got, err := cmd.CombinedOutput()
			code := 0
			if want != "" {
				code = 2
			}
			if cmd.ProcessState.ExitCode() != code || string(got) != want {
				t.Fatalf("session %q: %v %q", session, err, got)
			}
		}
	}
}
