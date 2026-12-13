package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func environmentJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestEnvironmentProblemsWire(t *testing.T) {
	if MethodEnvironmentProblems != "environment_problems" || CapabilityEnvironmentProblems != "execution:environment-problems-v1" {
		t.Error("wire literal drift")
	}
	p := EnvironmentProblemsParams{Version: 1, Mode: "pending", Root: "/root", ProviderNamespace: "owner", ProjectID: "proj", Limit: 2}
	row := EnvironmentProblemRow{Source: "worker", RunID: "a", Attempt: 1, ExecutionID: "execution", Generation: "2", ProjectID: "proj", TaskID: "task", OccurredAt: "2026-12-01T00:00:00.000000000Z", Kind: "credential", Detail: "refused", Pending: true}
	result := EnvironmentProblemsResult{EnvironmentProblemsParams: p, Items: []EnvironmentProblemRow{row}, Next: p.Cursor(row)}
	if result.Next == "" {
		t.Fatal("empty page cursor")
	}
	pins := p
	pins.After, pins.RunID = result.Next, "a"
	keys := []string{"version", "mode", "root", "provider_namespace", "project_id", "run_id", "limit", "after"}
	assertKeys(t, pins, keys)
	assertKeys(t, EnvironmentProblemsResult{EnvironmentProblemsParams: pins, Items: result.Items, Next: result.Next}, append(keys, "items", "next"))
	assertKeys(t, row, []string{"source", "run_id", "attempt", "execution_id", "generation", "project_id", "task_id", "occurred_at", "kind", "detail", "pending"})
	raw := environmentJSON(t, p)
	if got, err := DecodeEnvironmentProblemsParams([]byte(raw)); err != nil || got != p {
		t.Fatalf("request: %+v %v", got, err)
	}
	for _, bad := range []string{
		raw + "{}",
		strings.Replace(raw, "pending", "wrong", 1),
		strings.Replace(raw, "/root", "relative", 1),
		strings.Replace(raw, `"proj"`, `" "`, 1),
		strings.Replace(raw, "2}", "101}", 1),
		strings.Replace(raw, "2}", "0}", 1),
		strings.Replace(raw, "1,", "2,", 1),
		strings.Replace(raw, "version", "Version", 1),
		strings.Replace(raw, "owner", "", 1),
		raw[:len(raw)-1] + `,"version":1}`,
		raw[:len(raw)-1] + `,"after":null}`,
		raw[:len(raw)-1] + `,"after":""}`,
		raw[:len(raw)-1] + `,"run_id":""}`,
	} {
		if _, err := DecodeEnvironmentProblemsParams([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	check := func(want bool, request EnvironmentProblemsParams, r EnvironmentProblemsResult) {
		t.Helper()
		got, err := DecodeEnvironmentProblemsResult([]byte(environmentJSON(t, r)), request)
		if (err == nil) != want || want && environmentJSON(t, got) != environmentJSON(t, r) {
			t.Fatalf("want accepted=%t got %+v err=%v", want, r, err)
		}
	}
	check(true, p, result)
	// Isolate row and scope checks from the independent continuation check.
	page := result
	page.Next = ""
	body := environmentJSON(t, page)
	for _, pair := range [][2]string{
		{"credential", "unknown"},
		{"worker", "else"},
		{"refused", " "},
		{"000000000Z", "0Z"},
		{`"2"`, `"02"`},
		{`"attempt":1`, `"attempt":0`},
		{`"execution"`, `""`},
		{`"task"`, `""`},
		{`"pending":true`, `"pending":false`},
		{`"pending":true`, `"pending":null`},
		{`,"pending":true`, ""},
		{`"kind"`, `"Kind"`},
		{`"kind"`, `"kind":"other","kind"`},
		{`"kind"`, `"future":1,"kind"`},
		{`"project_id":"proj","task_id"`, `"project_id":"foreign","task_id"`},
	} {
		bad := strings.Replace(body, pair[0], pair[1], 1)
		if _, err := DecodeEnvironmentProblemsResult([]byte(bad), p); err == nil {
			t.Errorf("accepted replacement %q", pair)
		}
	}
	if _, err := DecodeEnvironmentProblemsResult([]byte(body+strings.Repeat(" ", transport.DefaultMaxFrameBytes)), p); err == nil {
		t.Error("oversize accepted")
	}
	foreign := p
	foreign.ProviderNamespace = "foreign"
	check(false, foreign, page)
	invalidNext := result
	invalidNext.Next = "invalid"
	check(false, p, invalidNext)
	foreign.After = result.Next
	if _, err := DecodeEnvironmentProblemsParams([]byte(environmentJSON(t, foreign))); err == nil {
		t.Error("foreign cursor accepted")
	}
	b := row
	b.RunID = "b"
	result.Next = ""
	result.Items = []EnvironmentProblemRow{row, b}
	check(true, p, result)
	small := p
	small.Limit = 1
	check(false, small, EnvironmentProblemsResult{EnvironmentProblemsParams: small, Items: result.Items})
	result.Items = []EnvironmentProblemRow{b, row}
	check(false, p, result)
	result.Items = []EnvironmentProblemRow{row, row}
	check(false, p, result)
	result.Items[1].OccurredAt = "2026-12-02T00:00:00.000000000Z"
	check(false, p, result)
	p.After = p.Cursor(row)
	if at, id, attempt, err := p.AfterPosition(); err != nil || at != row.OccurredAt || id != row.RunID || attempt != row.Attempt {
		t.Fatal("lost cursor position")
	}
	result.EnvironmentProblemsParams = p
	result.Items = []EnvironmentProblemRow{row}
	check(false, p, result)
	result.Items = []EnvironmentProblemRow{b}
	check(true, p, result)
	result.Next = p.Cursor(row)
	check(false, p, result)
	p.After, p.Mode, p.Limit, p.RunID = "", "inspect", 0, "a"
	result = EnvironmentProblemsResult{EnvironmentProblemsParams: p, Items: []EnvironmentProblemRow{row}}
	result.Items[0].Pending = false
	check(true, p, result)
	result.Next = p.Cursor(row)
	check(false, p, result)
	result.Next = ""
	result.Items[0].RunID = "foreign"
	check(false, p, result)
	result.Items = []EnvironmentProblemRow{}
	check(true, p, result)
	result.Items = nil
	check(false, p, result)
}
