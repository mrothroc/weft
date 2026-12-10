package capstones

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestBACapstone uses one selected binary and one shared local store. Provider
// identification is a non-discriminating control: it already passed before BA.
// Setup failures remain visible without hiding independent read/refusal probes.
func TestBACapstone(t *testing.T) {
	if override := os.Getenv("WEFT_CAPSTONE_BINARY"); override != "" && !filepath.IsAbs(override) {
		t.Fatal("WEFT_CAPSTONE_BINARY must be absolute")
	}
	host := e2eutil.ResolveCapstoneBinary(t)
	e2eutil.AttributeBinary(t, host.Binary)
	f := newBAFixture(t, host.Binary)
	t.Logf("linker version: %s; use linker stamps, never vcs.revision", f.cli.Run(t, "--version").Out)
	if os.Getenv("WEFT_CAPSTONE_BINARY") == "" {
		t.Log("TestMain build has no linker revision attribution; explicit control builds carry linker stamps")
	}
	t.Run("provider", func(t *testing.T) { f.provider(t) })
	f.seed(t)
	for _, ws := range []struct {
		name, dir string
		projects  []string
	}{
		{"main", f.cli.Root, f.projects[:1]},
		{"union", f.dirs["union"], f.projects[:2]},
		{"empty", f.dirs["empty"], nil},
	} {
		t.Run("workspace_setup/"+ws.name, func(t *testing.T) {
			cli := f.at(ws.dir)
			cli.Run(t, "workspace", "create", ws.name, "-o", "json")
			for _, p := range ws.projects {
				cli.Run(t, "workspace", "assign", ws.name, p, "-o", "json")
			}
			cli.Run(t, "workspace", "bind", ws.name, "-o", "json")
		})
	}
	for _, tc := range []struct {
		name, dir, source, workspace string
		indices                      []int
		extra                        []string
	}{
		{"checkout", f.cli.Root, "workspace", "main", []int{0}, nil},
		{"linked_worktree", f.dirs["linked"], "workspace", "main", []int{0}, nil},
		{"union", f.dirs["union"], "workspace", "union", []int{0, 1}, nil},
		{"zero_project", f.dirs["empty"], "", "", nil, nil},
		{"unbound", f.dirs["unbound"], "", "", nil, nil},
		{"all_projects", f.cli.Root, "all", "", []int{0, 1, 2, 3}, []string{"--all-projects"}},
		{"explicit", f.cli.Root, "explicit", "", []int{2}, []string{"--project-id", f.projects[2]}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, s := range baSurfaces {
				t.Run(s.entity+"_"+s.action, func(t *testing.T) {
					args := []string{s.entity, s.action}
					if s.action == "list" {
						args = append(args, "--json")
					} else {
						args = append(args, "--query", "scopeprobe")
					}
					args = append(args, tc.extra...)
					if tc.source == "" {
						f.refused(t, tc.dir, args)
						return
					}
					f.read(t, tc.dir, s.entity, tc.source, tc.workspace, tc.indices, args)
				})
			}
		})
	}
	t.Run("report_unassigned", func(t *testing.T) { f.report(t) })
}

var baSurfaces = []struct{ entity, action string }{
	{"releases", "list"}, {"tasks", "list"}, {"epics", "list"},
	{"journeys", "list"}, {"designs", "list"}, {"decisions", "list"},
	{"decisions", "search"}, {"knowledge", "search"},
}
