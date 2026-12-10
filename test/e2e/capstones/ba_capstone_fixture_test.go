package capstones

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type baFixture struct {
	cli      e2eutil.CLIFixture
	dirs     map[string]string
	projects []string
	ids      map[string][]string
}

func newBAFixture(t *testing.T, binary string) *baFixture {
	t.Helper()
	f := &baFixture{cli: e2eutil.NewCLIFixture(t, binary), dirs: map[string]string{}, ids: map[string][]string{}}
	ahGit(t, f.cli.Root, f.cli.Env, "init", "--initial-branch=main")
	ahGit(t, f.cli.Root, f.cli.Env, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "fixture")
	base := t.TempDir()
	for _, name := range []string{"linked", "union", "empty", "unbound"} {
		dir := filepath.Join(base, name)
		f.dirs[name] = dir
		if name == "linked" {
			ahGit(t, f.cli.Root, f.cli.Env, "worktree", "add", "-b", "linked", dir)
		}
		if err := os.MkdirAll(filepath.Join(dir, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *baFixture) at(dir string) e2eutil.CLIFixture {
	cli := f.cli
	cli.Root = dir // Keep the SAME explicit --db and isolated home/cache.
	return cli
}

func (f *baFixture) provider(t *testing.T) {
	t.Helper()
	for _, dir := range append([]string{f.cli.Root}, f.dirs["linked"], f.dirs["union"], f.dirs["empty"], f.dirs["unbound"]) {
		var providers []struct {
			Name, Source string
			Components   []string
		}
		e2eutil.DecodeJSON(t, f.at(dir).Run(t, "plugin", "list", "-o", "json").Out, &providers)
		count := 0
		for _, p := range providers {
			for _, c := range p.Components {
				if c == "storage" {
					count++
					if p.Name != "weft-local" || p.Source != "bundled" {
						t.Errorf("wrong provider: %+v", p)
					}
				}
			}
		}
		if count != 1 {
			t.Fatalf("storage provider count=%d", count)
		}
	}
}

func (f *baFixture) seed(t *testing.T) {
	t.Helper()
	for _, name := range []string{"one", "two", "unassigned-project"} {
		f.projects = append(f.projects, e2eutil.LocalID(t, f.cli.Object(t, "projects", "create", "--name", name)))
	}
	for i := 0; i < 4; i++ {
		p := f.projects[i%3]
		id := func(args ...string) string { t.Helper(); return e2eutil.LocalID(t, f.cli.Object(t, args...)) }
		title := fmt.Sprintf("scopeprobe fixture %d", i)
		release := id("releases", "create", "--project-id", p, "--name", title)
		epic := id("epics", "create", "--project-id", p, "--name", title)
		journey := id("journeys", "create", "--epic-id", epic, "--name", title)
		task := id("tasks", "create", "--project-id", p, "--journey-id", journey, "--name", title)
		design := id("designs", "store", "--task-id", task, "--agent-id", "fixture", "--problem-analysis", title, "--proposed-solution", "Use existing interfaces.", "--implementation-plan", "Implement and test.", "--technical-decisions", "Use existing storage.", "--testing-strategy", "Assert rows.", "--risk-assessment", "Scope isolation.")
		decision := id("decisions", "create", "--project-id", p, "--title", title, "--description", "scopeprobe body", "--type", "technical", "--rationale", "fixture", "--decided-by", "agent")
		for entity, value := range map[string]string{"releases": release, "epics": epic, "journeys": journey, "tasks": task, "designs": design, "decisions": decision, "knowledge": decision} {
			f.ids[entity] = append(f.ids[entity], value)
		}
	}
	// Only legacy ownership is injected: no workflow/queue/status state. Direct
	// ownership columns are NOT NULL/FK; journeys/designs inherit their parents.
	db := e2eutil.OpenCapstoneDB(t, f.cli.DB)
	if _, err := db.Exec("PRAGMA foreign_keys=OFF"); err != nil {
		t.Fatal(err)
	}
	for _, entity := range []string{"releases", "tasks", "epics", "decisions"} {
		result, err := db.Exec("UPDATE "+entity+" SET project_id='' WHERE id=?", f.ids[entity][3])
		if err != nil {
			t.Fatal(err)
		}
		n, err := result.RowsAffected()
		if err != nil || n != 1 {
			t.Fatalf("legacy fixture %s: rows=%d err=%v", entity, n, err)
		}
	}
	if _, err := db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
}
