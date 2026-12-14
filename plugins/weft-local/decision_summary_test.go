package weftlocal

import (
	"encoding/json"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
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
	summary("")
	f.scenario.Question = "Ship\non Friday?"
	a := f.write(f.request())
	f.scenario.Question = "Keep the beta?"
	b := f.write(f.request())
	first := "- " + a.ID + " [project " + f.project + "] Ship on Friday?\n"
	summary("Pending operator decisions (2)\n" + first + "- " + b.ID + " [project " + f.project + "] Keep the beta?\n")
	args["limit"] = 1
	summary("Pending operator decisions (1+)\n" + first)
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
