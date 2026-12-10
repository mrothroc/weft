package pluginproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

// paginatedEnvelopeRaw builds a list envelope with the given pagination
// values. A nil pagination omits the key entirely (a non-paginated list
// response), which the wrapper must treat as "nothing more to say".
func paginatedEnvelopeRaw(t *testing.T, itemCount int, pagination map[string]any) []byte {
	t.Helper()
	items := make([]map[string]any, 0, itemCount)
	for i := 0; i < itemCount; i++ {
		items = append(items, map[string]any{"id": "r", "name": "n"})
	}
	envelope := map[string]any{"items": items}
	if pagination != nil {
		envelope["pagination"] = pagination
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return raw
}

// TestTruncatedPageWritesNoticeToStderr is the AC3 happy path: a page
// with has_more=true renders the rows to stdout and a generic notice to
// stderr that names the next --offset (offset + rows on this page).
func TestTruncatedPageWritesNoticeToStderr(t *testing.T) {
	raw := paginatedEnvelopeRaw(t, 2, map[string]any{
		"limit": 2, "offset": 0, "count": 2, "has_more": true,
	})
	var stdout, stderr bytes.Buffer

	if err := emitPluginStreams(raw, nil, app.ActiveBundleTool{}, outputTable, &stdout, &stderr); err != nil {
		t.Fatalf("emitPluginStreams: %v", err)
	}

	// stdout stays data: rows present, notice absent.
	if !strings.Contains(stdout.String(), "r") {
		t.Errorf("stdout missing the rows:\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), "more") {
		t.Errorf("stdout contains the notice; the notice must go to stderr only:\n%s", stdout.String())
	}
	// stderr names the NEXT offset: offset (0) + count (2) = 2.
	if !strings.Contains(stderr.String(), "--offset 2\n") {
		t.Errorf("stderr does not name the next offset (want --offset 2):\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "more") {
		t.Errorf("stderr does not say more results exist:\n%s", stderr.String())
	}
}

// TestTruncatedPageNoticeUsesEnvelopeOffset proves the notice is
// computed from the envelope's own offset, not from zero: a page at
// offset 10 with 3 rows must name 13.
func TestTruncatedPageNoticeUsesEnvelopeOffset(t *testing.T) {
	raw := paginatedEnvelopeRaw(t, 3, map[string]any{
		"limit": 3, "offset": 10, "count": 3, "has_more": true,
	})
	var stdout, stderr bytes.Buffer

	if err := emitPluginStreams(raw, nil, app.ActiveBundleTool{}, outputTable, &stdout, &stderr); err != nil {
		t.Fatalf("emitPluginStreams: %v", err)
	}

	if !strings.Contains(stderr.String(), "--offset 13\n") {
		t.Errorf("stderr does not name the next offset (want 13 = offset 10 + count 3):\n%s", stderr.String())
	}
}

// TestCompletePageWritesNothingToStderr is the positive control: a page
// with has_more=false must produce exactly empty stderr.
func TestCompletePageWritesNothingToStderr(t *testing.T) {
	raw := paginatedEnvelopeRaw(t, 2, map[string]any{
		"limit": 50, "offset": 0, "count": 2, "has_more": false,
	})
	var stdout, stderr bytes.Buffer

	if err := emitPluginStreams(raw, nil, app.ActiveBundleTool{}, outputTable, &stdout, &stderr); err != nil {
		t.Fatalf("emitPluginStreams: %v", err)
	}

	if stderr.Len() != 0 {
		t.Errorf("complete page wrote to stderr, want exactly empty: %q", stderr.String())
	}
	if !strings.Contains(stdout.String(), "r") {
		t.Errorf("complete page missing rows in stdout:\n%s", stdout.String())
	}
}

// TestEnvelopeWithoutPaginationWritesNothingToStderr pins the third
// control: an items-only envelope declares no page state, so no notice.
func TestEnvelopeWithoutPaginationWritesNothingToStderr(t *testing.T) {
	raw := paginatedEnvelopeRaw(t, 2, nil)
	var stdout, stderr bytes.Buffer

	if err := emitPluginStreams(raw, nil, app.ActiveBundleTool{}, outputTable, &stdout, &stderr); err != nil {
		t.Fatalf("emitPluginStreams: %v", err)
	}

	if stderr.Len() != 0 {
		t.Errorf("non-paginated envelope wrote to stderr, want exactly empty: %q", stderr.String())
	}
	if !strings.Contains(stdout.String(), "r") {
		t.Errorf("non-paginated envelope missing rows in stdout:\n%s", stdout.String())
	}
}

// Both JSON and table views report a truncated page on stderr. The JSON
// envelope reaches stdout byte-identically through the real dispatch path.
func TestJSONModeBypassesRenderingThroughRealDispatch(t *testing.T) {
	envelope := paginatedEnvelopeRaw(t, 2, map[string]any{
		"limit": 2, "offset": 0, "count": 2, "has_more": true,
	})

	newTool := func(t *testing.T) app.ActiveBundleTool {
		t.Helper()
		return app.ActiveBundleTool{
			Name:        "items",
			Description: "fixture",
			Schema:      listSchema(),
			Component:   "tools",
			Timeout:     time.Second,
			OwnerPlugin: "fixture",
			Transport: &fakeTransport{
				resp: &plugin.Response{Type: plugin.TypeResponse, Result: json.RawMessage(envelope)},
			},
		}
	}

	t.Run("json=true passes the envelope through and writes the notice", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if err := dispatchRendered(context.Background(), newTool(t), map[string]any{"action": "list"}, &stdout, &stderr, outputJSONPage); err != nil {
			t.Fatalf("dispatchRendered: %v", err)
		}
		if want := "more results are available; rerun with --offset 2\n"; stderr.String() != want {
			t.Errorf("JSON pagination stderr = %q, want %q", stderr.String(), want)
		}
		// dispatch() terminates the raw envelope with exactly one newline;
		// The notice belongs to stderr.
		if want := string(envelope) + "\n"; stdout.String() != want {
			t.Errorf("--json stdout not the raw envelope plus one newline:\ngot  %q\nwant %q", stdout.String(), want)
		}
	})

	t.Run("json=false renders and writes the notice", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if err := dispatchRendered(context.Background(), newTool(t), map[string]any{"action": "list"}, &stdout, &stderr, outputTable); err != nil {
			t.Fatalf("dispatchRendered: %v", err)
		}
		if strings.Contains(stdout.String(), "has_more") {
			t.Errorf("table mode emitted raw JSON on stdout:\n%s", stdout.String())
		}
		if !strings.Contains(stderr.String(), "--offset 2") {
			t.Errorf("table mode did not write the next-offset notice:\n%q", stderr.String())
		}
	})
}

// The provider fixtures model the payload before the CLI adds serving identity.
func TestListProviderEnvelopes(t *testing.T) {
	tests := []struct {
		name   string
		raw    string
		table  string
		notice string
	}{
		{
			name: "local items take precedence",
			raw: `{"items":[{"name":"Example task"}],"isolated_tasks":[{"task_id":"isolated"}],"isolated_count":1,
				"pagination":{"has_more":true,"limit":2,"offset":4,"count":1},"applied_filters":{}}`,
			table: "name\nExample task\n", notice: "--offset 5",
		},
		{
			name: "installed provider releases",
			raw: `{"action":"list","applied_filters":{"project_id":"p1","statuses":["draft"]},
				"count":1,"pagination":{"has_more":true,"has_more_scope":"applied_filters","limit":15,"offset":14,"returned":1},
				"releases":[{"created_at":"2020-01-01","description":"Release notes","id":"r1","labels":["example"],
				"name":"Example release","project_id":"p1","status":"draft","updated_at":"2020-01-02"}],"success":true}`,
			table: "Example release", notice: "--offset 15",
		},
		{
			name: "installed provider tasks",
			raw: `{"action":"list","count":1,"pagination":{"has_more":true,"limit":2,"offset":0,"returned":1},
				"success":true,"task_integrity":{"t1":{"acceptance_criteria_state":"present","requires_repair":false}},
				"tasks":[{"acceptance_criteria":"Example criteria","created_at":"2020-01-01",
				"description":"Example description","epic_id":"e1","estimated_hours":2,"id":"t1","journey_id":"j1",
				"name":"Example task","priority":"medium","progress_log_count":0,"project_id":"p1","release_id":"r1",
				"status":"ready","updated_at":"2020-01-02"}]}`,
			table: "Example task", notice: "--offset 1",
		},
		{
			name: "returned takes precedence over count and visible rows",
			raw: `{"records":[{"name":"One visible row"}],"count":30,
				"pagination":{"offset":8,"count":30,"returned":2,"has_more":true}}`,
			table: "name\nOne visible row\n", notice: "--offset 10",
		},
		{
			name: "flat pagination",
			raw: `{"records":[{"name":"Example record"}],"labels":["example"],
				"offset":10,"count":2,"has_more":true}`,
			table: "name\nExample record\n", notice: "--offset 12",
		},
		{
			name:  "row count fallback",
			raw:   `{"records":[{"name":"Example record"}],"pagination":{"offset":4,"limit":15,"has_more":true}}`,
			table: "name\nExample record\n", notice: "--offset 5",
		},
		{
			name:  "empty keyed page",
			raw:   `{"records":[],"pagination":{"offset":0,"returned":0,"has_more":false}}`,
			table: "(no items)\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr := executeListFixture(t, tc.raw)
			if json.Valid([]byte(stdout)) || !strings.Contains(stdout, tc.table) {
				t.Errorf("stdout = %q, want table containing %q", stdout, tc.table)
			}
			if tc.notice == "" {
				if stderr != "" {
					t.Errorf("stderr = %q, want empty", stderr)
				}
			} else if !strings.HasSuffix(stderr, tc.notice+"\n") {
				t.Errorf("stderr = %q, want notice ending in %q", stderr, tc.notice)
			}
		})
	}
}

func TestUnrecognizedListResponsePrintsRawJSONWithNotice(t *testing.T) {
	for _, raw := range []string{
		`{"status":"ok"}`,
		`{"records":[{"name":"one"}],"alternates":[{"name":"two"}]}`,
		`{"items":null,"records":[{"name":"one"}]}`,
		`{"records":[null]}`,
	} {
		t.Run(raw, func(t *testing.T) {
			stdout, stderr := executeListFixture(t, raw)
			assertOutputIdentity(t, []byte(stdout))
			if !strings.HasPrefix(stdout, strings.TrimSuffix(raw, "}")+`,`) {
				t.Errorf("stdout = %q, want original JSON with serving identity", stdout)
			}
			if !strings.Contains(stderr, "printing raw JSON") || strings.Count(stderr, "\n") != 1 {
				t.Errorf("stderr = %q, want one raw JSON notice", stderr)
			}
		})
	}
}

func executeListFixture(t *testing.T, raw string) (string, string) {
	t.Helper()
	bt := identityTool(raw)
	bt.Schema = listSchema()
	root := &cobra.Command{Use: "weft", SilenceErrors: true, SilenceUsage: true}
	if err := Register(root, []app.ActiveBundleTool{bt}); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := executeCommand(t, root, bt.Name, "list")
	if err != nil {
		t.Fatalf("list fixture: %v, stderr = %q", err, stderr)
	}
	return stdout, stderr
}
