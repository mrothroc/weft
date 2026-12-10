package paramcontract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type nestedInput struct {
	Title *string `json:"title"`
	Lost  *string `json:"lost"`
}
type fixtureInput struct {
	Name   string       `json:"name"`
	Nested *nestedInput `json:"nested"`
	// DueDate models the real handlers_core.go shape: a parameter whose Go type
	// is a struct with NO exported JSON-tagged fields. Walking into it yields
	// nothing, so a walker that only marks non-struct kinds reports a genuinely
	// consumed parameter as unconsumed.
	DueDate *time.Time `json:"due_date"`
}

func TestAnalyzeMappingAndUniverseMutations(t *testing.T) {
	source := `package fixture
 func register(p *Plugin){registerHandler(p,"example","update","example",func(ctx context.Context, req fixtureInput)(HandlerResult,error){
 n:=req.Nested
 dst:=Fields{Title:n.Title,Name:req.Name}
 return result(dst),nil
 })}`
	dir := t.TempDir()
	file := filepath.Join(dir, "handlers.go")
	analyze := func(src string) map[string]bool {
		t.Helper()
		if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := Analyze(dir, map[string]reflect.Type{"example.update": reflect.TypeFor[fixtureInput]()})
		if err != nil {
			t.Fatal(err)
		}
		return got["example.update"]
	}
	got := analyze(source)
	if !got["name"] || !got["nested.title"] || got["nested.lost"] {
		t.Fatalf("wrong reads: %v", got)
	}
	got = analyze(strings.Replace(source, "Title:n.Title,", "", 1))
	if got["nested.title"] {
		t.Fatal("deleted mapping still consumed")
	}
	actions, err := Actions("example", []byte(`{"oneOf":[{"properties":{"action":{"const":"update"},"future":{"type":"string"}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, path := range Paths(actions["update"]) {
		if path == "future" {
			found = true
			if got[path] {
				t.Fatal("invented field consumed")
			}
		}
	}
	if !found {
		t.Fatal("new schema field absent from universe")
	}
}

func TestAnalyzeTreatsOpaqueStructAsLeaf(t *testing.T) {
	source := `package fixture
 func register(p *Plugin){registerHandler(p,"example","create","example",func(ctx context.Context, req fixtureInput)(HandlerResult,error){
 dst:=Fields{DueDate:req.DueDate}
 return result(dst),nil
 })}`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "handlers.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Analyze(dir, map[string]reflect.Type{"example.create": reflect.TypeFor[fixtureInput]()})
	if err != nil {
		t.Fatal(err)
	}
	if !got["example.create"]["due_date"] {
		t.Fatalf("due_date consumed at the call site but reported unconsumed: %v", got["example.create"])
	}
	// The opaque struct must contribute the parameter ITSELF, never invented
	// children named after its unexported internals.
	for path := range got["example.create"] {
		if strings.HasPrefix(path, "due_date.") {
			t.Fatalf("walked into opaque struct internals: %q", path)
		}
	}
}

func TestSuppressionExactAndReversible(t *testing.T) {
	full := []byte(`{"properties":{"action":{"enum":["a","b"]},"lost":{"type":"string"},"new":{"type":"string"}},"oneOf":[{"properties":{"action":{"const":"a"}}},{"properties":{"action":{"const":"b"}}}]}`)
	entry := Suppression{"example", "a", "lost", "TBD-test"}
	data, err := Suppress("example", full, []Suppression{entry})
	if err != nil {
		t.Fatal(err)
	}
	actions, err := Actions("example", data)
	if err != nil {
		t.Fatal(err)
	}
	if actions["a"]["lost"] != nil || actions["b"]["lost"] == nil || actions["a"]["new"] == nil {
		t.Fatalf("suppression not exact: %s", data)
	}
	restored, err := Suppress("example", full, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(restored) != string(full) {
		t.Fatal("removing baseline did not restore full input")
	}
	entry.TaskID = ""
	if _, err := Suppress("example", full, []Suppression{entry}); err == nil {
		t.Fatal("accepted taskless suppression")
	}
}

func TestNestedSharedSuppressionDoesNotLeakAcrossActions(t *testing.T) {
	full := []byte(`{"properties":{"action":{"enum":["a","b"]},"nested":{"type":"object","properties":{"lost":{"type":"string"}},"required":["lost"]}},"oneOf":[{"properties":{"action":{"const":"a"}},"required":["action","nested"]},{"properties":{"action":{"const":"b"}}}]}`)
	data, err := Suppress("example", full, []Suppression{{"example", "a", "nested.lost", "TBD-test"}})
	if err != nil {
		t.Fatal(err)
	}
	actions, err := Actions("example", data)
	if err != nil {
		t.Fatal(err)
	}
	if actions["a"]["nested"] != nil {
		t.Fatalf("empty container still advertised: %s", data)
	}
	if !strings.Contains(strings.Join(Paths(actions["b"]), ","), "nested.lost") {
		t.Fatalf("suppression leaked to action b: %s", data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	branch := root["oneOf"].([]any)[0].(map[string]any)
	for _, name := range branch["required"].([]any) {
		if name == "nested" {
			t.Fatalf("removed container still required: %s", data)
		}
	}
}
