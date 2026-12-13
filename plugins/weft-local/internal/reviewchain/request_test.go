package reviewchain

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

func testProvider(component string) reviewer.Provider {
	return reviewer.Provider{PluginID: "weft-local", DiscoverySource: "bundled", Component: component}
}

func testIdentity(id string) reviewer.Reviewer {
	return reviewer.Reviewer{
		ID: id, TrustKind: "deterministic",
		Owner:          testProvider("code"),
		Provider:       testProvider("reviewer-v1"),
		AdapterVersion: "1",
		ConfigSHA256:   strings.Repeat("a", 64),
	}
}

func testScope(t *testing.T) ReleaseScope {
	t.Helper()
	return ReleaseScope{
		ProjectID:    "project-one",
		ReleaseID:    "release-one",
		BaseRef:      strings.Repeat("1", 40),
		HeadCommit:   strings.Repeat("2", 40),
		Root:         t.TempDir(),
		TaskIDs:      []string{"task-b", "task-a"},
		Files:        []reviewer.File{{Path: "b.go", Status: "M", Bytes: 1, SHA256: strings.Repeat("a", 64)}, {Path: "a.go", Status: "A", Bytes: 2, SHA256: strings.Repeat("b", 64)}},
		Guidance:     "Check the boundary",
		Focus:        "",
		PolicySHA256: strings.Repeat("c", 64),
	}
}

func TestBuildRequestNormalizesAndDigests(t *testing.T) {
	scope := testScope(t)
	q, err := BuildRequest(scope, testIdentity("static"))
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if q.Version != 1 || q.ReleaseID != "release-one" || q.Run != nil {
		t.Fatalf("request = %+v", q)
	}
	if q.Focus != "all" {
		t.Errorf("focus = %q, want all", q.Focus)
	}
	if got, want := q.Roster.TaskIDs, []string{"task-a", "task-b"}; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("task roster = %v, want sorted %v", got, want)
	}
	if got := q.Roster.Files; len(got) != 2 || got[0].Path != "a.go" || got[1].Path != "b.go" {
		t.Errorf("file roster = %+v, want path-sorted", got)
	}
	if len(q.InputID) != 64 {
		t.Fatalf("input_id = %q", q.InputID)
	}
	// The digest is the reviewer package's own function over the canonical
	// request; BuildRequest must not reimplement it.
	q.InputID = ""
	want, err := q.Digest()
	if err != nil {
		t.Fatal(err)
	}
	q.InputID = want
	if _, err := reviewer.DecodeRequest(mustJSON(t, q)); err != nil {
		t.Fatalf("DecodeRequest rejected built request: %v", err)
	}
}

func TestBuildRequestGoldenInputID(t *testing.T) {
	scope := testScope(t)
	// A fixed absolute root keeps the golden independent of t.TempDir().
	scope.Root = "/var/lib/weft-golden-release"
	q, err := BuildRequest(scope, testIdentity("static"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "7c8d22d120e8212e050b185f0d55e6fab5bca9152d5b4efbb9d37b6612f536ac"
	if q.InputID != want {
		t.Fatalf("input_id = %q, want golden %q", q.InputID, want)
	}
}

func TestBuildRequestRejectsInvalidScope(t *testing.T) {
	for name, mutate := range map[string]func(*ReleaseScope){
		"duplicate task":  func(s *ReleaseScope) { s.TaskIDs = []string{"task-a", "task-a"} },
		"duplicate file":  func(s *ReleaseScope) { s.Files = append(s.Files, s.Files[0]) },
		"empty tasks":     func(s *ReleaseScope) { s.TaskIDs = nil },
		"empty files":     func(s *ReleaseScope) { s.Files = nil },
		"relative root":   func(s *ReleaseScope) { s.Root = "project" },
		"bad policy hash": func(s *ReleaseScope) { s.PolicySHA256 = "nope" },
		"blank guidance":  func(s *ReleaseScope) { s.Guidance = " " },
	} {
		t.Run(name, func(t *testing.T) {
			scope := testScope(t)
			mutate(&scope)
			if _, err := BuildRequest(scope, testIdentity("static")); err == nil {
				t.Fatal("invalid scope accepted")
			}
		})
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
