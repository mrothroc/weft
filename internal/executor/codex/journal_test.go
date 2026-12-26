//go:build unix

package codex

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/executor/cliexec"
)

func TestJournalGrantBounds(t *testing.T) {
	for _, tc := range []string{"create", "existing", "relative", "unclean", "sibling", "symlink", "mode", "source", "user state", "login", "redirected credential", "hard link", "scratch"} {
		t.Run(tc, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			dir := func(name string) string {
				p := filepath.Join(base, name)
				must(os.MkdirAll(p, 0700))
				return p
			}
			root, err := os.OpenRoot(dir("runtime"))
			must(err)
			defer func() { must(root.Close()) }()
			paths := launchCachePaths{runtimeRoot: root.Name(), goBuild: dir("runtime/go"), temp: dir("runtime/tmp")}
			selected := cliexec.AdhocPaths{Home: dir("home"), Temp: paths.temp, GoTemp: paths.temp}
			var m managedWorkspace
			m.git.SourceRoot = dir("source")
			m.git.CommonDir = dir("source/.git")
			m.git.RootDir = dir("checkout")
			journal := filepath.Join(root.Name(), "maintenance")
			switch tc {
			case "relative":
				journal = "maintenance"
			case "unclean":
				journal = root.Name() + "/./maintenance"
			case "sibling":
				journal = filepath.Join(root.Name(), "workers")
			case "symlink":
				must(os.Symlink(dir("runtime/other"), journal))
			case "mode":
				must(os.Mkdir(journal, 0755))
				must(os.Chmod(journal, 0755))
			case "existing":
				must(os.Mkdir(journal, 0700))
			case "source":
				m.git.SourceRoot = dir("runtime/maintenance/src")
			case "user state":
				selected.Home = dir("runtime/maintenance/profile")
				dir("runtime/maintenance/profile/.weft")
			case "login":
				selected.CodexHome = journal
			case "scratch":
				selected.Temp = root.Name()
			case "redirected credential", "hard link":
				auth := filepath.Join(dir("home/.weft"), "auth.json")
				alias := filepath.Join(dir("runtime/maintenance"), "alias")
				must(os.WriteFile(alias, nil, 0600))
				if tc == "hard link" {
					must(os.Link(alias, auth))
				} else {
					must(os.Symlink(alias, auth))
				}
			}
			err = m.prepareJournal(root, journal, paths, selected)
			if tc != "create" && tc != "existing" {
				if err == nil {
					t.Fatal("unsafe grant accepted")
				}
				return
			}
			must(err)
			info, err := os.Lstat(journal)
			must(err)
			if !info.IsDir() || info.Mode().Perm() != 0700 {
				t.Fatal(info.Mode())
			}
		})
	}
}
