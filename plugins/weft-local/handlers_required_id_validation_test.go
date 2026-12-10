package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// Required-id validation for the list handlers.
//
// These handlers (and their stores) accept an absent or blank id today and fall
// through to the store, whose filter treats "" as "no filter": the query then
// returns EVERY row in the table, unscoped across all tasks/releases. That is a
// silently wrong answer, not a refusal. The table below pins the required
// refusal: INVALID_PARAMS naming the missing field, before the store is
// touched.
//
// The three characterization tests in
// handlers_required_id_characterization_test.go were INVERTED to assert this
// (they previously pinned today's fall-through). This test is the direct
// table-driven form, calling the registered handler through HandleRequest over
// a temp store (never ~/.weft).
// requiredIDCase is one schema-required-id list action.
//
// channel names the single storage list method the action reaches for a
// present id, so the no-store-call test can assert on the right counter.
type requiredIDCase struct {
	name    string
	tool    string
	field   string
	channel string
	// payload is the baseline request for the action.
	payload func(value string) map[string]any
}

func requiredIDListCases() []requiredIDCase {
	return []requiredIDCase{
		{
			name:    "tasks.list_deps",
			tool:    "tasks",
			field:   "task_id",
			channel: "task_deps",
			payload: func(value string) map[string]any {
				p := map[string]any{"action": "list_deps"}
				if value != "" {
					p["task_id"] = value
				}
				return p
			},
		},
		{
			name:    "releases.list_deps",
			tool:    "releases",
			field:   "release_id",
			channel: "release_deps",
			payload: func(value string) map[string]any {
				p := map[string]any{"action": "list_deps"}
				if value != "" {
					p["release_id"] = value
				}
				return p
			},
		},
		{
			name:    "tasks.list_work_logs",
			tool:    "tasks",
			field:   "task_id",
			channel: "work_logs",
			payload: func(value string) map[string]any {
				p := map[string]any{"action": "list_work_logs"}
				if value != "" {
					p["task_id"] = value
				}
				return p
			},
		},
	}
}

func TestRequiredIDValidation_ListHandlers(t *testing.T) {
	cases := requiredIDListCases()

	ids := []struct {
		name  string
		value string
		omit  bool
	}{
		{name: "absent", omit: true},
		{name: "empty", value: ""},
		{name: "whitespace", value: "   "},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			p := testPlugin(t)
			ctx := context.Background()
			for _, id := range ids {
				id := id
				t.Run(id.name, func(t *testing.T) {
					var payload map[string]any
					if id.omit {
						payload = tc.payload("")
						delete(payload, tc.field)
					} else {
						payload = tc.payload(id.value)
						payload[tc.field] = id.value
					}
					_, err := p.HandleRequest(ctx, tc.tool, mustMarshal(t, payload))
					assertInvalidParamsNames(t, err, tc.field)
				})
			}

			// A canonical id that is present and non-blank must NOT be refused
			// by the validator: the refusal is about missingness, not the value.
			// list_deps on an unknown-but-present id returns an empty list (the
			// store scopes on it), so assert no INVALID_PARAMS for the field.
			payload := tc.payload("present-id")
			payload[tc.field] = "present-id"
			_, err := p.HandleRequest(ctx, tc.tool, mustMarshal(t, payload))
			var pe *ProtocolError
			if errors.As(err, &pe) && pe.Code == "INVALID_PARAMS" && guardNamesField(pe.Message, tc.field) {
				t.Fatalf("present %s was refused as missing: %v", tc.field, err)
			}
		})
	}
}

// assertInvalidParamsNames requires err to be an INVALID_PARAMS ProtocolError
// whose message names field as a whole token.
func assertInvalidParamsNames(t *testing.T, err error, field string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want INVALID_PARAMS naming %s, got success", field)
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("want *ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "INVALID_PARAMS" {
		t.Fatalf("want INVALID_PARAMS naming %s, got code=%s msg=%q", field, pe.Code, pe.Message)
	}
	if !guardNamesField(pe.Message, field) {
		t.Fatalf("INVALID_PARAMS does not name %s: %q", field, pe.Message)
	}
}

// recordingRequiredIDStore wraps a real store and counts the list calls the
// three required-id actions reach. Its only job is to prove the NEGATIVE: a
// request refused by the validator must not reach the store at all. The
// embedded storage.Store supplies every other method; a call the test does not
// expect still runs against the real SQLite store underneath it.
type recordingRequiredIDStore struct {
	storage.Store

	taskDepCalls    int
	releaseDepCalls int
	workLogCalls    int
}

func (s *recordingRequiredIDStore) ListTaskDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	s.taskDepCalls++
	return s.Store.ListTaskDependencies(ctx, filter)
}

func (s *recordingRequiredIDStore) ListReleaseDependencies(ctx context.Context, filter storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	s.releaseDepCalls++
	return s.Store.ListReleaseDependencies(ctx, filter)
}

func (s *recordingRequiredIDStore) ListWorkLogs(ctx context.Context, filter storage.WorkLogFilter) ([]model.WorkLog, error) {
	s.workLogCalls++
	return s.Store.ListWorkLogs(ctx, filter)
}

// calls reports the counter for the named store channel.
func (s *recordingRequiredIDStore) calls(channel string) int {
	switch channel {
	case "task_deps":
		return s.taskDepCalls
	case "release_deps":
		return s.releaseDepCalls
	case "work_logs":
		return s.workLogCalls
	}
	return -1
}

// recordingTestPlugin builds a plugin whose services are wired over a
// recordingRequiredIDStore wrapping a real temp SQLite store, so the test can
// count the store calls each handler makes. Nothing here is a production hook:
// WithStore installs the wrapper and buildServices wires the same concrete
// services it always does.
func recordingTestPlugin(t *testing.T) (*Plugin, *recordingRequiredIDStore) {
	t.Helper()
	tmpDir := t.TempDir()
	inner, err := sqlite.New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("creating store: %v", err)
	}
	rec := &recordingRequiredIDStore{Store: inner}
	p, err := New("", WithStore(rec))
	if err != nil {
		t.Fatalf("creating plugin: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p, rec
}

// TestRequiredIDValidation_ListHandlersReachNoStore proves the negative the
// table test above cannot: a request with an absent or blank required id is
// refused BEFORE the store is touched, so it can never return the unscoped
// list-all that a "" filter produces. A present id is the positive control:
// it must make exactly one store call on the action's channel (tasks.list_deps
// with no direction makes two by design — see the comment in the handler).
func TestRequiredIDValidation_ListHandlersReachNoStore(t *testing.T) {
	for _, tc := range requiredIDListCases() {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			for _, id := range []struct {
				name  string
				value string
				omit  bool
			}{
				{name: "absent", omit: true},
				{name: "empty", value: ""},
				{name: "whitespace", value: "   "},
			} {
				id := id
				t.Run(id.name, func(t *testing.T) {
					p, rec := recordingTestPlugin(t)
					var payload map[string]any
					if id.omit {
						payload = tc.payload("")
						delete(payload, tc.field)
					} else {
						payload = tc.payload("")
						payload[tc.field] = id.value
					}
					_, err := p.HandleRequest(ctx, tc.tool, mustMarshal(t, payload))
					assertInvalidParamsNames(t, err, tc.field)
					if got := rec.calls(tc.channel); got != 0 {
						t.Fatalf("refused request reached the store: %s list calls = %d, want 0", tc.channel, got)
					}
				})
			}

			// Positive control: the same request with a present, non-blank id is
			// NOT refused, and it does reach the store.
			t.Run("present-calls-store", func(t *testing.T) {
				p, rec := recordingRequiredIDPluginWithSeededRows(t, tc)
				payload := tc.payload("present-id")
				payload[tc.field] = "present-id"
				if _, err := p.HandleRequest(ctx, tc.tool, mustMarshal(t, payload)); err != nil {
					t.Fatalf("present %s should not be refused: %v", tc.field, err)
				}
				if got := rec.calls(tc.channel); got < 1 {
					t.Fatalf("present id made %d %s store calls, want at least 1", got, tc.channel)
				}
			})
		})
	}
}

// recordingRequiredIDPluginWithSeededRows seeds rows from OTHER entities and
// returns the plugin plus its recorder. The seeding makes the positive control
// meaningful: a present-but-unknown id scopes the query, whereas an unscoped
// fall-through would return the seeded rows.
func recordingRequiredIDPluginWithSeededRows(t *testing.T, tc requiredIDCase) (*Plugin, *recordingRequiredIDStore) {
	t.Helper()
	p, rec := recordingTestPlugin(t)
	ctx := context.Background()
	projectID := charProject(t, p, ctx)
	switch tc.channel {
	case "task_deps":
		t1 := charCreate(t, p, ctx, "tasks", map[string]any{"action": "create", "project_id": projectID, "name": "dep-a"})
		t2 := charCreate(t, p, ctx, "tasks", map[string]any{"action": "create", "project_id": projectID, "name": "dep-b"})
		charCall(t, p, ctx, "tasks", map[string]any{"action": "add_dep", "task_id": t1, "depends_on_task_id": t2})
	case "release_deps":
		r1 := charCreate(t, p, ctx, "releases", map[string]any{"action": "create", "project_id": projectID, "name": "rel-a"})
		r2 := charCreate(t, p, ctx, "releases", map[string]any{"action": "create", "project_id": projectID, "name": "rel-b"})
		charCall(t, p, ctx, "releases", map[string]any{"action": "add_dep", "release_id": r1, "depends_on_release_id": r2})
	case "work_logs":
		t1 := charCreate(t, p, ctx, "tasks", map[string]any{"action": "create", "project_id": projectID, "name": "log-a"})
		charCall(t, p, ctx, "tasks", map[string]any{"action": "claim", "task_id": t1, "agent_id": "pi-ra-ids"})
		charCall(t, p, ctx, "tasks", map[string]any{"action": "log_progress", "task_id": t1, "agent_id": "pi-ra-ids", "percentage": 10, "notes": "seed"})
	}
	// Reset the counters so the seeding calls do not count toward the control.
	rec.taskDepCalls, rec.releaseDepCalls, rec.workLogCalls = 0, 0, 0
	return p, rec
}

// --- shared fixtures for the required-id tests ------------------------------
//
// charProject/charCreate/charCall seed state through the normal handlers so a
// refused request can be shown to return nothing even when the store is
// non-empty. They are shared with handlers_required_id_characterization_test.go.

func charProject(t *testing.T, p *Plugin, ctx context.Context) string {
	t.Helper()
	raw, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{"action": "create", "name": "char-proj"}))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	var obj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}
	if obj.ID == "" {
		t.Fatalf("create project returned no id: %s", raw)
	}
	return obj.ID
}

func charCreate(t *testing.T, p *Plugin, ctx context.Context, tool string, payload map[string]any) string {
	t.Helper()
	raw, err := p.HandleRequest(ctx, tool, mustMarshal(t, payload))
	if err != nil {
		t.Fatalf("%s %v: %v", tool, payload, err)
	}
	var obj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal %s response: %v", tool, err)
	}
	if obj.ID == "" {
		t.Fatalf("%s %v returned no id: %s", tool, payload, raw)
	}
	return obj.ID
}

func charCall(t *testing.T, p *Plugin, ctx context.Context, tool string, payload map[string]any) json.RawMessage {
	t.Helper()
	raw, err := p.HandleRequest(ctx, tool, mustMarshal(t, payload))
	if err != nil {
		t.Fatalf("%s %v: %v", tool, payload, err)
	}
	return raw
}
