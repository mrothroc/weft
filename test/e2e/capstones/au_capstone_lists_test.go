package capstones

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func auReleases(t *testing.T, binary string) {
	f := e2eutil.NewCLIFixture(t, binary)
	p := f.Project(t)
	for i := 0; i < 4; i++ {
		f.Run(t, "releases", "create", "--project-id", p, "--name", fmt.Sprintf("release-%d", i))
	}
	t.Run("help", func(t *testing.T) {
		r := f.Run(t, "releases", "list", "--help")
		if !strings.Contains(r.Out, "(default 50, min 1, max 200)") {
			t.Fatalf("releases help: missing schema suffix %q", "(default 50, min 1, max 200)")
		}
	})
	t.Run("table", func(t *testing.T) {
		r := f.Run(t, "releases", "list", "--project-id", p, "--limit", "2", "--offset", "1")
		want := "more results are available; rerun with --offset 3\n"
		if r.Err != want {
			t.Errorf("releases table stderr: got %q, want %q", r.Err, want)
		}
		complete := f.Run(t, "releases", "list", "--project-id", p, "--limit", "2", "--offset", "3")
		if complete.Err != "" {
			t.Errorf("complete releases page stderr: got %q, want empty", complete.Err)
		}
	})
	t.Run("json", func(t *testing.T) {
		for _, o := range []int{1, 3} {
			count := 2
			if o == 3 {
				count = 1
			}
			auPage(t, f.Object(t, "releases", "list", "--project-id", p, "--limit", "2", "--offset", fmt.Sprint(o), "--json"), count, 2, o, o == 1)
		}
		t.Log("Existing JSON pagination also passes the pre-release control; it proves no new AU behavior alone.")
	})
}

func auPagination(t *testing.T, binary string) {
	f := e2eutil.NewCLIFixture(t, binary)
	p := f.Project(t)
	s := e2eutil.StartMCPWithBinary(t, binary, f.DB, f.Root, f.Env...)
	start := time.Now()
	ids := make([]string, 0, 201)
	for i := 0; i < 201; i++ {
		m := auMCPObject(t, s, "decisions", map[string]any{"action": "create", "project_id": p, "title": fmt.Sprintf("aupage-%03d", i), "description": "fixture", "type": "technical", "rationale": "fixture", "decided_by": "agent"})
		ids = append(ids, e2eutil.LocalID(t, m))
	}
	t.Logf("201 decisions seeded in one MCP session: %s", time.Since(start))
	for _, tool := range []string{"decisions", "knowledge"} {
		t.Run(tool, func(t *testing.T) {
			read := func(limit, offset int, query string) map[string]any {
				return f.Object(t, tool, "search", "--project-id", p, "--query", query, "--limit", fmt.Sprint(limit), "--offset", fmt.Sprint(offset))
			}
			auPage(t, read(1000, 0, "aupage"), 200, 200, 0, true)
			auPage(t, read(1000, 200, "aupage"), 1, 200, 200, false)
			a := auPage(t, read(2, 0, "aupage"), 2, 2, 0, true)
			b := auPage(t, read(2, 2, "aupage"), 2, 2, 2, true)
			for _, x := range a {
				for _, y := range b {
					if auRowID(t, x) == auRowID(t, y) {
						t.Fatal("pagination offset repeats an ID")
					}
				}
			}
			auPage(t, read(2, 0, "absentauquery"), 0, 2, 0, false)
		})
	}
	t.Run("history", func(t *testing.T) {
		f.Run(t, "knowledge", "relate", "--source-id", ids[1], "--source-type", "decision", "--target-id", ids[0], "--target-type", "decision", "--relation-type", "supersedes")
		read := func(limit, offset int) map[string]any {
			return f.Object(t, "knowledge", "history", "--decision-id", ids[0], "--limit", fmt.Sprint(limit), "--offset", fmt.Sprint(offset))
		}
		a := auPage(t, read(1, 0), 1, 1, 0, true)
		b := auPage(t, read(1, 1), 1, 1, 1, false)
		if auRowID(t, a[0]) == auRowID(t, b[0]) {
			t.Fatal("history offset repeated the same row")
		}
		auPage(t, read(1000, 0), 2, 200, 0, false)
		t.Log("History proves reported limit clamp and two-row paging, not >200-row truncation: public supersession creates only two rows.")
	})
}

func auDesignsFilter(t *testing.T, binary string) {
	f := e2eutil.NewCLIFixture(t, binary)
	p := f.Project(t)
	a := f.Task(t, p, "A")
	b := f.Task(t, p, "B")
	for _, id := range []string{a, b} {
		auStoreDesign(t, f, id, "ordinary approach", false)
	}
	all := e2eutil.RowsField(t, f.Object(t, "designs", "list", "--project-id", p, "--json"), "items")
	if len(all) != 2 {
		t.Fatalf("designs fixture: rows=%d want2", len(all))
	}
	rows := e2eutil.RowsField(t, f.Object(t, "designs", "list", "--project-id", p, "--task-id", a, "--json"), "items")
	if len(rows) != 1 || rows[0].(map[string]any)["task_id"] != a {
		t.Fatalf("designs task filter A: row count=%d, want one row for task %s", len(rows), a)
	}
	missing := e2eutil.RowsField(t, f.Object(t, "designs", "list", "--project-id", p, "--task-id", "ffffffffffffffff", "--json"), "items")
	if len(missing) != 0 {
		t.Fatalf("nonexistent task filter: row count=%d, want zero", len(missing))
	}
	t.Log("Task filtering predates AU; this is not AU regression proof. BA now requires explicit project scope, so a control without that schema parameter can fail at argument validation.")
}
