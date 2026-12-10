package weftlocal

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
	"wefthq.dev/weft/plugins/weft-local/schemas"
	"wefthq.dev/weft/sdlc-contract/toolvocab"
)

func TestParameterConsumption(t *testing.T) {
	used, err := paramcontract.Analyze(".", RegisteredParameterTypes())
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob("schemas/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("empty schema universe")
	}
	// Non-vacuity accounting. The file-level guard above proves the sweep found
	// SCHEMAS; it does not prove the sweep EVALUATED anything. A schema with no
	// actions, or an action with no parameters, contributes zero comparisons and
	// passes green while checking nothing - the failure mode this whole contract
	// exists to catch, turned on itself.
	totalActions, totalParams := 0, 0
	for _, file := range files {
		tool := strings.TrimSuffix(filepath.Base(file), ".json")
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		actions, err := paramcontract.Actions(tool, data)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(actions))
		for name := range actions {
			names = append(names, name)
		}
		sort.Strings(names)
		if len(names) == 0 {
			t.Errorf("%s: schema advertises no actions; universe is vacuous", tool)
		}
		totalActions += len(names)
		for _, action := range names {
			key := tool + "." + action
			paths := paramcontract.Paths(actions[action])
			var missing []string
			if _, ok := used[key]; !ok {
				t.Errorf("%s: missing handler", key)
			}
			for _, path := range paths {
				if !used[key][path] {
					missing = append(missing, path)
					t.Errorf("UNCONSUMED %s.%s", key, path)
				}
			}
			if len(paths) == 0 {
				t.Errorf("%s: action evaluates no parameters; universe is vacuous", key)
			}
			totalParams += len(paths)
			t.Logf("SWEEP %s: %d parameters; unconsumed=%v", key, len(paths), missing)
		}
	}
	// Aggregate floor. Catches a generator or suppression change that quietly
	// empties most of the universe while leaving a few actions intact, which the
	// per-action checks above would not notice.
	const minActions, minParams = 60, 200
	if totalActions < minActions || totalParams < minParams {
		t.Errorf("universe collapsed: %d actions / %d parameters, floor is %d / %d",
			totalActions, totalParams, minActions, minParams)
	}
	t.Logf("UNIVERSE: %d actions, %d parameters across %d schemas", totalActions, totalParams, len(files))
}

// The baseline is checked for staleness; it never participates in the advertised
// universe assertion above. Runtime contracts must match current handler source.
func TestParameterContractArtifacts(t *testing.T) {
	used, err := paramcontract.Analyze(".", RegisteredParameterTypes())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(used, paramcontract.RuntimeContracts()) {
		t.Error("runtime contracts stale: run make generate-schemas")
	}
	for _, tool := range []string{"designs", "releases", "tasks"} {
		t.Run(tool+" argument paths", func(t *testing.T) {
			raw, err := schemas.Read(tool)
			if err != nil {
				t.Fatal(err)
			}
			advertised, err := os.ReadFile(filepath.Join("schemas", tool+".json"))
			if err != nil || !bytes.Equal(raw, advertised) {
				t.Fatalf("%s: embedded schema differs from the advertised schema: %v", tool, err)
			}
			var schema map[string]json.RawMessage
			if err := json.Unmarshal(raw, &schema); err != nil {
				t.Fatal(err)
			}
			var got map[string][]string
			if err := json.Unmarshal(schema[toolvocab.ArgumentPaths], &got); err != nil {
				t.Fatal(err)
			}
			want := map[string][]string{}
			for route, fields := range used {
				if action, ok := strings.CutPrefix(route, tool+"."); ok {
					want[action] = slices.Sorted(maps.Keys(fields))
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatal("schema argument paths differ from registered handler consumption")
			}
		})
	}
	seen := map[string]bool{}
	for _, e := range paramcontract.Baseline {
		key := e.Tool + "." + e.Action
		triple := key + "." + e.Parameter
		if e.TaskID == "" || seen[triple] {
			t.Errorf("invalid baseline %s: missing task id or duplicate", triple)
		}
		// A placeholder id makes the baseline an AMNESTY: nothing tracks the
		// retirement, so the entry becomes permanent silently. The contract is
		// that every entry names the real task that removes it.
		if strings.HasPrefix(e.TaskID, "TBD") || !isDigits(e.TaskID) {
			t.Errorf("placeholder baseline id %s on %s: file the retiring task and use its id", e.TaskID, triple)
		}
		seen[triple] = true
		if used[key][e.Parameter] {
			t.Errorf("STALE BASELINE %s: handler consumes it; remove %s", triple, e.TaskID)
		}
		data, err := os.ReadFile(filepath.Join("schemas", "full", e.Tool+".json"))
		if err != nil {
			t.Fatal(err)
		}
		actions, err := paramcontract.Actions(e.Tool, data)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, path := range paramcontract.Paths(actions[e.Action]) {
			if path == e.Parameter {
				found = true
			}
		}
		if !found {
			t.Errorf("baseline %s absent from full source", triple)
		}
	}
}

// isDigits reports whether s is a bare numeric task id.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
