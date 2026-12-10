package processtest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStartupRoutingProcess(t *testing.T) {
	t.Run("local flag catalog", func(t *testing.T) {
		cwd, home, _, _ := storeFixture(t)
		child := storeCommand(t, cwd, home)
		child.Args = []string{child.Path, "-test.run=^TestStartupRoutingCatalogInventory$", "-test.v"}
		child.Env = append(child.Env, "GO_STARTUP_ROUTING_CATALOG=1")
		code, out := runStoreChild(t, child)
		if code != 0 || !strings.Contains(out, "local flag and command pairs") {
			t.Fatalf("local flag inventory: exit=%d\n%s", code, out)
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "local flag and command pairs") {
				t.Log(line)
			}
		}
	})

	t.Run("app boot creates provider store", func(t *testing.T) {
		cwd, home, _, db := storeFixture(t)
		code, out := runStoreCommand(t, cwd, home, "--name", "worker", "projects", "create")
		if files := storeFiles(t, db); code != 0 || len(files) == 0 {
			t.Fatalf("App-backed control: exit=%d, store=%v, output=%s", code, files, out)
		}
	})

	for _, form := range []string{"flag-free", "separate", "equals"} {
		t.Run("invalid worker config/"+form, func(t *testing.T) {
			cwd, home, state, db := storeFixture(t)
			writePrecedenceFile(t, filepath.Join(state, "project-root"), "")
			config := filepath.Join(state, "daemon.yaml")
			writePrecedenceFile(t, config, "broken: [")
			args := []string{"worker", "start", "-d"}
			switch form {
			case "separate":
				args = slices.Concat([]string{"--config", config}, args)
			case "equals":
				args = slices.Concat([]string{"--config=" + config}, args)
			}
			code, out := runStoreCommand(t, cwd, home, args...)
			if !strings.Contains(out, "parsing daemon config") || code == 0 {
				t.Fatalf("worker config refusal: exit=%d, output=%s", code, out)
			}
			if files := storeFiles(t, db); len(files) != 0 {
				t.Errorf("worker config refusal created provider store: %v", files)
			}
		})
	}

	t.Run("live project tool", func(t *testing.T) {
		f := newPrecedenceFixture(t)
		writePrecedenceFile(t, filepath.Join(f.root, ".weft", "project-root"), "")
		writePrecedenceFile(t, f.schema, `{"type":"object","properties":{"action":{"type":"string","enum":["search_decisions"]},"sample":{"type":"string"}}}`)
		for _, args := range [][]string{
			{"probe", "search_decisions"},
			{"--sample", "worker", "probe", "search_decisions"},
			{"--sample=worker", "probe", "search_decisions"},
		} {
			out, stderr, err := f.cli(t, args...)
			if err != nil {
				t.Fatalf("%v: %v, stderr=%s", args, err, stderr)
			}
			assertPrecedenceShape(t, out, true)
		}
		if calls := f.recorded(t, "project-provider", "call"); calls != 3 {
			t.Errorf("live project transport calls = %d, want 3", calls)
		}
		out, stderr, err := f.cli(t, "unknown-route")
		if err == nil || out != "" || !strings.Contains(stderr, `unknown command "unknown-route"`) {
			t.Errorf("unknown route: %v, stdout=%q, stderr=%q", err, out, stderr)
		}
	})

	t.Run("late core route with invalid provider store", func(t *testing.T) {
		cwd, home, _, db := storeFixture(t)
		badStore := "invalid database"
		writePrecedenceFile(t, db, badStore)
		writePrecedenceFile(t, filepath.Join(filepath.Dir(db), "project-root"), "")
		for _, args := range [][]string{
			{"quest", "status"},
			{"--workstream", "sample", "quest", "status"},
			{"--workstream=sample", "quest", "status"},
		} {
			if code, out := runStoreCommand(t, cwd, home, args...); code != 0 {
				t.Fatalf("%v: exit=%d, output=%s", args, code, out)
			}
		}
		got, err := os.ReadFile(db)
		if err != nil || string(got) != badStore {
			t.Errorf("late core route changed provider store: %q, %v", got, err)
		}
	})
}
