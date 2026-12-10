package weftlocal

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

// TestReleaseLabelsAcceptCommaSeparatedString is the regression guard for the
// pluginproxy string->[]string mismatch: the releases tool schema documents
// `labels` as a comma-separated STRING, and the CLI plugin proxy sends a
// scalar `--labels a,b` as the JSON string "a,b". Before the labelList
// json.Unmarshaler the create/update handlers decoded `labels` directly into
// []string, so a JSON string failed with INVALID_PARAMS ("cannot unmarshal
// string into ... labels of type []string"). This test exercises the real
// HandleRequest decode path with the proxy-shaped string payload and asserts
// the labels round-trip to a []string the handler persists.
func TestReleaseLabelsAcceptCommaSeparatedString(t *testing.T) {
	p, ctx, projectID := newLabelsTestPlugin(t)

	// create with a comma-separated string (the proxy CLI wire shape).
	rel := createRelease(t, p, ctx,
		`{"action":"create","project_id":"`+projectID+`","name":"r-string","labels":"team:backend,risk:high"}`)
	if got, want := rel.Labels, []string{"team:backend", "risk:high"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("create labels = %#v, want %#v", got, want)
	}

	// get round-trips the persisted labels.
	got := getRelease(t, p, ctx, rel.ID)
	if want := []string{"team:backend", "risk:high"}; !reflect.DeepEqual(got.Labels, want) {
		t.Fatalf("get labels = %#v, want %#v", got.Labels, want)
	}
}

// TestReleaseLabelsAcceptArray asserts the historic MCP array wire shape still
// round-trips (backward compatibility for callers sending ["a","b"]).
func TestReleaseLabelsAcceptArray(t *testing.T) {
	p, ctx, projectID := newLabelsTestPlugin(t)

	rel := createRelease(t, p, ctx,
		`{"action":"create","project_id":"`+projectID+`","name":"r-array","labels":["team:backend","risk:high"]}`)
	if got, want := rel.Labels, []string{"team:backend", "risk:high"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("create labels = %#v, want %#v", got, want)
	}
}

// TestReleaseLabelsStringTrimsAndDropsEmpties asserts comma-separated parsing
// trims whitespace and drops empty entries (e.g. trailing commas).
func TestReleaseLabelsStringTrimsAndDropsEmpties(t *testing.T) {
	p, ctx, projectID := newLabelsTestPlugin(t)

	rel := createRelease(t, p, ctx,
		`{"action":"create","project_id":"`+projectID+`","name":"r-trim","labels":" a , ,b, "}`)
	if got, want := rel.Labels, []string{"a", "b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("create labels = %#v, want %#v", got, want)
	}
}

// TestReleaseUpdateLabelsCommaSeparatedString asserts the update path accepts
// the same comma-separated string wire shape and persists it.
func TestReleaseUpdateLabelsCommaSeparatedString(t *testing.T) {
	p, ctx, projectID := newLabelsTestPlugin(t)

	rel := createRelease(t, p, ctx,
		`{"action":"create","project_id":"`+projectID+`","name":"r-upd","labels":"a"}`)

	res, err := p.HandleRequest(ctx, "releases",
		json.RawMessage(`{"action":"update","id":"`+rel.ID+`","labels":"x,y"}`))
	if err != nil {
		t.Fatalf("update release labels: %v", err)
	}
	var updated releaseGetResult
	if err := json.Unmarshal(res, &updated); err != nil {
		t.Fatalf("unmarshal updated release: %v", err)
	}
	if want := []string{"x", "y"}; !reflect.DeepEqual(updated.Labels, want) {
		t.Fatalf("update labels = %#v, want %#v", updated.Labels, want)
	}

	got := getRelease(t, p, ctx, rel.ID)
	if want := []string{"x", "y"}; !reflect.DeepEqual(got.Labels, want) {
		t.Fatalf("get after update labels = %#v, want %#v", got.Labels, want)
	}
}

// --- unit coverage for the labelList decoder itself ---

func TestLabelListUnmarshalJSON(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want labelList
	}{
		{"comma string", `"a,b"`, labelList{"a", "b"}},
		{"single string", `"a"`, labelList{"a"}},
		{"empty string", `""`, labelList{}},
		{"trim and drop empties", `" a , ,b, "`, labelList{"a", "b"}},
		{"array", `["a","b"]`, labelList{"a", "b"}},
		{"array trim", `[" a "," b "]`, labelList{"a", "b"}},
		{"null", `null`, labelList{}},
		{"empty array", `[]`, labelList{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got labelList
			if err := json.Unmarshal([]byte(c.in), &got); err != nil {
				t.Fatalf("Unmarshal(%s): %v", c.in, err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Unmarshal(%s) = %#v, want %#v", c.in, got, c.want)
			}
		})
	}
}

func TestLabelListUnmarshalJSONRejectsScalar(t *testing.T) {
	var got labelList
	if err := json.Unmarshal([]byte(`42`), &got); err == nil {
		t.Fatalf("expected error unmarshaling a number into labelList, got nil")
	}
}

// --- helpers ---

type releaseGetResult struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Labels []string `json:"labels"`
}

func newLabelsTestPlugin(t *testing.T) (*Plugin, context.Context, string) {
	t.Helper()
	dir := t.TempDir()
	p, err := New(initializeLazyStoreRoot(t, dir), WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	ctx := context.Background()
	res, err := p.HandleRequest(ctx, "projects",
		json.RawMessage(`{"action":"create","name":"labels-proj"}`))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	var proj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res, &proj); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}
	return p, ctx, proj.ID
}

func createRelease(t *testing.T, p *Plugin, ctx context.Context, payload string) releaseGetResult {
	t.Helper()
	res, err := p.HandleRequest(ctx, "releases", json.RawMessage(payload))
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	var rel releaseGetResult
	if err := json.Unmarshal(res, &rel); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}
	return rel
}

func getRelease(t *testing.T, p *Plugin, ctx context.Context, id string) releaseGetResult {
	t.Helper()
	res, err := p.HandleRequest(ctx, "releases",
		json.RawMessage(`{"action":"get","id":"`+id+`"}`))
	if err != nil {
		t.Fatalf("get release: %v", err)
	}
	var rel releaseGetResult
	if err := json.Unmarshal(res, &rel); err != nil {
		t.Fatalf("unmarshal get release: %v", err)
	}
	return rel
}
